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
	"os"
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
					if p.Max != 24 || len(p.Messages) != 2 {
						t.Error("unexpected first request")
					}
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"a","type":"function","function":{"name":"read","arguments":"{}"}}]}}],"usage":{"total_tokens":12,"completion_tokens":2}}`)
					return
				}
				last := p.Messages[len(p.Messages)-1]
				if p.Max != 22 || last.Role != "tool" || last.ID != "a" || !strings.Contains(last.Content, "data") {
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

func TestAssistantFinalAnswerAtRunBound(t *testing.T) {
	data, err := os.ReadFile("testdata/assistant/openai-multi-read.json")
	if err != nil {
		t.Fatal(err)
	}
	var turns []json.RawMessage
	if err = json.Unmarshal(data, &turns); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		class                 string
		rounds, calls, tokens int
	}{
		{"rounds", 2, 24, 512}, {"tool-calls", 12, 2, 512}, {"tokens", 12, 24, 38},
	} {
		t.Run(tc.class, func(t *testing.T) {
			requests, reads, spent := 0, 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var p struct {
					Tools    []json.RawMessage
					Messages []assistantModelTurn
					Cap      int `json:"max_completion_tokens"`
				}
				if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
					t.Error(err)
				}
				if requests >= 3 {
					t.Error("extra model call")
					http.Error(w, "extra", 500)
					return
				}
				if requests == 2 {
					if len(p.Tools) > 0 || p.Messages[len(p.Messages)-2].Role != "tool" || p.Cap > tc.tokens-spent {
						t.Error("invalid final synthesis request")
					}
				}
				var response map[string]any
				json.Unmarshal(turns[requests], &response)
				if tc.class == "tokens" && requests == 2 {
					response["usage"] = map[string]int{"completion_tokens": 4, "total_tokens": 40}
					response["choices"] = []any{map[string]any{"message": assistantMessage{"assistant", "12 requests"}}}
				}
				spent += []int{15, 13, 0}[requests]
				requests++
				json.NewEncoder(w).Encode(response)
			}))
			defer srv.Close()
			cfg := AssistantConfig{Enabled: true, BaseURL: srv.URL, APIKeyEnv: "ASSISTANT_TEST_KEY", MaxRounds: tc.rounds, MaxToolCalls: tc.calls, MaxTokens: tc.tokens}
			t.Setenv(cfg.APIKeyEnv, "fixture")
			answer, _, err := (&Service{httpClient: srv.Client()}).runAssistantModel(context.Background(), cfg, []assistantMessage{{"user", "Summarize and chart request volume"}}, assistantReadToolDefinitions(), func(string, json.RawMessage) (any, error) { reads++; return map[string]int{"requests": 12}, nil })
			if err != nil || reads != 2 || requests != 3 || !strings.Contains(answer, "12") || !strings.Contains(answer, "("+tc.class+")") {
				t.Fatalf("calls=%d reads=%d answer=%q err=%v", requests, reads, answer, err)
			}
		})
	}
}
func TestAssistantAdmissionLimits(t *testing.T) {
	cfg := AssistantConfig{RequestsPerMinute: 1, DailyTokenBudget: 16}
	var limits assistantLimits
	if _, f := limits.reserve(cfg, 17); f.class != "daily-budget" {
		t.Fatal(f)
	}
	if _, f := limits.reserve(cfg, 8); f.class != "" {
		t.Fatal(f)
	}
	if _, f := limits.reserve(cfg, 8); f.class != "rate-limit" {
		t.Fatal(f)
	}
}
