// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLibraryReportsIncompleteStreamBudget(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"partial\"}\n\n")
		fmt.Fprint(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"usage\":{\"input_tokens\":2,\"output_tokens\":6,\"total_tokens\":8}}}\n\n")
	}))
	defer upstream.Close()
	t.Setenv("FIXTURE_MODEL_TOKEN", "fixture")
	// With read_skill available, the relay reserves two of eight tokens for the final answer.
	cfg := AssistantConfig{Enabled: true, BaseURL: upstream.URL, APIKeyEnv: "FIXTURE_MODEL_TOKEN", MaxTokens: 8}
	used, err := (&Service{httpClient: upstream.Client()}).runEmbeddedAssistant(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "fixture"}}, nil, nil, nil)
	if !errors.Is(err, errAssistantTokens) || used != 8 {
		t.Fatalf("usage=%d err=%v", used, err)
	}
}
