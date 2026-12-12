// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// writeTestCertificate writes a self-signed certificate and key for the tests
// and returns their paths. The certificate covers the domain and 127.0.0.1.
func writeTestCertificate(t *testing.T, dir string, domains []string) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatalf("serial: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: domains[0]},
		DNSNames:              domains,
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	certPath := filepath.Join(dir, "tls.crt")
	keyPath := filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

func TestListenerTLSDefaultsKeepV47Behaviour(t *testing.T) {
	var zero ListenerTLSConfig
	if zero.Enabled() {
		t.Fatal("an absent tls block must not enable TLS")
	}
	if err := ValidateListenerTLS(zero, "serving", "server.tls"); err != nil {
		t.Fatalf("an absent block must validate: %v", err)
	}
	manager, err := NewListenerTLSManager(zero, "serving", "server.tls")
	if err != nil {
		t.Fatalf("new manager: %v", err)
	}
	if manager != nil {
		t.Fatal("an absent tls block must not create a manager")
	}
	raw, err := yaml.Marshal(testConfig(t, "http://127.0.0.1:1", "key", t.TempDir()))
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	var document map[string]any
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatalf("unmarshal marshaled config: %v", err)
	}
	server, _ := document["server"].(map[string]any)
	if _, present := server["tls"]; present {
		t.Fatalf("a v4.7 configuration must serialize without server.tls (canonical document hash):\n%s", raw)
	}
	// Explicitly off behaves identically.
	manager, err = NewListenerTLSManager(ListenerTLSConfig{Mode: "off"}, "serving", "server.tls")
	if err != nil || manager != nil {
		t.Fatalf("mode off: manager=%v err=%v", manager, err)
	}
}

