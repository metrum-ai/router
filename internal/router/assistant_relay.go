// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"time"
)

// assistantRelay grants one run access to one configured model endpoint.
type assistantRelay struct {
	URL, Token              string
	server                  *http.Server
	embeddedTransport       *http.Transport
	mu                      sync.Mutex
	rounds, remaining, used int
	active                  chan struct{}
	closed                  bool
	finalPending            bool
	cancel                  context.CancelFunc
	failure                 error
}

func (a *assistantRelay) Close() {
	a.mu.Lock()
	a.closed = true
	active := a.active
	a.mu.Unlock()
	a.cancel()
	_ = a.server.Close()
	if a.embeddedTransport != nil {
		a.embeddedTransport.CloseIdleConnections()
	}
	if active != nil {
		<-active
	}
}
func (a *assistantRelay) finalizationPending() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.finalPending && !a.closed && a.active == nil
}

func (a *assistantRelay) Usage() int     { a.mu.Lock(); defer a.mu.Unlock(); return a.used }
func (a *assistantRelay) Failure() error { a.mu.Lock(); defer a.mu.Unlock(); return a.failure }
func (s *Service) startAssistantResponsesRelay(ctx context.Context, cfg AssistantConfig) (*assistantRelay, error) {
	cfg.defaults()
	if err := cfg.validate(); err != nil {
		return nil, errAssistantConfig
	}
	endpoint, err := upstreamEndpoint(cfg.BaseURL, "openai-responses", Target{})
	key := os.Getenv(cfg.APIKeyEnv)
	if err != nil || key == "" || s.httpClient == nil || cfg.MaxTokens < 1 || assistantResponsesRounds < 1 {
		return nil, errAssistantConfig
	}
	listener := newAssistantPipeListener()
	transport := &http.Transport{DialContext: listener.dial}
	var secret [32]byte
	rand.Read(secret[:])
	ctx, cancel := context.WithCancel(ctx)
	a := &assistantRelay{embeddedTransport: transport, cancel: cancel, URL: "http://" + listener.Addr().String() + "/v1", Token: base64.RawURLEncoding.EncodeToString(secret[:]), remaining: cfg.MaxTokens}
	client := *s.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a.server = &http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	a.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RequestURI() != "/v1/responses" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+a.Token)) != 1 {
			http.NotFound(w, r)
			return
		}
		var p map[string]json.RawMessage
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, assistantModelBytes))
		if err != nil || json.Unmarshal(raw, &p) != nil {
			http.Error(w, "invalid request", 400)
			return
		}
		var model string
		var stream bool
		if json.Unmarshal(p["model"], &model) != nil || model != cfg.Model || json.Unmarshal(p["stream"], &stream) != nil || !stream {
			http.Error(w, "invalid model request", 400)
			return
		}
		if !prepareAssistantResponses(p, cfg.ReasoningEffort) {
			http.Error(w, "invalid Responses request", 400)
			return
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		if (a.finalPending && len(p["tools"]) != 0) || a.active != nil || a.remaining <= 0 || a.rounds >= assistantResponsesRounds+1 || (a.rounds >= assistantResponsesRounds && len(p["tools"]) > 0) {
			if a.remaining <= 0 {
				a.failure = errAssistantLimit
			} else {
				a.failure = errAssistantLimit
			}
			a.mu.Unlock()
			http.Error(w, "run limit reached", 429)
			return
		}
		recovering := a.finalPending
		a.finalPending = false
		reserve := min(512, (cfg.MaxTokens+3)/4)
		cap := a.remaining
		if recovering {
			cap = min(cap, reserve)
		}
		if len(p["tools"]) > 0 {
			cap -= reserve
		}
		if cap <= 0 {
			a.failure = errAssistantLimit
			a.mu.Unlock()
			http.Error(w, "tool budget exhausted", 429)
			return
		}
		a.active = make(chan struct{})
		a.rounds++
		a.mu.Unlock()
		var failure error
		defer func() {
			a.mu.Lock()
			if recovering {
				a.closed = true
			}
			close(a.active)
			a.active = nil
			if failure != nil {
				a.closed = true
				a.failure = failure
			}
			a.mu.Unlock()
		}()
		for _, k := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
			var n int
			if json.Unmarshal(p[k], &n) == nil && n > 0 {
				cap = min(n, cap)
			}
			delete(p, k)
		}
		p["max_output_tokens"], _ = json.Marshal(cap)
		raw, _ = json.Marshal(p)
		req, err := http.NewRequestWithContext(r.Context(), "POST", endpoint, bytes.NewReader(raw))
		if err != nil {
			failure = errAssistantConfig
			http.Error(w, "invalid upstream", 502)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := client.Do(req)
		if err != nil {
			failure = errAssistantNetwork
			http.Error(w, "upstream unavailable", 502)
			return
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			failure = assistantProviderFailure(resp)
			http.Error(w, "model request rejected", 502)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		total, output, streamErr := streamAssistantResponses(w, resp.Body, cap)
		a.mu.Lock()
		a.remaining -= output
		a.used += total
		if streamErr == errResponsesOutputLimit {
			streamErr = errAssistantLimit
			if len(p["tools"]) > 0 && a.remaining > 0 && !a.closed && r.Context().Err() == nil {
				a.finalPending = true
				streamErr = nil
			}
		}
		a.mu.Unlock()
		failure = streamErr
	})
	go func() { _ = a.server.Serve(listener) }()
	return a, nil
}
