// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/buildinfo"
)

func countTokensEndpoint(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	switch {
	case strings.HasSuffix(u.Path, "/v1/messages/count_tokens"):
	case strings.HasSuffix(u.Path, "/v1/messages"):
		u.Path += "/count_tokens"
	case strings.HasSuffix(u.Path, "/v1"):
		u.Path += "/messages/count_tokens"
	default:
		u.Path = joinPath(u.Path, "/v1/messages/count_tokens")
	}
	return u.String(), nil
}

// Preserve every unrelated field and byte, including cache controls, multimodal
// blocks and provider extensions. Only the public model alias is replaced.
func countTokensModelBody(body []byte, model string) ([]byte, error) {
	root, err := parseIDJSON(body)
	if err != nil {
		return nil, err
	}
	encoded, _ := json.Marshal(model)
	if field := root.field("model"); field != nil {
		return applyIDReplacements(body, []idReplacement{{field.start, field.end, encoded}}), nil
	}
	if root.fields == nil {
		return nil, fmt.Errorf("count_tokens requires an object")
	}
	addition := append([]byte(`"model":`), encoded...)
	if len(root.fields) > 0 {
		addition = append([]byte(","), addition...)
	}
	return applyIDReplacements(body, []idReplacement{{root.end - 1, root.end - 1, addition}}), nil
}

func (s *Service) serveCountTokens(w http.ResponseWriter, r *http.Request, rc *requestContext, req *IRRequest, body []byte) {
	group := s.cfg.Models[req.Model]
	dec, err := s.pick(rc, req.Model, group, req, "anthropic", rc.caller, rc.rec.TokenID)
	if err != nil {
		s.writeError(w, rc, http.StatusBadGateway, "routing-failed")
		return
	}
	target := dec.Target
	provider := s.cfg.Provider[target.Provider]
	rc.rec.ResolvedGroup = req.Model
	rc.rec.Strategy = group.Strategy
	s.applyServingTargetRecord(rc, target)
	// Bedrock uses a different CountTokens protocol; do not send an Anthropic
	// HTTP endpoint or provider credentials to an unsupported transport. A
	// target can also declare that its upstream has no count endpoint (#714).
	if !targetServesCountTokens(provider, target) {
		s.writeEstimatedCountTokens(w, rc, req)
		return
	}
	body, err = countTokensModelBody(body, target.Model)
	if err != nil {
		s.writeError(w, rc, http.StatusBadRequest, "invalid-request")
		return
	}
	endpoint, err := countTokensEndpoint(provider.BaseURL)
	if err != nil {
		s.writeError(w, rc, http.StatusBadGateway, "upstream-failed")
		return
	}
	ctx := r.Context()
	if ms := s.attemptTimeoutMS(req.Model, target); ms > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(ms)*time.Millisecond)
		defer cancel()
	}
	upstream, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		s.writeError(w, rc, http.StatusBadGateway, "upstream-failed")
		return
	}
	upstream.Header.Set("Content-Type", "application/json")
	upstream.Header.Set("User-Agent", "metrum-ai-router/"+buildinfo.Version)
	for name, value := range provider.Headers {
		upstream.Header.Set(name, value)
	}
	forwardRouterVia(upstream.Header, rc.via)
	if upstream.Header.Get("Anthropic-Version") == "" {
		upstream.Header.Set("Anthropic-Version", "2023-06-01")
	}
	upstream.Header.Del("Anthropic-Beta")
	if beta := permittedBetas(strings.Join(r.Header.Values("Anthropic-Beta"), ","), target.AllowedBetas); beta != "" {
		upstream.Header.Set("Anthropic-Beta", beta)
	}
	if provider.APIKey != "" {
		switch upstreamAuthScheme(provider, "anthropic") {
		case "x-api-key":
			upstream.Header.Set("X-API-Key", provider.APIKey)
		case "x-goog-api-key":
			upstream.Header.Set("X-Goog-Api-Key", provider.APIKey)
		case "replicate":
			upstream.Header.Set("Authorization", "Bearer "+provider.APIKey)
			upstream.Header.Set("Prefer", "wait=60")
		default:
			upstream.Header.Set("Authorization", "Bearer "+provider.APIKey)
		}
	}
	start := time.Now()
	resp, err := s.httpClient.Do(upstream)
	ms := durationMillis(time.Since(start))
	rc.rec.UpstreamMS = &ms
	rc.rec.Attempts = 1
	if err != nil {
		s.writeError(w, rc, http.StatusBadGateway, "upstream-failed")
		return
	}
	defer resp.Body.Close()
	limit := int64(s.cfg.Server.Upstream.MaxResponseBytes)
	if limit <= 0 {
		limit = 32 << 20
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		s.writeError(w, rc, http.StatusBadGateway, "upstream-failed")
		return
	}
	if retry := resp.Header.Get("Retry-After"); retry != "" {
		w.Header().Set("Retry-After", retry)
	}
	if resp.StatusCode == http.StatusNotFound && !anthropicTypedNotFoundError(data) {
		// A gateway can serve Messages without implementing count_tokens (#714)
		// and answers with a plain missing-route body. A count is advisory and
		// free, so answer with the router's local estimate and mark it as
		// estimated. The provider's own typed not_found_error (an unknown or
		// misconfigured model) is a real routing failure and keeps the class
		// below instead of being masked by an estimate.
		rc.trace("count_tokens_upstream_unsupported", "upstream does not implement count_tokens; served a local estimate", target, 0, http.StatusOK, "", false, 0)
		s.writeEstimatedCountTokens(w, rc, req)
		return
	}
	if resp.StatusCode >= 400 {
		// Count-token errors are still caller-facing Anthropic errors. Preserve
		// provider 4xx status, but never forward a body that may echo secrets.
		status := resp.StatusCode
		code := "upstream-rejected"
		if status == http.StatusLoopDetected {
			code = "router-hop-limit"
		} else if status >= 500 {
			status = http.StatusBadGateway
			code = "upstream-failed"
		}
		s.writeError(w, rc, status, code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		w.Header().Set("X-Metrum-Usage-Source", "reported")
	}
	w.WriteHeader(resp.StatusCode)
	// The unary API sets a fixed JSON media type and disables content sniffing.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
	_, _ = w.Write(data)
	s.finish(rc, resp.StatusCode, nil)
}