func TestValidateListenerTLS(t *testing.T) {
	validACME := func() ListenerTLSConfig {
		return ListenerTLSConfig{
			Mode:              "router",
			CertificateSource: "acme",
			ACME: TLSACMEServerConfig{
				Domains:      []string{"router.example.com"},
				AcceptTOS:    true,
				DirectoryURL: "https://acme.example.com/directory",
				CacheDir:     "/var/lib/metrum-ai-router/tls",
				DNS: TLSDNSConfig{
					Provider: "cloudflare",
					Credentials: TLSDNSCredentialsConfig{
						APITokenEnv: "CF_DNS_API_TOKEN",
					},
				},
			},
		}
	}
	cases := []struct {
		name    string
		mutate  func(*ListenerTLSConfig)
		wantErr string
	}{
		{name: "valid acme"},
		{
			name: "valid files",
			mutate: func(c *ListenerTLSConfig) {
				*c = ListenerTLSConfig{Mode: "router", CertificateSource: "files", CertFile: "/etc/tls.crt", KeyFile: "/etc/tls.key"}
			},
		},
		{
			name:    "unknown mode",
			mutate:  func(c *ListenerTLSConfig) { c.Mode = "auto" },
			wantErr: "server.tls: mode must be off or router",
		},
		{
			name:    "proxy is admin-only",
			mutate:  func(c *ListenerTLSConfig) { c.Mode = "proxy" },
			wantErr: "server.tls: mode must be off or router",
		},
		{
			name:    "unknown certificate source",
			mutate:  func(c *ListenerTLSConfig) { c.CertificateSource = "kubernetes" },
			wantErr: "server.tls: certificate_source must be files or acme",
		},
		{
			name:    "files source needs both files",
			mutate:  func(c *ListenerTLSConfig) { c.CertificateSource = "files" },
			wantErr: "server.tls: cert_file and key_file are required",
		},
		{
			name:    "acme without domains",
			mutate:  func(c *ListenerTLSConfig) { c.ACME.Domains = nil },
			wantErr: "server.tls.acme: domains is required",
		},
		{
			name:    "tos not accepted",
			mutate:  func(c *ListenerTLSConfig) { c.ACME.AcceptTOS = false },
			wantErr: "server.tls.acme: accept_tos must be true",
		},
		{
			name:    "http directory",
			mutate:  func(c *ListenerTLSConfig) { c.ACME.DirectoryURL = "http://acme.internal/directory" },
			wantErr: "server.tls.acme: directory_url must be https",
		},
		{
			name:    "both credential forms",
			mutate:  func(c *ListenerTLSConfig) { c.ACME.DNS.Credentials.APITokenFile = "/run/secrets/cf" },
			wantErr: "server.tls.acme.dns.credentials.api_token: set exactly one of api_token_env or api_token_file",
		},
		{
			name:    "zone not a suffix",
			mutate:  func(c *ListenerTLSConfig) { c.ACME.DNS.Zone = "other.net" },
			wantErr: "is not a suffix of domain",
		},
		{
			name: "invalid min_version for the files source",
			mutate: func(c *ListenerTLSConfig) {
				*c = ListenerTLSConfig{Mode: "router", CertificateSource: "files", CertFile: "/etc/tls.crt", KeyFile: "/etc/tls.key", MinVersion: "TLS1.3"}
			},
			wantErr: "server.tls.min_version must be 1.2 or 1.3",
		},
		{
			name: "invalid min_version for acme",
			mutate: func(c *ListenerTLSConfig) {
				c.MinVersion = "1.1"
			},
			wantErr: "server.tls.min_version must be 1.2 or 1.3",
		},
		{
			name: "negative renewal jitter",
			mutate: func(c *ListenerTLSConfig) {
				c.ACME.Renewal.JitterSeconds = -1
			},
			wantErr: "server.tls.acme.renewal.jitter_seconds cannot be negative",
		},
		{
			name: "oversized reload interval",
			mutate: func(c *ListenerTLSConfig) {
				c.ACME.ReloadIntervalSeconds = 400 * 24 * 60 * 60
			},
			wantErr: "server.tls.acme.reload_interval_seconds must be at most",
		},
		{
			name: "mode off with certificate keys",
			mutate: func(c *ListenerTLSConfig) {
				*c = ListenerTLSConfig{Mode: "off", CertFile: "/etc/tls.crt"}
			},
			wantErr: "server.tls: certificate_source and cert_file require mode router",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := validACME()
			if tc.mutate != nil {
				tc.mutate(&cfg)
			}
			err := ValidateListenerTLS(cfg, "serving", "server.tls")
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

// TestListenerTLSDefaultsCertificateSourceToFiles proves an omitted
// certificate_source behaves as the documented files default.
func TestListenerTLSDefaultsCertificateSourceToFiles(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := writeTestCertificate(t, dir, []string{"router.example.com"})
	cfg := ListenerTLSConfig{Mode: "router", CertFile: certPath, KeyFile: keyPath, ACME: TLSACMEServerConfig{Domains: []string{"router.example.com"}}}
	if err := ValidateListenerTLS(cfg, "serving", "server.tls"); err != nil {
		t.Fatalf("omitted certificate_source must default to files: %v", err)
	}
	manager, err := NewListenerTLSManager(cfg, "serving", "server.tls")
	if err != nil || manager == nil {
		t.Fatalf("manager: %v", err)
	}
	if _, err := manager.GetCertificate(&tls.ClientHelloInfo{ServerName: "router.example.com"}); err != nil {
		t.Fatalf("the files certificate was not served: %v", err)
	}
}

// TestAdminListenerTLSSeam covers the shared seam the admin listener (#809)
// uses: the same block, the admin listener label, proxy mode accepted and no
// manager built for it.
func TestAdminListenerTLSSeam(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := writeTestCertificate(t, dir, []string{"admin.example.com"})
	cfg := ListenerTLSConfig{
		Mode:              "router",
		CertificateSource: "files",
		CertFile:          certPath,
		KeyFile:           keyPath,
	}
	if err := ValidateAdminListenerTLS(cfg, "admin.tls"); err != nil {
		t.Fatalf("admin files config: %v", err)
	}
	manager, err := NewListenerTLSManager(cfg, "admin", "admin.tls")
	if err != nil {
		t.Fatalf("admin manager: %v", err)
	}
	if manager == nil || manager.TLSConfig() == nil {
		t.Fatal("admin router mode must expose a certificate manager")
	}
	// Proxy mode is the listener lane's: no router-held certificate, no manager.
	proxy := ListenerTLSConfig{Mode: "proxy"}
	if err := ValidateAdminListenerTLS(proxy, "admin.tls"); err != nil {
		t.Fatalf("proxy mode must be accepted for the admin listener: %v", err)
	}
	if manager, err := NewListenerTLSManager(proxy, "admin", "admin.tls"); err != nil || manager != nil {
		t.Fatalf("proxy mode: manager=%v err=%v", manager, err)
	}
	// A serving-port block may not select proxy mode.
	if err := ValidateListenerTLS(proxy, "serving", "server.tls"); err == nil {
		t.Fatal("proxy mode is not valid for the serving listener")
	}
	// An invalid admin block names admin.tls, not server.tls.
	broken := cfg
	broken.CertificateSource = "acme"
	broken.ACME.Domains = []string{"admin.example.com"}
	err = ValidateAdminListenerTLS(broken, "admin.tls")
	if err == nil || !strings.HasPrefix(err.Error(), "admin.tls") {
		t.Fatalf("error = %v, want an admin.tls prefix", err)
	}
}

func TestServerTLSFilesSourceServesTLS(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := writeTestCertificate(t, dir, []string{"router.example.com"})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	defer upstream.Close()

	cfg := testConfig(t, upstream.URL, "key", dir)
	cfg.Callers[0].MetricsAdmin = true
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.TLS = ServerTLSConfig{ListenerTLSConfig: ListenerTLSConfig{
		Mode:              "router",
		CertificateSource: "files",
		CertFile:          certPath,
		KeyFile:           keyPath,
		ACME:              TLSACMEServerConfig{Domains: []string{"router.example.com"}},
	}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	defer svc.Close()
	manager := svc.TLSManager()
	if manager == nil {
		t.Fatal("router mode must expose a TLS manager")
	}
	tlsConfig := manager.TLSConfig()
	if tlsConfig == nil {
		t.Fatal("router mode must expose a TLS config")
	}

	server := httptest.NewUnstartedServer(svc.Handler())
	server.TLS = tlsConfig
	server.StartTLS()
	defer server.Close()

	roots := x509.NewCertPool()
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		t.Fatalf("read certificate: %v", err)
	}
	if !roots.AppendCertsFromPEM(certPEM) {
		t.Fatal("could not build a root pool")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs:    roots,
		ServerName: "router.example.com",
	}}}
	resp, err := client.Get(server.URL + "/healthz")
	if err != nil {
		t.Fatalf("TLS request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("healthz status = %d", resp.StatusCode)
	}
	if resp.TLS == nil {
		t.Fatal("the connection was not TLS")
	}

	metricsReq, err := http.NewRequest(http.MethodGet, server.URL+"/metrics", nil)
	if err != nil {
		t.Fatalf("metrics request: %v", err)
	}
	metricsReq.Header.Set("Authorization", "Bearer "+testToken)
	metricsResp, err := client.Do(metricsReq)
	if err != nil {
		t.Fatalf("metrics request: %v", err)
	}
	defer func() { _ = metricsResp.Body.Close() }()
	body, _ := io.ReadAll(metricsResp.Body)
	if !strings.Contains(string(body), "metrum_ai_router_tls_certificate_expiry_timestamp_seconds") {
		t.Fatal("the TLS certificate metric is not exported by /metrics")
	}
}

func TestServerWithoutTLSKeepsMetricsAndBehaviour(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	defer upstream.Close()
	dir := t.TempDir()
	cfg := testConfig(t, upstream.URL, "key", dir)
	cfg.Callers[0].MetricsAdmin = true
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	defer svc.Close()
	if svc.TLSManager() != nil {
		t.Fatal("a v4.7 configuration must not create a TLS manager")
	}
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "metrum_ai_router_tls_") {
		t.Fatal("a v4.7 configuration must not emit TLS metrics")
	}
}

// TestAdminTLSProviderAdapter proves the manager satisfies the admin
// listener's handshake seam (#809) through the adapter: yes/no SNI plus the
// certificate for the hello.
func TestAdminCertificateSourceAdapter(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := writeTestCertificate(t, dir, []string{"admin.example.com"})
	manager, err := NewListenerTLSManager(ListenerTLSConfig{
		Mode:              "router",
		CertificateSource: "files",
		CertFile:          certPath,
		KeyFile:           keyPath,
		ACME:              TLSACMEServerConfig{Domains: []string{"admin.example.com"}},
	}, "admin", "admin.tls")
	if err != nil || manager == nil {
		t.Fatalf("manager: %v", err)
	}
	source := AdminTLSProvider{Manager: manager}
	if !source.CheckSNI("admin.example.com") {
		t.Fatal("the configured name must be served")
	}
	if source.CheckSNI("other.example.com") {
		t.Fatal("an unknown name must not be served")
	}
	cert, err := source.GetCertificate(&tls.ClientHelloInfo{ServerName: "admin.example.com"})
	if err != nil || cert == nil {
		t.Fatalf("GetCertificate: %v", err)
	}
	if _, err := source.GetCertificate(&tls.ClientHelloInfo{ServerName: "other.example.com"}); err == nil {
		t.Fatal("GetCertificate must refuse an unknown name")
	}
}

// issueTestClientCertificate signs a client certificate with a test CA.
func issueTestClientCertificate(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, commonName string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate client key: %v", err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create client certificate: %v", err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// TestAdminTLSProviderComposesWithListenerHandshakeHook proves the seam the
// admin listener uses: its single GetConfigForClient asks the provider for the
// SNI answer and the certificate, then applies its own client-CA policy.
func TestAdminTLSProviderComposesWithListenerHandshakeHook(t *testing.T) {
	dir := t.TempDir()
	domain := "admin.example.com"
	certPath, keyPath := writeTestCertificate(t, dir, []string{domain})
	manager, err := NewListenerTLSManager(ListenerTLSConfig{
		Mode:              "router",
		CertificateSource: "files",
		CertFile:          certPath,
		KeyFile:           keyPath,
		ACME:              TLSACMEServerConfig{Domains: []string{domain}},
	}, "admin", "admin.tls")
	if err != nil || manager == nil {
		t.Fatalf("manager: %v", err)
	}
	provider := AdminTLSProvider{Manager: manager}

	// A client CA for the listener-owned mTLS half.
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate CA key: %v", err)
	}
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(2),
		Subject:               pkix.Name{CommonName: "admin-client-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create CA: %v", err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatalf("parse CA: %v", err)
	}
	clientCAs := x509.NewCertPool()
	clientCAs.AddCert(ca)

	serverRoots := x509.NewCertPool()
	serverPEM, _ := os.ReadFile(certPath)
	serverRoots.AppendCertsFromPEM(serverPEM)

	listenerConfig := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
			if !provider.CheckSNI(hello.ServerName) {
				return nil, fmt.Errorf("admin listener does not serve the requested SNI")
			}
			cert, err := provider.GetCertificate(hello)
			if err != nil {
				return nil, err
			}
			return &tls.Config{
				MinVersion:   tls.VersionTLS12,
				Certificates: []tls.Certificate{*cert},
				ClientAuth:   tls.RequireAndVerifyClientCert,
				ClientCAs:    clientCAs,
			}, nil
		},
	}

	handshake := func(clientCert *tls.Certificate, serverName string) error {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer func() { _ = listener.Close() }()
		serverErr := make(chan error, 1)
		go func() {
			conn, err := listener.Accept()
			if err != nil {
				serverErr <- err
				return
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			serverErr <- tls.Server(conn, listenerConfig).Handshake()
		}()
		cfg := &tls.Config{RootCAs: serverRoots, ServerName: serverName}
		if clientCert != nil {
			cfg.Certificates = []tls.Certificate{*clientCert}
		}
		client, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", listener.Addr().String(), cfg)
		if err == nil {
			_ = client.Close()
			return <-serverErr
		}
		<-serverErr
		return err
	}

	goodClient := issueTestClientCertificate(t, ca, caKey, "client-1")
	if err := handshake(&goodClient, domain); err != nil {
		t.Fatalf("certificate + mTLS handshake failed: %v", err)
	}
	if err := handshake(nil, domain); err == nil {
		t.Fatal("a client without a certificate must fail when the listener requires one")
	}
	if err := handshake(&goodClient, "other.example.com"); err == nil {
		t.Fatal("an unknown SNI must fail")
	}
}

