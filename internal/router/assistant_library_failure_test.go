// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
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

func TestLibraryResponsesReservedFinal(t *testing.T) {
	for _, mode := range []string{"completed", "incomplete", "empty", "unsolicited-tool", "prior-read", "cancel"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			requests := atomic.Int32{}
			finalEntered := make(chan struct{})
			upstreamStopped := make(chan struct{})
			send := func(w http.ResponseWriter, data string) {
				fmt.Fprintf(w, "data: %s\n\n", data)
				w.(http.Flusher).Flush()
			}
			terminal := func(kind string, input, output int) string {
				return fmt.Sprintf(`{"type":"response.%s","response":{"incomplete_details":{"reason":"max_output_tokens"},"usage":{"input_tokens":%d,"output_tokens":%d,"total_tokens":%d}}}`, kind, input, output, input+output)
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Tools []json.RawMessage
					Max   int `json:"max_output_tokens"`
					Input json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				round := requests.Add(1)
				if mode == "prior-read" {
					if round == 1 {
						send(w, `{"type":"response.output_item.done","item":{"type":"function_call","name":"lookup","arguments":"{}","call_id":"completed-read"}}`)
						send(w, terminal("completed", 3, 2))
						return
					}
					round--
				}
				switch round {
				case 1:
					wantMax := 12
					if mode == "prior-read" {
						wantMax -= 2
					}
					if len(body.Tools) == 0 || body.Max != wantMax {
						t.Errorf("first cap=%d tools=%d", body.Max, len(body.Tools))
					}
					send(w, `{"type":"response.output_text.delta","delta":"partial text"}`)
					send(w, `{"type":"response.output_item.done","item":{"type":"function_call","name":"lookup","arguments":"{}","call_id":"never-dispatch"}}`)
					send(w, terminal("incomplete", 5, 10))
				case 2:
					if len(body.Tools) != 0 || body.Max != 4 || bytes.Contains(body.Input, []byte("never-dispatch")) || bytes.Contains(body.Input, []byte("partial text")) {
						t.Errorf("invalid final request, cap=%d", body.Max)
					}
					if mode == "prior-read" && (!bytes.Contains(body.Input, []byte("settled-fixture-value")) || !bytes.Contains(body.Input, []byte("completed-read"))) {
						t.Error("lost completed tool history")
					}
					close(finalEntered)
					switch mode {
					case "completed", "prior-read":
						send(w, `{"type":"response.output_text.delta","delta":"finished summary"}`)
						send(w, terminal("completed", 7, 3))
					case "incomplete":
						send(w, terminal("incomplete", 7, 4))
					case "empty":
						send(w, terminal("completed", 7, 1))
					case "unsolicited-tool":
						send(w, `{"type":"response.output_item.done","item":{"type":"function_call","name":"lookup","arguments":"{}","call_id":"forbidden"}}`)
						send(w, terminal("completed", 7, 1))
					case "cancel":
						w.WriteHeader(200)
						w.(http.Flusher).Flush()
						<-r.Context().Done()
						close(upstreamStopped)
					}
				default:
					t.Error("more than one final attempt")
				}
			}))
			defer upstream.Close()
			if mode == "cancel" {
				go func() {
					select {
					case <-finalEntered:
						cancel()
					case <-ctx.Done():
					}
				}()
			}
			t.Setenv("FIXTURE_MODEL_TOKEN", "fixture")
			cfg := AssistantConfig{Enabled: true, BaseURL: upstream.URL, APIKeyEnv: "FIXTURE_MODEL_TOKEN", MaxTokens: 16}
			var text strings.Builder
			toolCalls := 0
			used, err := (&Service{httpClient: upstream.Client()}).runEmbeddedAssistant(ctx, cfg, []assistantMessage{{Role: "user", Content: "test"}},
				[]map[string]any{{"function": map[string]any{"name": "lookup", "parameters": map[string]any{"type": "object"}}}},
				func(string, json.RawMessage) (any, error) {
					toolCalls++
					if mode == "prior-read" && toolCalls == 1 {
						return "settled-fixture-value", nil
					}
					t.Error("executed incomplete or final tool")
					return nil, nil
				},
				func(delta string) { text.WriteString(delta) })
			expectedCalls := int32(2)
			if mode == "prior-read" {
				expectedCalls++
			}
			if requests.Load() != expectedCalls || strings.Count(text.String(), "partial text") != 1 || !strings.Contains(text.String(), "cut short") || strings.Contains(text.String(), "Final summary from completed reads:") {
				t.Fatalf("requests=%d text=%q err=%v", requests.Load(), text.String(), err)
			}
			switch mode {
			case "completed", "prior-read":
				expectedUsage := 25
				if mode == "prior-read" {
					expectedUsage += 5
				}
				if err != nil || used != expectedUsage || !strings.Contains(text.String(), "finished summary") {
					t.Fatalf("used=%d err=%v text=%q", used, err, text.String())
				}
			case "incomplete":
				if !errors.Is(err, errAssistantTokens) || used != 26 {
					t.Fatalf("used=%d err=%v", used, err)
				}
			case "cancel":
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancel: %v", err)
				}
				select {
				case <-upstreamStopped:
				case <-time.After(time.Second):
					t.Fatal("upstream not canceled")
				}
			default:
				if err == nil {
					t.Fatal("invalid final silently succeeded")
				}
			}
		})
	}
}

func TestLibraryResponsesFinalReserveRequiresVerifiedTruncation(t *testing.T) {
	for _, tc := range []struct {
		name, reason   string
		total, charged int
		want           error
	}{
		{"filtered", "content_filter", 11, 11, errAssistantTokens},
		{"invalid usage", "max_output_tokens", 14, 12, errAssistantModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				fmt.Fprintf(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":%q},\"usage\":{\"input_tokens\":3,\"output_tokens\":8,\"total_tokens\":%d}}}\n\n", tc.reason, tc.total)
			}))
			defer upstream.Close()
			t.Setenv("FIXTURE_MODEL_TOKEN", "fixture")
			cfg := AssistantConfig{Enabled: true, BaseURL: upstream.URL, APIKeyEnv: "FIXTURE_MODEL_TOKEN", MaxTokens: 16}
			used, err := (&Service{httpClient: upstream.Client()}).runEmbeddedAssistant(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "fixture"}}, nil, nil, nil)
			if requests.Load() != 1 || used != tc.charged || !errors.Is(err, tc.want) {
				t.Fatalf("requests=%d used=%d err=%v", requests.Load(), used, err)
			}
		})
	}
}
