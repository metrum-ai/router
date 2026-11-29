// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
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
	"strings"
	"sync"
	"time"
)

// Tool-enabled rounds leave this share of the original output budget for synthesis.
func assistantFinalReserve(maxTokens int) int { return min(4096, (maxTokens+3)/4) }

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
func (s *Service) newAssistantRelay(ctx context.Context, cfg AssistantConfig) (*assistantRelay, error) {
	return s.startAssistantRelay(ctx, cfg, false)
}

func (s *Service) startAssistantRelay(ctx context.Context, cfg AssistantConfig, embedded bool) (*assistantRelay, error) {
	cfg.defaults()
	if err := cfg.validate(); err != nil {
		return nil, errAssistantConfig
	}
	dialect, path := "openai-chat", "/v1/chat/completions"
	responses := cfg.API == "openai-responses"
	anthropic := cfg.API == "anthropic-messages"
	if anthropic {
		dialect, path = "anthropic", "/v1/messages"
		cfg.BaseURL = strings.TrimSuffix(strings.TrimRight(cfg.BaseURL, "/"), "/v1")
	}
	if responses {
		dialect, path = cfg.API, "/v1/responses"
	}
	endpoint, err := upstreamEndpoint(cfg.BaseURL, dialect, Target{})
	key := os.Getenv(cfg.APIKeyEnv)
	if err != nil || key == "" || s.httpClient == nil || cfg.MaxTokens < 1 || cfg.MaxRounds < 1 {
		return nil, errAssistantConfig
	}
	var listener net.Listener
	var transport *http.Transport
	if embedded {
		pipe := newAssistantPipeListener()
		listener = pipe
		transport = &http.Transport{DialContext: pipe.dial}
	} else {
		listener, err = net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return nil, errAssistantNetwork
		}
	}
	var secret [32]byte
	rand.Read(secret[:])
	ctx, cancel := context.WithCancel(ctx)
	a := &assistantRelay{embeddedTransport: transport, cancel: cancel, URL: "http://" + listener.Addr().String() + "/v1", Token: base64.RawURLEncoding.EncodeToString(secret[:]), remaining: cfg.MaxTokens}
	client := *s.httpClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	a.server = &http.Server{BaseContext: func(net.Listener) context.Context { return ctx }, ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	a.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.RequestURI() != path || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+a.Token)) != 1 {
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
		if responses && !prepareAssistantResponses(p, cfg.ReasoningEffort) {
			http.Error(w, "invalid Responses request", 400)
			return
		}
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		if (a.finalPending && len(p["tools"]) != 0) || a.active != nil || a.remaining <= 0 || a.rounds >= cfg.MaxRounds+1 || (a.rounds >= cfg.MaxRounds && len(p["tools"]) > 0) {
			if a.remaining <= 0 {
				a.failure = errAssistantOutputLimit
			} else {
				a.failure = errAssistantRounds
			}
			a.mu.Unlock()
			http.Error(w, "run limit reached", 429)
			return
		}
		recovering := a.finalPending
		a.finalPending = false
		reserve := assistantFinalReserve(cfg.MaxTokens)
		cap := a.remaining
		if recovering {
			cap = min(cap, reserve)
		}
		if len(p["tools"]) > 0 {
			cap -= reserve
		}
		if cap <= 0 {
			a.failure = errAssistantOutputLimit
			a.mu.Unlock()
			http.Error(w, "tool budget exhausted", 429)
			return
		}
		a.active = make(chan struct{})
		a.rounds++
		a.mu.Unlock()
		var failure error
		var done bool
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
			if done && failure == nil {
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
			}
		}()
		for _, k := range []string{"max_tokens", "max_completion_tokens", "max_output_tokens"} {
			var n int
			if json.Unmarshal(p[k], &n) == nil && n > 0 {
				cap = min(n, cap)
			}
			delete(p, k)
		}
		if anthropic {
			p["max_tokens"], _ = json.Marshal(cap)
		} else if responses {
			p["max_output_tokens"], _ = json.Marshal(cap)
		} else {
			p["max_completion_tokens"], _ = json.Marshal(cap)
			p["stream_options"] = json.RawMessage(`{"include_usage":true}`)
			if cfg.Provider == "openrouter" {
				p["reasoning"], _ = json.Marshal(map[string]string{"effort": cfg.ReasoningEffort})
			} else if cfg.Provider == "openai" {
				p["reasoning_effort"], _ = json.Marshal(cfg.ReasoningEffort)
			}
		}
		raw, _ = json.Marshal(p)
		req, err := http.NewRequestWithContext(r.Context(), "POST", endpoint, bytes.NewReader(raw))
		if err != nil {
			failure = errAssistantConfig
			http.Error(w, "invalid upstream", 502)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if anthropic {
			req.Header.Set(upstreamAuthScheme(ProviderConfig{}, dialect), key)
			req.Header.Set("Anthropic-Version", "2023-06-01")
		} else {
			req.Header.Set("Authorization", "Bearer "+key)
		}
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
		if anthropic {
			var usage Usage
			usage, failure = relayLibraryAnthropic(w, resp.Body, cap)
			a.mu.Lock()
			a.remaining -= usage.OutputTokens
			a.used += usage.TotalTokens
			a.mu.Unlock()
			return
		}
		if responses {
			total, output, streamErr := streamAssistantResponses(w, resp.Body, cap)
			a.mu.Lock()
			a.remaining -= output
			a.used += total
			if streamErr == errResponsesOutputLimit {
				streamErr = errAssistantOutputLimit
				if embedded && len(p["tools"]) > 0 && a.remaining > 0 && !a.closed && r.Context().Err() == nil {
					a.finalPending = true
					streamErr = nil
				}
			}
			a.mu.Unlock()
			failure = streamErr
			return
		}
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 4096), assistantModelBytes)
		total, completion, size := 0, 0, 0
		for scanner.Scan() {
			line := scanner.Text()
			size += len(line) + 1
			if size > 4*assistantModelBytes {
				failure = errAssistantSize
				break
			}
			if payload, ok := strings.CutPrefix(line, "data:"); ok {
				if strings.TrimSpace(payload) == "[DONE]" {
					done = true
					break
				}
				var chunk struct {
					Usage *struct {
						Total      int `json:"total_tokens"`
						Completion int `json:"completion_tokens"`
					} `json:"usage"`
				}
				if json.Unmarshal([]byte(payload), &chunk) == nil && chunk.Usage != nil {
					total = chunk.Usage.Total
					completion = chunk.Usage.Completion
				}
			}
			if _, err = io.WriteString(w, line+"\n"); err != nil {
				break
			}
			if line == "" {
				_ = http.NewResponseController(w).Flush()
			}
		}
		if scanner.Err() != nil {
			failure = errAssistantNetwork
		}
		if total <= 0 || completion < 0 || completion > cap || total < completion {
			total = cap
			completion = cap
		}
		a.mu.Lock()
		a.remaining -= completion
		a.used += min(total, assistantModelBytes*2)
		a.mu.Unlock()
	})
	go func() { _ = a.server.Serve(listener) }()
	return a, nil
}
