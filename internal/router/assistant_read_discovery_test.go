// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssistantReadDiscoveryGrants(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	r := httptest.NewRequest("POST", "/", nil)
	sub := adminAuthSubject{subject: "basic:viewer", domain: "local/test", source: "basic"}
	grants := []string{"p, basic:viewer, local/test, admin:assistant, use", "p, basic:viewer, local/test, admin:reports, read"}
	setSandboxTestGrants(t, s, grants)
	tools, available, _ := s.assistantReadCatalog(r, sub)
	before, _ := json.Marshal(tools)
	tools, d := compactAssistantReads(tools, available)
	after, _ := json.Marshal(tools)
	t.Logf("reports-only tool definitions: %d -> %d JSON bytes", len(before), len(after))
	if len(after) >= len(before) || strings.Contains(string(after), "usageByCaller") || available["usageByCaller"] || !available["getAdminReportSummary"] || !available[assistantDiscoverReads] {
		t.Fatal("incorrect compact manifest")
	}
	call := json.RawMessage(`{"operation":"usageByCaller","arguments":{"since":"24h"}}`)
	if _, _, err := d.resolve(call); err != unavailableTool {
		t.Fatal("accepted before discovery", err)
	}
	result, err := d.discover(s, r, sub, json.RawMessage(`{"category":"usage"}`))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result)
	if !strings.Contains(string(b), "usageByCaller") || strings.Contains(string(b), "getAdminSecurityOverview") {
		t.Fatal("wrong discovery scope")
	}
	name, args, err := d.resolve(call)
	if err != nil || name != "usageByCaller" || string(args) != `{"since":"24h"}` {
		t.Fatal("resolution", err)
	}
	for _, bad := range []string{`{"operation":"putProvider","arguments":{}}`, `{"operation":"getAdminSecurityOverview","arguments":{}}`, `{"operation":"chart_metrics","arguments":{}}`, `{"operation":"usageByCaller","arguments":{"scope":"global"}}`, `{"operation":"usageByCaller","arguments":{},"arguments":{}}`, `{"operation":"usageByCaller","arguments":null}`} {
		if _, _, err := d.resolve(json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	setSandboxTestGrants(t, s, grants[:1])
	if _, err := d.discover(s, r, sub, json.RawMessage(`{"category":"usage"}`)); err != unavailableTool {
		t.Fatal("stale discovery", err)
	}
	if _, err := s.assistantRegistryRead(r, sub, name, args); err != forbiddenTool {
		t.Fatal("stale dispatch", err)
	}
	setSandboxTestGrants(t, s, append(grants, "p, basic:viewer, local/test, admin:security_reports, read"))
	if _, err := d.discover(s, r, sub, json.RawMessage(`{"category":"security"}`)); err != unavailableTool {
		t.Fatal("expanded a running manifest", err)
	}
}

// Drive the production callback and AG-UI event stream through both model adapters.
// The operator Pi is optional; each backend talks only to the loopback fixture.
func TestAssistantReadDiscoveryWire(t *testing.T) {
	for _, backend := range []string{"embedded", "external_process"} {
		t.Run(backend, func(t *testing.T) {
			cli := os.Getenv("ROUTER_TEST_PI_CLI")
			if backend == "external_process" && cli == "" {
				t.Skip("set ROUTER_TEST_PI_CLI to an installed Pi CLI")
			}
			t.Setenv("DISCOVERY_FIXTURE_KEY", "fixture")
			round := 0
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				round++
				var req struct {
					Tools    []struct{ Function struct{ Name string } }
					Messages []struct {
						Role    string
						Content json.RawMessage
					}
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
					t.Error("invalid request")
					return
				}
				offered := map[string]bool{}
				for _, tool := range req.Tools {
					offered[tool.Function.Name] = true
				}
				if !offered[assistantDiscoverReads] || !offered[assistantCallRead] || offered["usageByCaller"] {
					t.Error("incorrect wire manifest")
				}
				last := string(req.Messages[len(req.Messages)-1].Content)
				name, arguments := assistantDiscoverReads, `{"category":"usage"}`
				switch round {
				case 1:
				case 2:
					if !strings.Contains(last, "usageByCaller") {
						t.Error("discovery result missing")
					}
					name, arguments = assistantCallRead, `{"operation":"usageByCaller","arguments":{"since":"24h"}}`
				case 3:
					if !strings.Contains(last, "read-run-tool-1") || !strings.Contains(last, "visible-writer") || strings.Contains(last, "foreign-writer") {
						t.Error("incorrect scope or missing chart reference")
					}
					name, arguments = "render_chart", `{"kind":"table","title":"Caller totals","x":"key","y":"requests","source_tool_call_id":"read-run-tool-1","columns":["key","requests"]}`
				case 4:
					if !strings.Contains(last, "Caller totals") {
						t.Error("missing rendered chart")
					}
				default:
					t.Error("unexpected model round")
					return
				}
				delta := map[string]any{"role": "assistant", "content": "Done."}
				finish := "stop"
				if round < 4 {
					delta = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"index": 0, "type": "function", "id": fmt.Sprintf("call%d", round), "function": map[string]any{"name": name, "arguments": arguments}}}}
					finish = "tool_calls"
				}
				chunk, _ := json.Marshal(map[string]any{"id": "fixture", "model": "fixture", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}, "usage": map[string]int{"prompt_tokens": 9, "completion_tokens": 1, "total_tokens": 10}})
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
			}))
			defer upstream.Close()
			s := newAdminReportPaginationTestService(t, true)
			defer s.Close()
			setSandboxTestGrants(t, s, []string{"p, basic:reader, local/test, admin:assistant, use", "p, basic:reader, local/test, admin:reports, read"})
			for _, row := range []struct{ id, env string }{{"visible-writer", "test"}, {"foreign-writer", "prod"}} {
				emitUsageForTest(t, s, logRecord{TS: time.Now().UTC().Format(time.RFC3339), RequestID: row.id, CallerID: row.id, CallerProject: "local", CallerEnvironment: row.env, Status: 200})
			}
			cfg := AssistantConfig{Enabled: true, Provider: "openrouter", Model: "fixture", API: "openai-completions", APIKeyEnv: "DISCOVERY_FIXTURE_KEY", BaseURL: upstream.URL + "/v1"}
			if backend == "external_process" {
				dir := t.TempDir()
				node, err := exec.LookPath("node")
				if err != nil {
					t.Fatal(err)
				}
				exe := filepath.Join(dir, "pi")
				t.Setenv("TEST_NODE", node)
				t.Setenv("TEST_CLI", cli)
				if err := os.WriteFile(exe, []byte("#!/bin/sh\nexec \"$TEST_NODE\" \"$TEST_CLI\" \"$@\"\n"), 0700); err != nil {
					t.Fatal(err)
				}
				provider := map[string]any{"baseUrl": upstream.URL + "/v1", "api": cfg.API, "apiKey": "$DISCOVERY_FIXTURE_KEY", "models": []any{map[string]any{"id": "fixture", "contextWindow": 32768, "maxTokens": 2048, "input": []string{"text"}}}}
				b, _ := json.Marshal(map[string]any{"providers": map[string]any{"operator": provider}})
				if err := os.WriteFile(filepath.Join(dir, "models.json"), b, 0600); err != nil {
					t.Fatal(err)
				}
				cfg.Provider = "operator"
				cfg.BaseURL = ""
				cfg.APIKeyEnv = ""
				cfg.Backend = AssistantBackendConfig{Mode: backend, ExternalProcess: &AssistantExternalProcessConfig{Executable: exe, AgentDir: dir, PassEnv: []string{"TEST_NODE", "TEST_CLI", "DISCOVERY_FIXTURE_KEY"}}}
			}
			cfg.defaults()
			req := httptest.NewRequest("POST", "/assistant", strings.NewReader(`{"threadId":"read-thread","runId":"read-run","messages":[{"role":"user","content":"Show usage by caller as a table."}]}`))
			out := httptest.NewRecorder()
			s.serveAssistantRun(out, req, adminAuthSubject{subject: "basic:reader", domain: "local/test", source: "basic"}, cfg)
			trace := out.Body.String()
			for _, want := range []string{`"toolCallName":"usageByCaller"`, `"delta":"{\"since\":\"24h\"}"`, `"name":"usageByCaller"`, `"name":"render_chart"`, `"type":"RUN_FINISHED"`} {
				if !strings.Contains(trace, want) {
					t.Errorf("missing %s (round %d): %s", want, round, trace)
					break
				}
			}
			if strings.Contains(trace, "foreign-writer") || strings.Contains(trace, `"toolCallName":"call_read"`) || round != 4 {
				t.Fatal("invalid canonical trace or model round count", round)
			}
		})
	}
}

