// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAssistantAnthropicLiveEmbedded(t *testing.T) {
	if os.Getenv("ROUTER_TEST_LIVE_EMBEDDED_ANTHROPIC") != "1" {
		t.Skip("opt-in official Anthropic Messages test")
	}
	if os.Getenv("ANTHROPIC_API_KEY") == "" {
		t.Fatal("credential unavailable")
	}
	const model = "claude-sonnet-4-6"
	var statuses []int
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != "https://api.anthropic.com/v1/messages" || len(statuses) >= 2 {
			return nil, errAssistantConfig
		}
		resp, err := http.DefaultTransport.RoundTrip(r)
		if resp != nil {
			statuses = append(statuses, resp.StatusCode)
		}
		return resp, err
	})}
	cfg := AssistantConfig{Enabled: true, Provider: "anthropic", API: "anthropic-messages", Model: model, APIKeyEnv: "ANTHROPIC_API_KEY", MaxTokens: 1024, MaxRounds: 2, MaxToolCalls: 1, ReasoningEffort: "low"}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	tool := map[string]any{"type": "function", "function": map[string]any{"name": "fixtureCount", "description": "Return the synthetic count.", "parameters": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}}}
	calls := 0
	var answer strings.Builder
	usage, err := (&Service{httpClient: client}).runEmbeddedAssistant(ctx, cfg, []assistantMessage{{Role: "user", Content: "Call fixtureCount exactly once. Reply with only the returned count."}}, []map[string]any{tool}, func(name string, args json.RawMessage) (any, error) {
		calls++
		var fields map[string]any
		if calls != 1 || name != "fixtureCount" || json.Unmarshal(args, &fields) != nil || fields == nil || len(fields) != 0 {
			return nil, invalidToolArgs
		}
		return map[string]int{"count": 7319}, nil
	}, func(s string) { answer.WriteString(s) })
	passed := err == nil && len(statuses) == 2 && statuses[0] == 200 && statuses[1] == 200 && calls == 1 && usage > 0 && strings.TrimSpace(strings.TrimSuffix(answer.String(), "\n\nThis answer uses the data gathered before the run limit.")) == "7319"
	t.Logf("anthropic_conformance model=%s http=%v usage_tokens=%d passed=%t", model, statuses, usage, passed)
	if !passed {
		t.Fail()
	}
}
