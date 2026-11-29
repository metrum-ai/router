// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedOpenRouterTools(t *testing.T) {
	t.Setenv("ROUTER_TEST_PROVIDER_TOKEN", "local-fixture")
	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer local-fixture" {
			t.Error("wrong provider transport")
		}
		var p struct {
			Reasoning struct{ Effort string }
			Tools     []json.RawMessage
			Messages  []struct {
				Role    string
				ID      string `json:"tool_call_id"`
				Content string
			}
		}
		if json.NewDecoder(r.Body).Decode(&p) != nil || p.Reasoning.Effort != "medium" || len(p.Tools) != 2 {
			t.Error("missing tool or reasoning configuration")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if !strings.Contains(p.Messages[0].Content, "reports: Interpret usage, cost and performance data.") || strings.Contains(p.Messages[0].Content, "Distinguish totals from rates") {
			t.Error("system instruction must contain only the skill index")
		}
		if requests == 1 {
			fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"read_doc","type":"function","function":{"name":"read_skill","arguments":"{\"name\":\"reports\"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
		} else if requests == 2 {
			last := p.Messages[len(p.Messages)-1]
			if last.Role != "tool" || last.ID != "read_doc" || !strings.Contains(last.Content, "Distinguish totals from rates") {
				t.Error("missing selected router-owned skill")
			}

			fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"lookup","arguments":"{"}}]}}]}`+"\n\n")
			fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"}"}}]},"finish_reason":"tool_calls"}]}`+"\n\n")
		} else {
			last := p.Messages[len(p.Messages)-1]
			if last.Role != "tool" || last.ID != "call_1" || !strings.Contains(last.Content, "invalid-arguments") {
				t.Error("tool failure did not reach model with call id")
			}
			fmt.Fprint(w, "data: "+`{"choices":[{"index":0,"delta":{"content":"Scoped read needs another argument."},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprint(w, "data: "+`{"choices":[],"usage":{"total_tokens":28,"completion_tokens":6}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	t.Logf("configured upstream %s", upstream.URL)
	cfg := AssistantConfig{Enabled: true, Provider: "openrouter", APIKeyEnv: "ROUTER_TEST_PROVIDER_TOKEN", BaseURL: upstream.URL + "/v1", Model: "fixture"}
	var answer strings.Builder
	svc := &Service{httpClient: upstream.Client()}
	used, err := svc.runEmbeddedAssistant(t.Context(), cfg, []assistantMessage{{"user", "read"}}, []map[string]any{{"type": "function", "function": map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}}}, func(name string, arg json.RawMessage) (any, error) {
		if name != "lookup" || string(arg) != "{}" {
			t.Error("fragmented tool call lost data")
		}
		return nil, invalidToolArgs
	}, func(part string) { answer.WriteString(part) })
	if err != nil || requests != 3 || used != 84 || answer.String() != "Scoped read needs another argument." {
		t.Fatalf("requests=%d usage=%d answer=%q error=%v", requests, used, answer.String(), err)
	}
}
