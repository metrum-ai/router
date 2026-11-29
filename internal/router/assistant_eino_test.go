// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAssistantEmbeddedTextProviderContract(t *testing.T) {
	for _, tc := range []struct {
		name, response, class string
		status, usage         int
	}{
		{"complete", `{"choices":[{"message":{"role":"assistant","content":"ready"}}],"usage":{"total_tokens":12,"completion_tokens":4}}`, "", 200, 12},
		{"provider-budget", `{"choices":[{"message":{"role":"assistant","content":"partial"}}],"usage":{"total_tokens":12,"completion_tokens":9}}`, "assistant-limit", 200, 0},
		{"unexpected-tool", `{"choices":[{"message":{"role":"assistant","tool_calls":[{}]}}],"usage":{"total_tokens":12,"completion_tokens":4}}`, "provider-response", 200, 12},
		{"rejected", `{"error":{"message":"private"}}`, "provider-rate-limit", 429, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				var req struct {
					Messages []assistantMessage
					Max      int `json:"max_completion_tokens"`
					Tools    json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[1].Content != "hello" || req.Max != 8 || req.Tools != nil {
					t.Error("provider contract changed")
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.response))
			}))
			defer upstream.Close()
			cfg := AssistantConfig{Enabled: true, BaseURL: upstream.URL, APIKeyEnv: "ASSISTANT_EMBEDDED_FIXTURE", MaxTokens: 8}
			t.Setenv(cfg.APIKeyEnv, "fixture")
			s := Service{httpClient: upstream.Client()}
			answer, used, err := s.runAssistantModel(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "hello"}})
			if calls != 1 || used != tc.usage {
				t.Fatalf("calls=%d usage=%d err=%v", calls, used, err)
			}
			if tc.class == "" {
				if err != nil || answer != "ready" {
					t.Fatal("missing complete turn", err)
				}
				return
			}
			if answer != "" || classifyAssistantFailure(err).class != tc.class {
				t.Fatalf("unexpected result, class=%s", classifyAssistantFailure(err).class)
			}
		})
	}
}

func TestAssistantStopsAfterOneRead(t *testing.T) {
	calls, reads := 0, 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"c","type":"function","function":{"name":"requestedModels","arguments":"{}"}}]}}],"usage":{"completion_tokens":1,"total_tokens":6}}`))
	}))
	defer provider.Close()
	cfg := AssistantConfig{Enabled: true, APIKeyEnv: "ASSISTANT_ONE_READ_KEY", BaseURL: provider.URL, MaxTokens: 8}
	t.Setenv(cfg.APIKeyEnv, "fixture")
	s := Service{httpClient: provider.Client()}
	_, used, err := s.runAssistantModelWithReads(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "report"}}, []any{"fixture"}, func(string, string) (string, error) { reads++; return "{}", nil }, nil)
	if err == nil || calls != 2 || reads != 1 || used != 12 {
		t.Fatalf("calls=%d reads=%d tokens=%d err=%v", calls, reads, used, err)
	}
}

func TestAssistantChartRejectsOtherTurnReference(t *testing.T) {
	calls := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		name, args := "requestedModels", "{}"
		if calls == 2 {
			name = "render_chart"
			args = `{"source_tool_call_id":"another-turn","kind":"bar","title":"Requests","x":"key","y":"requests"}`
		}
		response := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call", "type": "function", "function": map[string]string{"name": name, "arguments": args}}}}}}, "usage": map[string]int{"completion_tokens": 1, "total_tokens": 2}}
		writeJSON(w, 200, response)
	}))
	defer provider.Close()
	cfg := AssistantConfig{Enabled: true, APIKeyEnv: "ASSISTANT_CHART_TEST_KEY", BaseURL: provider.URL, MaxTokens: 8}
	t.Setenv(cfg.APIKeyEnv, "fixture")
	s := Service{httpClient: provider.Client()}
	_, _, err := s.runAssistantModelWithReads(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "report"}}, []any{"fixture"}, func(string, string) (string, error) { return `{"rows":[]}`, nil }, func(string, any) error { t.Fatal("published unlinked chart"); return nil })
	if err == nil || calls != 2 {
		t.Fatal("expected invalid reference", err, calls)
	}
}