func TestAssistantReadManifestSize(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		return strings.Replace(cfg, "    path_prefix: /admin", "    path_prefix: /admin\n    security: {enabled: true}", 1)
	})
	setSandboxTestGrants(t, s, []string{"p, basic:admin, *, *, .*", "p, basic:viewer, search/dev, admin:assistant, use", "p, basic:viewer, search/dev, admin:reports, read"})
	for _, role := range []struct{ name, domain string }{{"admin", "*"}, {"viewer", "search/dev"}} {
		r := httptest.NewRequest("POST", "/admin/api/assistant/run", nil)
		r.SetBasicAuth(role.name, "fixture")
		sub := adminAuthSubject{subject: "basic:" + role.name, domain: role.domain, source: "basic"}
		tools, available, _ := s.assistantReadCatalog(r, sub)
		old := append([]map[string]any(nil), tools...)
		for i, tool := range old {
			if tool["function"].(map[string]any)["name"] == "generateSandboxedUi" {
				old[i] = assistantVisualDefinition(s.assistantLayoutSources(r, sub, available)...)
			}
		}
		packed, _ := compactAssistantReads(tools, available)
		rawOld, _ := json.Marshal(old)
		rawLayout, _ := json.Marshal(tools)
		rawNew, _ := json.Marshal(packed)
		t.Logf("%s: old %d definitions / %d bytes; shorter layout only %d bytes; compact %d definitions / %d bytes", role.name, len(old), len(rawOld), len(rawLayout), len(packed), len(rawNew))
		if len(rawNew) >= len(rawLayout) || len(rawLayout) >= len(rawOld) || len(packed) >= len(old) {
			t.Fatal("no schema reduction", role.name)
		}
	}
}
