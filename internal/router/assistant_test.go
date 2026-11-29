// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssistantConsoleTurn(t *testing.T)        { testAssistantConsoleTurn(t, false) }
func TestAssistantReconnectDuringRun(t *testing.T) { testAssistantConsoleTurn(t, true) }

func testAssistantConsoleTurn(t *testing.T, disconnect bool) {
	finishAnswer := make(chan struct{})
	t.Setenv("PATH", t.TempDir())
	const password = "preview-test-password"
	t.Setenv("ASSISTANT_TEST_HASH", mustBcryptHash(t, password))
	t.Setenv("ASSISTANT_TEST_MODEL_KEY", "test-fixture")
	// Captured from OpenAI Chat with the live model. The tool-call ID is anonymized.
	recorded, err := os.ReadFile("testdata/assistant/openai-chart-tool.json")
	if err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Reasoning struct{ Effort string }
			Model     string
			Tools     []struct{ Function struct{ Name string } }
			Messages  []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "gpt-6-luna" {
			t.Error("invalid model request")
			w.WriteHeader(400)
			return
		}
		names := make(map[string]bool, len(req.Tools))
		for _, tool := range req.Tools {
			name := tool.Function.Name
			if name == "" || names[name] || assistantKeyOperation(name) {
				t.Errorf("unexpected or duplicate tool %q for reports-only subject", name)
			}
			names[name] = true
		}
		for _, name := range []string{"chart_metrics", "getAdminReportSummary", "getUsageBreakdown", "render_chart"} {
			if !names[name] {
				t.Errorf("missing authorized tool %s", name)
			}
		}
		if req.Reasoning.Effort != "medium" {
			writeJSON(w, 400, map[string]any{"error": map[string]any{"type": "invalid_request_error", "param": "reasoning_effort", "code": nil}})
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		delta := map[string]any{"role": "assistant", "content": "Chart ready."}
		finish := "stop"
		if req.Messages[len(req.Messages)-1].Role != "tool" {
			var fixture struct {
				Choices []struct {
					Message struct {
						ToolCalls []map[string]any `json:"tool_calls"`
					}
				}
			}
			if json.Unmarshal(recorded, &fixture) != nil {
				t.Error("invalid chart fixture")
				return
			}
			calls := fixture.Choices[0].Message.ToolCalls
			calls[0]["index"] = 0
			delta = map[string]any{"role": "assistant", "tool_calls": calls}
			finish = "tool_calls"
		}
		if disconnect && finish == "stop" {
			select {
			case <-finishAnswer:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				t.Error("reconnect timed out")
				return
			}
		}
		chunk := map[string]any{"id": "fixture", "model": req.Model, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}, "usage": map[string]int{"completion_tokens": 5, "total_tokens": 50, "prompt_tokens": 45}}
		body, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", body)
	}))
	defer provider.Close()
	dir := t.TempDir()
	cfg := testConfig(t, provider.URL, "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, PathPrefix: "/admin/reports/ops", DefaultSince: "24h", MaxRange: "31d", MaxRows: 100, Assistant: AssistantConfig{Provider: "openrouter", API: "openai-completions", Enabled: true, BaseURL: provider.URL, APIKeyEnv: "ASSISTANT_TEST_MODEL_KEY", RequestsPerMinute: 1}}
	cfg.Server.AdminReports.Assistant.defaults()
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, TrustedProxyCIDRs: []string{"127.0.0.1/32"}}
	for _, user := range []string{"admin", "viewer", "peer"} {
		cfg.Server.AdminAuth.Basic.Users = append(cfg.Server.AdminAuth.Basic.Users, AdminBasicAuthUser{Username: user, Subject: "basic:" + user, Domain: "local/test", PasswordHashEnv: "ASSISTANT_TEST_HASH"})
	}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:admin, local/test, admin:assistant, use", "p, basic:peer, local/test, admin:assistant, use", "p, basic:admin, local/test, admin:reports, read", "p, basic:viewer, local/test, admin:reports, read"}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	server := httptest.NewServer(svc.Handler())
	defer server.Close()
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	threadID := "thread"
	request := func(user, method, path, csrf string) *http.Response {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(`{"threadId":"`+threadID+`","runId":"run","messages":[{"role":"user","content":"You show me chart of last 24 hr"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		req.Header.Set("Origin", strings.Replace(server.URL, "http://", "https://", 1))
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-CSRF-Token", csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	call := func(user, method, path, csrf string, want int) string {
		t.Helper()
		resp := request(user, method, path, csrf)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
		return string(body)
	}
	const root = "/admin/reports/ops"
	const api = root + "/api/assistant/"
	call("", "GET", root+"/", "", 401)
	call("viewer", "GET", root+"/", "", 200)
	if html := call("admin", "GET", root+"/", "", 200); !strings.Contains(html, "id=\"root\"") {
		t.Fatal("bookmark did not return console")
	}
	call("admin", "GET", "/admin/assistant", "", 404)
	call("", "GET", api+"info", "", 401)
	call("viewer", "GET", api+"info", "", 403)
	// Discovery returns 202 until the capability probe completes. Exercise
	// the ready contract before sending the first turn to the local provider.
	health, err := svc.assistantRPCHealth.wait(t.Context())
	if err != nil || !health.Ready {
		t.Fatalf("assistant readiness: %+v, %v", health, err)
	}
	if info := call("admin", "GET", api+"info", "", 200); !strings.Contains(info, `"state":"ready"`) {
		t.Fatal("ready discovery response missing state")
	}
	call("admin", "POST", api+"run", "", 403)
	var csrf struct {
		Token string `json:"csrf_token"`
	}
	if err := json.Unmarshal([]byte(call("admin", "GET", api+"csrf", "", 200)), &csrf); err != nil {
		t.Fatal(err)
	}
	currentThread := func() string {
		t.Helper()
		var thread struct {
			ID string `json:"threadId"`
		}
		if err := json.Unmarshal([]byte(call("admin", "GET", api+"thread", "", 200)), &thread); err != nil || thread.ID == "" {
			t.Fatal("missing current thread", err)
		}
		return thread.ID
	}
	first := currentThread()
	browser := client.Jar
	client.Jar, err = cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if currentThread() != first {
		t.Fatal("second device received a different thread")
	}
	client.Jar = browser
	var peer struct {
		ID string `json:"threadId"`
	}
	if err := json.Unmarshal([]byte(call("peer", "GET", api+"thread", "", 200)), &peer); err != nil || peer.ID == "" || peer.ID == first {
		t.Fatalf("distinct subject thread isolation failed: %v", err)
	}
	call("viewer", "GET", api+"thread", "", 403)
	call("admin", "DELETE", api+"thread", "", 403)
	if currentThread() != first {
		t.Fatal("current thread changed across requests")
	}
	for _, row := range []any{
		&assistantTranscript{ThreadID: first, Sequence: 1, Event: []byte("fixture")},
		&assistantAgentState{ThreadID: first, Backend: "embedded", Checkpoint: []byte("fixture")},
	} {
		if err := svc.usage.db.Create(row).Error; err != nil {
			t.Fatal(err)
		}
	}
	call("admin", "DELETE", api+"thread", csrf.Token, 204)
	for _, row := range []any{&assistantTranscript{}, &assistantAgentState{}} {
		var count int64
		if err := svc.usage.db.Model(row).Where("thread_id = ?", first).Count(&count).Error; err != nil || count != 0 {
			t.Fatalf("conversation data after delete: %d, %v", count, err)
		}
	}
	second := currentThread()
	if second == first {
		t.Fatal("deleted conversation reused")
	}
	future := time.Now().UTC().Add(8 * 24 * time.Hour)
	_, err = svc.usage.runRetentionJob(RetentionStatusOptions{Config: RetentionConfig{DryRun: boolPtr(false), Classes: []RetentionClassConfig{{DataClass: retentionDataClassContentCapture, Enabled: boolPtr(true), RetentionDays: 7, BatchSize: 1}}}, Now: future, RequestedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	var remaining int64
	if err := svc.usage.db.Model(&assistantConversation{}).Where("id = ?", second).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatalf("idle conversation after sweep: %d, %v", remaining, err)
	}
	threadID = first
	call("admin", "POST", api+"agent/default/connect", csrf.Token, 404)
	threadID = peer.ID
	call("admin", "POST", api+"agent/default/connect", csrf.Token, 404)
	threadID = currentThread()
	if disconnect {
		active := request("admin", "POST", api+"agent/default/run", csrf.Token)
		if active.StatusCode != 200 {
			t.Fatalf("run status %d", active.StatusCode)
		}
		active.Body.Close()
		joined := request("admin", "POST", api+"agent/default/connect", csrf.Token)
		if joined.StatusCode != 200 {
			t.Fatalf("rejoin status %d", joined.StatusCode)
		}
		close(finishAnswer)
		body, err := io.ReadAll(joined.Body)
		joined.Body.Close()
		if err != nil || !strings.Contains(string(body), "Chart ready.") {
			t.Fatal("rejoin missed answer", err)
		}
	} else {
		stream := call("admin", "POST", api+"agent/default/run", csrf.Token, 200)
		for _, marker := range []string{"RUN_STARTED", "TOOL_CALL_START", "TOOL_CALL_ARGS", "TOOL_CALL_END", "TOOL_CALL_RESULT", "chart_metrics", "TEXT_MESSAGE_CONTENT", "Chart ready.", "RUN_FINISHED"} {
			if !strings.Contains(stream, marker) {
				t.Fatalf("missing %s in %s", marker, stream)
			}
		}
	}
	restored := call("admin", "POST", api+"agent/default/connect", csrf.Token, 200)
	if !strings.Contains(restored, "Chart ready.") || !strings.Contains(restored, "You show me chart") {
		t.Fatal("missing restored messages", restored)
	}
	call("admin", "POST", api+"run", csrf.Token, 429)
	auth := svc.authorizer
	if removed, err := auth.enforcer.RemovePolicy("basic:admin", "local/test", "admin:assistant", "use"); err != nil || !removed {
		t.Fatalf("revoke assistant grant: %v", err)
	}
	call("admin", "POST", api+"agent/default/connect", csrf.Token, 403)
	call("admin", "GET", api+"thread", "", 403)
	if _, err := auth.enforcer.AddPolicy("basic:admin", "local/test", "admin:assistant", "use"); err != nil {
		t.Fatal(err)
	}
	svc.cfg.Server.AdminReports.Assistant.Enabled = false
	call("admin", "GET", api+"thread", "", 404)
	call("admin", "DELETE", api+"thread", csrf.Token, 404)
	call("admin", "POST", api+"agent/default/connect", csrf.Token, 404)
	call("admin", "POST", api+"agent/default/stop/"+threadID, csrf.Token, 404)
	svc.cfg.Server.AdminReports.Assistant.Enabled = true
	t.Setenv("ASSISTANT_TEST_MODEL_KEY", "")
	call("admin", "GET", api+"info", "", 404)
}
