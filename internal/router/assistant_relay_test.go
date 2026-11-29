// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAssistantRelayRunScope(t *testing.T) {
	calls := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Header.Get("Authorization") != "Bearer provider-fixture" || r.URL.Path != "/v1/chat/completions" {
			t.Error("provider auth or path mismatch")
		}
		var p struct {
			Cap    int    `json:"max_completion_tokens"`
			Effort string `json:"reasoning_effort"`
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil || p.Cap != 24 || p.Effort != "medium" {
			t.Errorf("unexpected forwarded options %+v", p)
		}
		fmt.Fprint(w, "data: {\"usage\":{\"completion_tokens\":2,\"total_tokens\":10}}\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	cfg := AssistantConfig{API: "openai-completions", Enabled: true, Provider: "openai", Model: "gpt-6-luna", MaxTokens: 32, MaxRounds: 1, APIKeyEnv: "RELAY_TEST_KEY", BaseURL: upstream.URL + "/v1"}
	t.Setenv(cfg.APIKeyEnv, "provider-fixture")
	relay, err := (&Service{httpClient: upstream.Client()}).newAssistantRelay(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	for _, tc := range []struct {
		token, path, model string
		status             int
	}{
		{"wrong", "/chat/completions", cfg.Model, 404}, {relay.Token, "/responses", cfg.Model, 404}, {relay.Token, "/chat/completions", "another", 400}, {relay.Token, "/chat/completions", cfg.Model, 200}, {relay.Token, "/chat/completions", cfg.Model, 429},
	} {
		req, _ := http.NewRequest("POST", relay.URL+tc.path, strings.NewReader(fmt.Sprintf(`{"model":%q,"stream":true,"tools":[{}],"max_tokens":99999}`, tc.model)))
		req.Header.Set("Authorization", "Bearer "+tc.token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != tc.status || strings.Contains(string(body), "provider-fixture") {
			t.Fatalf("unexpected relay response %d", res.StatusCode)
		}
	}
	if relay.Usage() != 10 || calls != 1 || relay.Failure() != errAssistantRounds {
		t.Fatalf("calls=%d usage=%d failure=%v", calls, relay.Usage(), relay.Failure())
	}
}

func TestAssistantRelayCloseDrainsActiveRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		close(canceled)
		<-release
		return nil, r.Context().Err()
	})
	cfg := AssistantConfig{API: "openai-completions", Enabled: true, Provider: "openai", Model: "fixture", BaseURL: "http://localhost/v1", APIKeyEnv: "RELAY_TEST_KEY"}
	t.Setenv(cfg.APIKeyEnv, "fixture")
	relay, err := (&Service{httpClient: &http.Client{Transport: transport}}).newAssistantRelay(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	defer close(release)
	req, err := http.NewRequestWithContext(ctx, "POST", relay.URL+"/chat/completions", strings.NewReader(`{"model":"fixture","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+relay.Token)
	go func() {
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	wait := func(ch <-chan struct{}) {
		t.Helper()
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	wait(entered)
	closed := make(chan struct{})
	go func() { relay.Close(); close(closed) }()
	wait(canceled)
	select {
	case <-closed:
		t.Fatal("Close returned before the upstream request finished")
	default:
	}
	release <- struct{}{}
	wait(closed)
	if relay.Failure() != errAssistantNetwork {
		t.Fatalf("unexpected relay failure %v", relay.Failure())
	}
}

func TestAssistantRelayFinalReserve(t *testing.T) {
	for _, tc := range []struct {
		name                                 string
		configured, total, toolCap, finalCap int
	}{
		{"default", 0, 16384, 12288, 4096},
		{"explicit-small", 129, 129, 96, 33},
		{"explicit-previous-default", 2048, 2048, 1536, 512},
		{"maximum", 32768, 32768, 28672, 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caps := make(chan int, 2)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p struct {
					Cap int `json:"max_completion_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				caps <- p.Cap
				fmt.Fprintf(w, "data: {\"usage\":{\"completion_tokens\":%d,\"total_tokens\":%d}}\n\ndata: [DONE]\n\n", p.Cap, p.Cap)
			}))
			defer upstream.Close()
			cfg := AssistantConfig{Enabled: true, Provider: "openai", API: "openai-completions", Model: "fixture", APIKeyEnv: "RELAY_TEST_KEY", BaseURL: upstream.URL + "/v1", MaxTokens: tc.configured}
			cfg.defaults()
			if cfg.MaxTokens != tc.total {
				t.Fatalf("run allowance %d, want %d", cfg.MaxTokens, tc.total)
			}
			t.Setenv(cfg.APIKeyEnv, "fixture")
			relay, err := (&Service{httpClient: upstream.Client()}).newAssistantRelay(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer relay.Close()
			for _, step := range []struct {
				tools string
				want  int
			}{{`,"tools":[{}]`, tc.toolCap}, {"", tc.finalCap}} {
				req, err := http.NewRequestWithContext(t.Context(), "POST", relay.URL+"/chat/completions", strings.NewReader(`{"model":"fixture","stream":true`+step.tools+"}"))
				if err != nil {
					t.Fatal(err)
				}
				req.Header.Set("Authorization", "Bearer "+relay.Token)
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_, err = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if err != nil || resp.StatusCode != 200 {
					t.Fatalf("relay status %d err %v", resp.StatusCode, err)
				}
				if got := <-caps; got != step.want {
					t.Fatalf("upstream cap %d, want %d", got, step.want)
				}
			}
			if relay.Usage() != tc.total {
				t.Fatalf("usage %d, want %d", relay.Usage(), tc.total)
			}
		})
	}
}
