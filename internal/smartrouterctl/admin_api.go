// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Admin API HTTP client for metrum-ai-routerctl (#395). The CLI drives the
// Admin API over HTTP with the dedicated admin key from #350; it never opens
// the config database directly in --api mode and never accepts the admin key
// as a flag value (environment variable or mode-0600 file only).

package smartrouterctl

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const maxAdminAPIResponseBytes = 32 << 20

// AdminAPIClient is a minimal authenticated Admin API client.
type AdminAPIClient struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
}

// adminAPIRequestTimeoutText is overridden only in the CLI subprocess tests to
// exercise timeout handling without making those tests wait a full minute.
var adminAPIRequestTimeoutText = "60s"

func adminAPIRequestTimeout() time.Duration {
	timeout, err := time.ParseDuration(adminAPIRequestTimeoutText)
	if err != nil || timeout <= 0 {
		return 60 * time.Second
	}
	return timeout
}

// ResolveAdminCredential reads the admin key from fileFlag, then the
// ROUTER_ADMIN_KEY environment variable, then ROUTER_ADMIN_KEY_FILE. The key
// is never taken from a plain flag value.
func ResolveAdminCredential(fileFlag string) (string, error) {
	if strings.TrimSpace(fileFlag) != "" {
		raw, err := os.ReadFile(strings.TrimSpace(fileFlag)) // #nosec G703 -- The local administrator selects the credential file with a CLI flag.
		if err != nil {
			return "", fmt.Errorf("read admin key file: %w", err)
		}
		key := strings.TrimSpace(string(raw))
		if key == "" {
			return "", fmt.Errorf("admin key file is empty")
		}
		return key, nil
	}
	if key := strings.TrimSpace(os.Getenv("ROUTER_ADMIN_KEY")); key != "" {
		return key, nil
	}
	if path := strings.TrimSpace(os.Getenv("ROUTER_ADMIN_KEY_FILE")); path != "" {
		return ResolveAdminCredential(path)
	}
	return "", fmt.Errorf("admin credential required: set ROUTER_ADMIN_KEY, ROUTER_ADMIN_KEY_FILE, or --admin-key-file")
}

// NewAdminAPIClient builds the client from --router-url / ROUTER_URL plus the
// resolved admin credential.
func NewAdminAPIClient(routerURL, keyFile string) (*AdminAPIClient, error) {
	return NewAdminAPIClientWithSocket(routerURL, keyFile, "")
}

// NewAdminAPIClientWithSocket configures either TCP or Unix-domain transport.
func NewAdminAPIClientWithSocket(routerURL, keyFile, socketPath string) (*AdminAPIClient, error) {
	base := strings.TrimSpace(routerURL)
	socketPath = strings.TrimSpace(socketPath)
	if base == "" && socketPath == "" {
		base = strings.TrimSpace(os.Getenv("ROUTER_URL"))
	}
	if base == "" && socketPath == "" {
		base = "http://127.0.0.1:8081"
	}
	if base != "" && socketPath != "" {
		return nil, fmt.Errorf("choose either --router-url or --socket")
	}
	if base != "" {
		parsed, err := url.Parse(base)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return nil, fmt.Errorf("invalid router URL")
		}
		if parsed.Path != "" && parsed.Path != "/" {
			return nil, fmt.Errorf("router URL must be an origin without a path")
		}
		if parsed.Scheme != "https" {
			ip := net.ParseIP(parsed.Hostname())
			if parsed.Scheme != "http" || (parsed.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback())) {
				return nil, fmt.Errorf("admin API endpoint requires HTTPS except on loopback")
			}
		}
	}
	token, err := ResolveAdminCredential(keyFile)
	if err != nil {
		return nil, err
	}
	client := &AdminAPIClient{
		BaseURL: strings.TrimRight(base, "/"),
		Token:   token,
		HTTP:    &http.Client{Timeout: adminAPIRequestTimeout(), CheckRedirect: refuseAdminRedirect},
	}
	if socketPath != "" {
		client.BaseURL = "http://unix"
		transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socketPath)
		}}
		client.HTTP = &http.Client{Timeout: adminAPIRequestTimeout(), Transport: transport, CheckRedirect: refuseAdminRedirect}
	}
	return client, nil
}

func refuseAdminRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// AdminAPIError is one typed Admin API error response.
type AdminAPIError struct {
	Status  int
	Type    string
	Message string
	Raw     string
}

func (e *AdminAPIError) Error() string {
	return fmt.Sprintf("admin API %d %s: %s", e.Status, e.Type, e.Message)
}

// Do issues one Admin API call. On a non-2xx status it returns an
// AdminAPIError with the typed error body. The response body is returned
// raw on success. The admin token never appears in errors.
func (c *AdminAPIClient) Do(method, path string, body any, headers map[string]string) ([]byte, int, error) {
	raw, status, _, err := c.DoWithHeaders(method, path, body, headers)
	return raw, status, err
}