// TestTLSCredentialSentinelNeverLeavesTheConfig proves ACP-N08e at the router
// boundary: a resolved DNS credential never appears in the canonical YAML
// document, the metric exposition or the manager status.
func TestTLSCredentialSentinelNeverLeavesTheConfig(t *testing.T) {
	const (
		envName = "TLS_SENTINEL_DNS_TOKEN"
		secret  = "sentinel-dns-token-value-0123456789"
	)
	t.Setenv(envName, secret)
	dir := t.TempDir()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[]}`)
	}))
	defer upstream.Close()
	cfg := testConfig(t, upstream.URL, "key", dir)
	cfg.Callers[0].MetricsAdmin = true
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.TLS = ServerTLSConfig{ListenerTLSConfig: ListenerTLSConfig{
		Mode:              "router",
		CertificateSource: "acme",
		ACME: TLSACMEServerConfig{
			Domains:      []string{"router.example.com"},
			AcceptTOS:    true,
			DirectoryURL: "https://127.0.0.1:1/directory",
			CacheDir:     filepath.Join(dir, "tls"),
			DNS: TLSDNSConfig{
				Provider:    "digitalocean",
				Zone:        "example.com",
				Credentials: TLSDNSCredentialsConfig{TokenEnv: envName},
			},
		},
	}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	defer svc.Close()

	document, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatalf("marshal config: %v", err)
	}
	if strings.Contains(string(document), secret) {
		t.Fatal("the canonical configuration document contains the resolved credential")
	}
	if !strings.Contains(string(document), envName) {
		t.Fatal("the canonical document must keep the secret reference, not resolve it")
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	svc.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("metrics status = %d", rec.Code)
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Fatal("the metric exposition contains the resolved credential")
	}

	manager := svc.TLSManager()
	if manager == nil {
		t.Fatal("acme mode must expose a manager")
	}
	status, err := json.Marshal(manager.Status())
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	if strings.Contains(string(status), secret) {
		t.Fatal("the manager status contains the resolved credential")
	}

	// Startup failure: the CA is unreachable, so EnsureCertificate fails. The
	// error main turns into log.Fatalf must not carry the credential, and no
	// certificate may be installed.
	startupErr := manager.EnsureCertificate(context.Background())
	if startupErr == nil {
		t.Fatal("expected the unreachable directory to fail startup")
	}
	if strings.Contains(startupErr.Error(), secret) {
		t.Fatalf("startup error leaks the credential: %q", startupErr.Error())
	}
	if got := manager.Status(); len(got) != 0 {
		t.Fatalf("status after a failed startup = %+v, want empty", got)
	}
	if _, err := manager.GetCertificate(&tls.ClientHelloInfo{ServerName: "router.example.com"}); err == nil {
		t.Fatal("GetCertificate must fail after a failed startup")
	}
}

func TestInstanceACMECachePaths(t *testing.T) {
	t.Setenv("CF_TEST", "test-only")
	t.Setenv("MOCK_API_KEY", "test-only")
	parent := t.TempDir()
	t.Chdir(parent)
	for _, test := range []struct {
		instance, dataDir, cacheDir, expected string
	}{
		{"first", "", "", filepath.Join(parent, "first/tls")},
		{"second", "state", "", filepath.Join(parent, "second/state/tls")},
		{"third", filepath.Join(parent, "external"), "certs", filepath.Join(parent, "external/certs")},
		{"fourth", "state", filepath.Join(parent, "shared"), filepath.Join(parent, "shared")},
	} {
		t.Run(test.instance, func(t *testing.T) {
			if err := os.Mkdir(test.instance, 0700); err != nil {
				t.Fatal(err)
			}
			listener := fmt.Sprintf("  tls:\n    mode: router\n    certificate_source: acme\n    acme:\n      domains: [router.example.com]\n      accept_tos: true\n      cache_dir: %q\n      dns: {provider: cloudflare, credentials: {api_token_env: CF_TEST}}\n", test.cacheDir)
			doc := "admin:\n" + listener + strings.Replace(serveAuthCanonicalYAML(), "server:\n", fmt.Sprintf("server:\n  data_dir: %q\n", test.dataDir)+listener, 1)
			path := filepath.Join(test.instance, "router.yaml")
			if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfigForServe(path)
			if err != nil {
				t.Fatal(err)
			}
			for _, tlsCfg := range []ListenerTLSConfig{cfg.Server.TLS.ListenerTLSConfig, cfg.Admin.TLS.ListenerTLSConfig} {
				if _, err := NewListenerTLSManager(tlsCfg, "serving", "tls"); err != nil {
					t.Fatal(err)
				}
				if info, err := os.Stat(filepath.Join(test.expected, "account")); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
					t.Fatalf("expected private ACME store under %s: %v", test.expected, err)
				}
				if got := tlsCfg.managerConfig("serving", "tls").Normalize().CacheDir; got != test.expected {
					t.Errorf("cache_dir = %q, want %q", got, test.expected)
				}
				if tlsCfg.ACME.CacheDir != test.cacheDir {
					t.Fatal("source cache setting was modified")
				}
			}
		})
	}
}

func TestInstanceACMECacheDatabaseBootstrap(t *testing.T) {
	t.Setenv("MOCK_API_KEY", "test-only")
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "local-state")
	if err := os.Mkdir(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dataDir, "config.sqlite")
	migrations, closeDB, err := ConfigControlPlaneMigrationRunner(UsageDBConfig{Driver: "sqlite", Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer closeDB()
	applyConfigControlPlaneMigrationsForTest(t, migrations)
	doc := strings.Replace(serveAuthCanonicalYAML(), "server:\n", "server:\n  data_dir: remote-host-dir\n  upstream:\n    tls: {post_quantum: required}\n", 1)
	id, err := ImportCanonicalYAML(migrations.db, "staging", "tls-instance", []byte(doc), "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateConfigSet(migrations.db, "staging", id, "test"); err != nil {
		t.Fatal(err)
	}
	bootstrap := strings.Replace(serveAuthBootstrapYAML(t, "config.sqlite", "staging"), "server:\n", "server:\n  data_dir: local-state\n", 1)
	configFile := filepath.Join(dir, "bootstrap.yaml")
	if err := os.WriteFile(configFile, []byte(bootstrap), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfigForServe(configFile)
	if err != nil {
		t.Fatal(err)
	}
	check := func(c *Config) {
		t.Helper()
		if c.Server.Upstream.TLS.PostQuantum != "required" {
			t.Fatal("stored upstream TLS policy lost")
		}
		if c.Server.ConfigSource.Path != path || c.StatePath != filepath.Join(dataDir, "router-state.json") ||
			c.Server.Logging.Path != filepath.Join(dataDir, "requests.jsonl") || c.Server.UsageDB.Path != filepath.Join(dataDir, "usage.sqlite") {
			t.Fatal("bootstrap and active storage paths must resolve on this replica")
		}
		for _, listener := range []ListenerTLSConfig{c.Server.TLS.ListenerTLSConfig, c.Admin.TLS.ListenerTLSConfig} {
			if got, want := listener.managerConfig("serving", "tls").CacheDir, filepath.Join(dir, "local-state", "tls"); got != want {
				t.Fatalf("cache_dir = %q, want %q", got, want)
			}
		}
	}
	check(cfg)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.StatePath = filepath.Join(dir, "state.json")
	svc, err := newServiceWithVerifiedFixture(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if err := svc.reloadActiveConfigFromDB(); err != nil {
		t.Fatal(err)
	}
	check(svc.configSnapshot.Load())
}
