// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"

	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssistantResponsesLengthParity(t *testing.T) {
	testAssistantResponsesWire(t, "length")
}

func TestAssistantResponsesTableCompletionParity(t *testing.T) {
	testAssistantResponsesWire(t, "table")
}

func TestAssistantChangeDiscoveryWire(t *testing.T) { testAssistantResponsesWire(t, "change") }

func testAssistantResponsesWire(t *testing.T, scenario string) {
	complete := scenario == "table"
	change := scenario == "change"
	cli := os.Getenv("ROUTER_TEST_PI_CLI")
	if cli == "" {
		t.Skip("set ROUTER_TEST_PI_CLI to the installed Pi CLI entry")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, backend := range []string{"embedded", "external"} {
		t.Run(backend, func(t *testing.T) {
			root, operator, sessions := t.TempDir(), t.TempDir(), t.TempDir()
			exe := filepath.Join(root, "pi")
			wrapper := `#!/bin/sh
exec "$TEST_NODE" "$TEST_CLI" "$@"
`
			write(exe, wrapper)
			t.Setenv("TEST_NODE", node)
			t.Setenv("TEST_CLI", cli)
			t.Setenv("PI_CODING_AGENT_DIR", operator)
			t.Setenv("PI_CODING_AGENT_SESSION_DIR", sessions)
			key := "synthetic-" + backend
			observed, called := 0, 0
			tools := assistantReadToolDefinitions()[:1]
			toolName := "getAdminReportSummary"
			answer := "Ready"
			if complete {
				toolName = "listModelCatalog"
				tools = []map[string]any{{"type": "function", "function": map[string]any{"name": toolName, "description": "Read the catalog", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}}
				answer = "The catalog lists 24 models. The table shows their prices."
			}
			manifestTools := assistantChangeManifest{definitions: []map[string]any{assistantInputDefinition([]string{"putProvider"})}}
			if change {
				toolName = assistantChangeTool
				tools = []map[string]any{assistantChangeDefinition()}
			}
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				observed++
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Error("wrong operator credential")
				}
				var req struct {
					Max   int `json:"max_output_tokens"`
					Input []struct {
						Type   string
						CallID string `json:"call_id"`
						Output string
					}
					Tools []json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					return
				}
				caps := []int{96, 95, 32}
				if complete {
					caps = []int{1536, 1535}
				}
				if change {
					caps = []int{1536, 1535, 1534}
				}
				if observed > len(caps) || req.Max != caps[observed-1] || (len(req.Tools) == 0) != (observed == 3 && !change) {
					t.Errorf("unexpected round %d cap %d tools %d", observed, req.Max, len(req.Tools))
					return
				}
				if change && observed == 1 {
					catalog, _ := json.Marshal(req.Tools)
					if !strings.Contains(string(catalog), assistantChangeTool) || strings.Contains(string(catalog), "putProvider") || strings.Contains(string(catalog), assistantInputTool) {
						t.Error("expected only the discovery interface for changes")
					}
				}
				if observed > 1 {
					found := false
					for _, item := range req.Input {
						if item.Type == "function_call_output" && item.CallID == "scoped1" {
							found = true
							if change && !strings.Contains(item.Output, "putProvider") {
								t.Error("missing discovered form")
							}
							if complete && (!strings.Contains(item.Output, "table_blocks") || !strings.Contains(item.Output, "model-23")) {
								t.Error("compact table missing from provider request")
							}
						}
					}
					if !found {
						t.Error("missing completed read")
					}
				}
				if change && observed == 3 {
					found := false
					for _, item := range req.Input {
						if item.Type == "function_call_output" && item.CallID == "scoped2" {
							found = strings.Contains(item.Output, "cancelled") && !strings.Contains(item.Output, "putProvider")
						}
					}
					if !found {
						t.Error("missing correlated status-only result")
					}
				}
				w.Header().Set("Content-Type", "text/event-stream")
				send := func(kind string, fields map[string]any) {
					fields["type"] = kind
					raw, _ := json.Marshal(fields)
					fmt.Fprintf(w, "event: %s\ndata: %s\n\n", kind, raw)
				}
				send("response.created", map[string]any{"response": map[string]any{"id": "gpt-6-luna", "model": "gpt-6-luna"}})
				item := map[string]any{"type": "function_call", "id": fmt.Sprint("fc_", observed), "name": toolName, "call_id": fmt.Sprint("scoped", observed), "arguments": "{}"}
				if change && observed == 2 {
					item["arguments"] = `{"tool":"request_input","arguments":{"operation":"putProvider","params":{},"fields":["dialect"]}}`
				}
				textRound := observed >= 2 && (!change || observed == 3)
				if textRound {
					item = map[string]any{"type": "message", "id": "msg_3", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": answer, "annotations": []any{}}}}
				}
				send("response.output_item.added", map[string]any{"output_index": 0, "item": item})
				if textRound {
					send("response.output_text.delta", map[string]any{"delta": answer, "output_index": 0, "content_index": 0})
				}
				send("response.output_item.done", map[string]any{"output_index": 0, "item": item})
				kind, status, n := "response.completed", "completed", 1
				if complete && observed == 2 {
					n = 128
				}
				var details map[string]string
				if observed >= 2 && scenario == "length" {
					kind, status = "response.incomplete", "incomplete"
					n = req.Max
					details = map[string]string{"reason": "max_output_tokens"}
				}
				send(kind, map[string]any{"response": map[string]any{"status": status, "incomplete_details": details, "id": "gpt-6-luna", "model": "gpt-6-luna", "output": []any{item}, "usage": map[string]int{"input_tokens": 9, "output_tokens": n, "total_tokens": 9 + n}}})
			}))
			defer upstream.Close()
			pass := []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR", "TEST_NODE", "TEST_CLI"}
			provider := map[string]any{"baseUrl": upstream.URL + "/v1", "api": "openai-responses", "models": []map[string]any{{"id": "gpt-6-luna", "contextWindow": 32768, "maxTokens": 2048, "reasoning": true, "input": []string{"text"}}}}
			t.Setenv("EXTERNAL_FIXTURE_KEY", key)
			provider["apiKey"] = "$EXTERNAL_FIXTURE_KEY"
			pass = append(pass, "EXTERNAL_FIXTURE_KEY")
			manifest, err := json.Marshal(map[string]any{"providers": map[string]any{"operator": provider}})
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(operator, "models.json"), string(manifest))
			cfg := AssistantConfig{Enabled: true, Provider: "operator", Model: "gpt-6-luna", Backend: AssistantBackendConfig{Mode: "external_process", ExternalProcess: &AssistantExternalProcessConfig{Executable: exe, PassEnv: pass}}}
			cfg.API = "openai-responses"
			cfg.MaxTokens = 128
			if complete || change {
				cfg.MaxTokens = 2048
			}
			cfg.MaxRounds = 2
			cfg.MaxToolCalls = 2
			if change {
				cfg.MaxRounds, cfg.MaxToolCalls = 4, 4
			}
			if backend == "embedded" {
				cfg.Backend = AssistantBackendConfig{}
				cfg.APIKeyEnv = "EXTERNAL_FIXTURE_KEY"
				cfg.Provider = "openai"
				cfg.BaseURL = upstream.URL + "/v1"
			}
			s := Service{instanceBaseDir: root, httpClient: upstream.Client()}
			var reply strings.Builder
			used, err := s.runAssistantTurn(t.Context(), cfg, []assistantMessage{{"user", "Hello"}}, tools, func(name string, args json.RawMessage) (any, error) {
				called++
				if name != toolName {
					t.Error("unexpected tool call")
				}
				if change {
					resolved, nested, err := manifestTools.resolve(args)
					if err != nil {
						return nil, err
					}
					if called == 1 && resolved == "" {
						return map[string]any{"tools": manifestTools.definitions}, nil
					}
					if resolved != assistantInputTool || !strings.Contains(string(nested), "putProvider") {
						t.Error("lost nested operation")
					}
					return map[string]string{"status": "cancelled"}, nil
				}
				if complete {
					rows := make([]map[string]any, 24)
					for i := range rows {
						rows[i] = map[string]any{"model_ref": fmt.Sprintf("model-%d", i), "inputPricePerMillionUsd": 1, "outputPricePerMillionUsd": 2}
					}
					return rememberAssistantRead(map[string]assistantChartRead{}, "fixture-read", name, map[string]any{"rows": rows})
				}
				return map[string]int{"count": 7341}, nil
			}, func(delta string) { reply.WriteString(delta) })
			t.Logf("observed=%d called=%d usage=%d err=%v", observed, called, used, err)
			if change {
				if err != nil || observed != 3 || called != 2 || reply.String() != answer {
					t.Fatal("deferred dispatch failed")
				}
				return
			}
			if complete {
				if err != nil || called != 1 || observed != 2 || used != 147 || !strings.Contains(reply.String(), answer) {
					t.Fatal("missing completed table answer")
				}
				return
			}
			wantRounds, wantUsage := 2, 114
			if backend == "embedded" {
				wantRounds, wantUsage = 3, 155
			}
			if !errors.Is(err, errAssistantTokens) || called != 1 || observed != wantRounds || used != wantUsage || !strings.Contains(reply.String(), "Ready") {
				t.Fail()
			}
		})
	}
}
