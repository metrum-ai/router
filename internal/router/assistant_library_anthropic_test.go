// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cloudwego/eino/schema"
)

const anthropicStart = `{"type":"message_start","message":{"usage":{"input_tokens":11,"cache_read_input_tokens":4,"cache_creation_input_tokens":2,"output_tokens":1}}}`

func anthropicFrames(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "data: %s\n\n", e)
	}
	return b.String()
}
func TestLibraryAnthropicRunner(t *testing.T) {
	var rounds atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/messages" || r.Header.Get("X-Api-Key") != "fixture" || r.Header.Get("Authorization") != "" || r.Header.Get("Anthropic-Version") != "2023-06-01" {
			t.Error("incorrect upstream path or authentication")
		}
		var p struct {
			Model, System string
			Stream        bool
			Thinking      struct{ Type string }
			Tools         []struct {
				Name   string
				Schema json.RawMessage `json:"input_schema"`
			}
			Max      int `json:"max_tokens"`
			Messages []struct {
				Role    string
				Content []map[string]any
			}
		}
		decoder := json.NewDecoder(r.Body)
		decoder.UseNumber()
		if decoder.Decode(&p) != nil || p.Model != "fixture-model" || p.System == "" || !p.Stream || p.Max <= 0 || p.Thinking.Type != "adaptive" {
			t.Error("incorrect native request")
			return
		}
		var events []string
		events = append(events, anthropicStart)
		switch rounds.Add(1) {
		case 1:
			if len(p.Tools) != 1 || p.Tools[0].Name != "lookup" || len(p.Tools[0].Schema) == 0 {
				t.Error("missing tool schema")
			}
			events = append(events,
				`{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"private"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signed"}}`,
				`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"-proof"}}`,
				`{"type":"content_block_stop","index":0}`,
				`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque"}}`,
				`{"type":"content_block_stop","index":1}`,
				`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","id":"lookup-1","name":"lookup","input":{}}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"{\"n\":"}}`,
				`{"type":"content_block_delta","index":2,"delta":{"type":"input_json_delta","partial_json":"9007199254740993}"}}`,
				`{"type":"content_block_stop","index":2}`,
				`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":7}}`)
		case 2:
			if len(p.Messages) != 3 {
				t.Errorf("got %d messages", len(p.Messages))
				return
			}
			b := p.Messages[1].Content
			if len(b) != 3 || b[0]["thinking"] != "private" || b[0]["signature"] != "signed-proof" || b[1]["data"] != "opaque" || b[2]["id"] != "lookup-1" || b[2]["input"].(map[string]any)["n"] != json.Number("9007199254740993") {
				t.Error("native block replay differs")
			}
			b = p.Messages[2].Content
			if len(b) != 1 || b[0]["tool_use_id"] != "lookup-1" || b[0]["type"] != "tool_result" {
				t.Error("missing correlated result")
			}
			events = append(events, `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`, `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"visible"}}`, `{"type":"content_block_stop","index":0}`, `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)
		default:
			t.Error("extra model request")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, anthropicFrames(append(events, `{"type":"message_stop"}`)...))
	}))
	defer upstream.Close()
	t.Setenv("FIXTURE_ANTHROPIC_TOKEN", "fixture")
	cfg := AssistantConfig{Enabled: true, Provider: "anthropic", Model: "fixture-model", APIKeyEnv: "FIXTURE_ANTHROPIC_TOKEN", BaseURL: upstream.URL + "/v1"}
	defs := []map[string]any{{"function": map[string]any{"name": "lookup", "description": "Fixture lookup", "parameters": map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer"}}}}}}
	var visible strings.Builder
	calls := 0
	used, err := (&Service{httpClient: upstream.Client()}).runEmbeddedAssistant(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "fixture"}}, defs, func(name string, args json.RawMessage) (any, error) {
		calls++
		if name != "lookup" || string(args) != `{"n":9007199254740993}` {
			t.Error("tool input changed")
		}
		return map[string]any{"status": "ok"}, nil
	}, func(s string) { visible.WriteString(s) })
	if err != nil || rounds.Load() != 2 || calls != 1 || used != 44 || visible.String() != "visible" {
		t.Fatalf("err=%v rounds=%d calls=%d usage=%d visible match=%t", err, rounds.Load(), calls, used, visible.String() == "visible")
	}
}

func TestLibraryAnthropicRejectsBrokenStreams(t *testing.T) {
	for _, events := range [][]string{
		{anthropicStart},
		{anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"private"}}`, `{"type":"content_block_stop","index":0}`},
		{anthropicStart, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`, `{"type":"message_stop"}`},
		{anthropicStart, `{"type":"content_block_stop","index":12}`},
	} {
		r, w := schema.Pipe[*schema.Message](4)
		var turn anthropicLibraryTurn
		err := readAnthropicLibraryEvents(strings.NewReader(anthropicFrames(events...)), func(data []byte) (bool, error) { return turn.accept(data, w) })
		w.Close()
		r.Close()
		if err == nil {
			t.Fatal("accepted broken stream")
		}
	}
}
func TestLibraryAnthropicCredentialOrigin(t *testing.T) {
	cfg := AssistantConfig{Enabled: true, Provider: "anthropic", Model: "fixture"}
	cfg.defaults()
	if cfg.API != "anthropic-messages" || cfg.validate() != nil {
		t.Fatal("default config invalid")
	}
	cfg.BaseURL = "https://example.invalid"
	if cfg.validate() == nil {
		t.Fatal("accepted official credential on foreign origin")
	}
}