// CurrentConfigETag reads the strong configuration revision validator used by
// revision-guarded admin mutations. Discovery errors prevent the write.
func (c *AdminAPIClient) CurrentConfigETag() (string, error) {
	return c.CurrentETag("/admin/v1/config/status")
}

// CurrentETag reads a strong validator from an authenticated admin resource.
func (c *AdminAPIClient) CurrentETag(path string) (string, error) {
	_, _, headers, err := c.DoWithHeaders(http.MethodGet, path, nil, nil)
	if err != nil {
		return "", err
	}
	etag := strings.TrimSpace(headers.Get("ETag"))
	if len(etag) < 3 || etag[0] != '"' || etag[len(etag)-1] != '"' || strings.ContainsAny(etag[1:len(etag)-1], "\"\r\n") {
		return "", errors.New("admin resource did not return a strong ETag")
	}
	return etag, nil
}

// DoWithHeaders preserves shared transport/error behavior while exposing ETag
// and signed-pagination metadata to versioned API clients.
func (c *AdminAPIClient) DoWithHeaders(method, path string, body any, headers map[string]string) ([]byte, int, http.Header, error) {
	return c.doWithHeaders(method, path, body, headers, 16<<20, true)
}

// DoWithHeadersLimit reads up to limit+1 bytes so callers can reject oversized
// payloads with a command-specific error while retaining the shared transport.
func (c *AdminAPIClient) DoWithHeadersLimit(method, path string, body any, headers map[string]string, limit int64) ([]byte, int, http.Header, error) {
	if limit < 0 {
		return nil, 0, nil, fmt.Errorf("invalid response body limit")
	}
	return c.doWithHeaders(method, path, body, headers, limit, false)
}

func (c *AdminAPIClient) doWithHeaders(method, path string, body any, headers map[string]string, responseLimit int64, enforceLimit bool) ([]byte, int, http.Header, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.BaseURL+path, reader)
	if err != nil {
		return nil, 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("User-Agent", "metrum-ai-routerctl")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	httpClient := c.HTTP
	if httpClient == nil {
		httpClient = &http.Client{Timeout: adminAPIRequestTimeout(), CheckRedirect: refuseAdminRedirect}
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("admin API request failed: %w (check admin.enabled, admin.listen, and ROUTER_ADMIN_KEY or ROUTER_ADMIN_KEY_FILE)", err)
	}
	defer resp.Body.Close()
	readLimit := int64(maxAdminAPIResponseBytes + 1)
	if responseLimit < maxAdminAPIResponseBytes {
		readLimit = responseLimit + 1
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, readLimit))
	if err != nil {
		return nil, resp.StatusCode, resp.Header.Clone(), fmt.Errorf("admin API request failed: %w (check admin.enabled, admin.listen, and ROUTER_ADMIN_KEY or ROUTER_ADMIN_KEY_FILE)", err)
	}
	if int64(len(raw)) > maxAdminAPIResponseBytes {
		return nil, resp.StatusCode, resp.Header.Clone(), fmt.Errorf("admin API response exceeds the %d byte hard limit", maxAdminAPIResponseBytes)
	}
	if enforceLimit && int64(len(raw)) > responseLimit {
		return nil, resp.StatusCode, resp.Header.Clone(), fmt.Errorf("admin API response exceeds the %d byte client limit", responseLimit)
	}
	if resp.StatusCode >= 300 {
		apiErr := &AdminAPIError{Status: resp.StatusCode, Type: "error", Raw: string(raw)}
		var parsed struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &parsed); err == nil && parsed.Error.Type != "" {
			apiErr.Type = parsed.Error.Type
			apiErr.Message = parsed.Error.Message
		}
		if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusServiceUnavailable {
			apiErr.Message = fmt.Sprintf("%s; check admin.enabled, admin.listen, and ROUTER_ADMIN_KEY or ROUTER_ADMIN_KEY_FILE", http.StatusText(resp.StatusCode))
		}
		return nil, resp.StatusCode, resp.Header.Clone(), apiErr
	}
	return raw, resp.StatusCode, resp.Header.Clone(), nil
}

// NewIdempotencyKey returns a random idempotency key for a mutating call.
func NewIdempotencyKey() string {
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return ""
	}
	return "routerctl-" + hex.EncodeToString(raw)
}

// ParseGroupTargetFlag parses "provider/model_ref" (or "provider/model") CLI
// flags; the provider name ends at the first slash so catalog model refs may
// contain slashes.
func ParseGroupTargetFlag(raw string) (provider, ref string, err error) {
	raw = strings.TrimSpace(raw)
	provider, ref, ok := strings.Cut(raw, "/")
	if !ok || provider == "" || ref == "" {
		return "", "", fmt.Errorf("invalid target %q: use provider/model_ref", raw)
	}
	return provider, ref, nil
}