// targetServesCountTokens reports whether the router should call the target's
// native Anthropic count endpoint. Bedrock uses a different CountTokens
// protocol, non-Anthropic transports have no such endpoint, and a target can
// declare count_tokens: false when its upstream (often a gateway) serves
// Messages without implementing the count endpoint (#714).
func targetServesCountTokens(provider ProviderConfig, target Target) bool {
	if targetDialect(provider, target) != "anthropic" || isBedrock(provider) {
		return false
	}
	return target.CountTokens == nil || *target.CountTokens
}

// anthropicTypedNotFoundError reports whether an upstream 404 body is the
// Anthropic API's own typed error envelope, for example an unknown or
// misconfigured model:
//
//	{"type":"error","error":{"type":"not_found_error","message":"..."}}
//
// A gateway that has no count route answers with an untyped body such as
// {"error":{"message":"Not Found","code":404}}, which this reports as false so
// the caller still gets a usable estimate (#714).
func anthropicTypedNotFoundError(body []byte) bool {
	var envelope struct {
		Type  string `json:"type"`
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(envelope.Type), "error") &&
		strings.EqualFold(strings.TrimSpace(envelope.Error.Type), "not_found_error")
}

// writeEstimatedCountTokens answers a count request with the router's local
// estimate and marks the source so callers can tell an estimate apart from a
// provider-reported count.
func (s *Service) writeEstimatedCountTokens(w http.ResponseWriter, rc *requestContext, req *IRRequest) {
	w.Header().Set("X-Metrum-Usage-Source", "estimated")
	writeJSON(w, http.StatusOK, map[string]any{"input_tokens": estimateTokens(req)})
	s.finish(rc, http.StatusOK, nil)
}
