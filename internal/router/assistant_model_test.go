// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssistantModelReadLoop(t *testing.T) {
	for _, provider := range []string{"openai", "openrouter"} {
		t.Run(provider, func(t *testing.T) {
			marker := "sk-proj-" + strings.Repeat("x", 30)
			turns := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("unexpected provider endpoint or auth")
				}
				body, _ := io.ReadAll(r.Body)
				if strings.Contains(string(body), marker) {
					t.Error("credential reached provider")
				}
				var p struct {
					Messages []struct {
						Role, Content string
						ID            string `json:"tool_call_id"`
					}
					Max   int `json:"max_completion_tokens"`
					Model string
				}
				if json.Unmarshal(body, &p) != nil || p.Model != "test-model" {
					t.Error("invalid request")
				}
				turns++
				if turns == 1 {
					if p.Max != 32 || len(p.Messages) != 2 {
						t.Error("unexpected first request")
					}
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"read","arguments":"{}"}}]}}],"usage":{"total_tokens":12,"completion_tokens":2}}`)
					return
				}
				last := p.Messages[len(p.Messages)-1]
				if p.Max != 30 || last.Role != "tool" || last.ID != "a" || !strings.Contains(last.Content, "data") {
					t.Error("invalid tool continuation")
				}
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"finished"}}],"usage":{"total_tokens":19,"completion_tokens":3}}`)
			}))
			defer srv.Close()
			cfg := AssistantConfig{Provider: provider, Model: "test-model", MaxTokens: 32, APIKeyEnv: "ASSISTANT_TEST_KEY", BaseURL: srv.URL + "/v1"}
			t.Setenv(cfg.APIKeyEnv, "fixture")
			defs := []map[string]any{{"type": "function", "function": map[string]any{"name": "read"}}}
			n := 0
			answer, used, err := (&Service{httpClient: srv.Client()}).runAssistantModel(context.Background(), cfg, []assistantMessage{{"user", marker}}, defs, func(name string, args json.RawMessage) (any, error) {
				n++
				if name != "read" || string(args) != "{}" {
					t.Error("wrong callback")
				}
				return marker, nil
			})
			if err != nil || answer != "finished" || used != 31 || turns != 2 || n != 1 {
				t.Fatalf("turns=%d callbacks=%d used=%d err=%v", turns, n, used, err)
			}
		})
	}
}

func TestAssistantModelRejectsInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"upstream", 502, "private details"},
		{"oversize", 200, strings.Repeat(" ", assistantModelBytes+1)},
		{"malformed", 200, "private details"},
		{"unlisted tool", 200, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"private details","arguments":"{}"}}]}}],"usage":{"total_tokens":3,"completion_tokens":1}}`},
		{"budget exhausted", 200, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"a","type":"function","function":{"name":"read","arguments":"{}"}}]}}],"usage":{"total_tokens":9,"completion_tokens":8}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.status); io.WriteString(w, tc.body) }))
			defer srv.Close()
			cfg := AssistantConfig{Provider: "openai", BaseURL: srv.URL, APIKeyEnv: "ASSISTANT_TEST_KEY", MaxTokens: 8}
			t.Setenv(cfg.APIKeyEnv, "fixture")
			s := Service{httpClient: srv.Client()}
			_, _, err := s.runAssistantModel(context.Background(), cfg, []assistantMessage{{"user", "hi"}}, []map[string]any{{"type": "function", "function": map[string]any{"name": "read"}}}, func(string, json.RawMessage) (any, error) { t.Fatal("unexpected dispatch"); return nil, nil })
			if err == nil || strings.Contains(err.Error(), "private details") {
				t.Fatal("expected content-free error")
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			_, _, err = s.runAssistantModel(ctx, cfg, []assistantMessage{{"user", "hi"}}, nil, nil)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation: %v", err)
			}
		})
	}
}

func TestAssistantModelStopsRepeatedToolRequests(t *testing.T) {
	requests, callbacks := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call-%d","type":"function","function":{"name":"read","arguments":"{}"}}]}}],"usage":{"total_tokens":4,"completion_tokens":1}}`, requests)
	}))
	defer srv.Close()
	cfg := AssistantConfig{Enabled: true, BaseURL: srv.URL, APIKeyEnv: "ASSISTANT_TEST_KEY"}
	t.Setenv(cfg.APIKeyEnv, "fixture")
	tools := []map[string]any{{"type": "function", "function": map[string]any{"name": "read"}}}
	_, used, err := (&Service{httpClient: srv.Client()}).runAssistantModel(context.Background(), cfg, []assistantMessage{{"user", "show usage"}}, tools, func(string, json.RawMessage) (any, error) { callbacks++; return "ok", nil })
	if !errors.Is(err, errAssistantLimit) || requests != assistantModelRounds || callbacks != requests-1 || used != 4*requests {
		t.Fatalf("requests=%d callbacks=%d usage=%d err=%v", requests, callbacks, used, err)
	}
}
