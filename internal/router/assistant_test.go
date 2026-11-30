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
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssistantConsoleTurn(t *testing.T) {
	const password = "preview-test-password"
	t.Setenv("ASSISTANT_TEST_HASH", mustBcryptHash(t, password))
	t.Setenv("ASSISTANT_TEST_MODEL_KEY", "test-fixture")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Model    string
			Tools    []json.RawMessage
			Messages []struct {
				Role    string
				Content string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "gpt-6-luna" {
			t.Error("invalid model request")
			w.WriteHeader(400)
			return
		}
		turn := map[string]any{"role": "assistant", "content": "Hello."}
		if len(req.Messages) == 2 {
			if len(req.Tools) != 4 {
				t.Error("missing read discovery")
			}
			turn = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "call-1", "type": "function", "function": map[string]string{"name": "requestedModels", "arguments": "{}"}}}}
		} else if len(req.Messages) != 4 || len(req.Tools) != 1 || req.Messages[3].Role != "tool" || !strings.Contains(req.Messages[3].Content, "visible-model") || strings.Contains(req.Messages[3].Content, "private-model") {
			t.Error("incorrect scoped follow-up")
		}

		if len(req.Messages) == 4 {
			var result struct {
				ID string `json:"toolCallId"`
			}
			if json.Unmarshal([]byte(req.Messages[3].Content), &result) != nil || result.ID == "" {
				t.Error("missing scoped source ref")
			}
			args, _ := json.Marshal(map[string]string{"source_tool_call_id": result.ID, "kind": "bar", "title": "Requests", "x": "key", "y": "requests"})
			turn = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "chart", "type": "function", "function": map[string]string{"name": "render_chart", "arguments": string(args)}}}}
		}
		writeJSON(w, 200, map[string]any{"choices": []any{map[string]any{"message": turn}}, "usage": map[string]int{"completion_tokens": 5, "total_tokens": 50}})
	}))
	defer provider.Close()
	dir := t.TempDir()
	cfg := testConfig(t, provider.URL, "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, PathPrefix: "/admin/reports/ops", DefaultSince: "24h", MaxRange: "31d", MaxRows: 100, Assistant: AssistantConfig{Enabled: true, BaseURL: provider.URL, APIKeyEnv: "ASSISTANT_TEST_MODEL_KEY", RequestsPerMinute: 1}}
	cfg.Server.AdminReports.Assistant.defaults()
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, TrustedProxyCIDRs: []string{"127.0.0.1/32"}}
	for _, user := range []string{"admin", "viewer", "peer"} {
		cfg.Server.AdminAuth.Basic.Users = append(cfg.Server.AdminAuth.Basic.Users, AdminBasicAuthUser{Username: user, Subject: "basic:" + user, Domain: "local/test", PasswordHashEnv: "ASSISTANT_TEST_HASH"})
	}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:admin, local/test, admin:assistant, use", "p, basic:peer, local/test, admin:assistant, use", "p, basic:admin, local/test, admin:reports, read", "p, basic:viewer, local/test, admin:reports, read", "p, basic:chatonly, local/test, admin:assistant, use"}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	for _, entry := range []struct{ model, env string }{{"visible-model", "test"}, {"private-model", "other"}} {
		if err := svc.usage.db.Create(recordFromRow(usageRow{TS: time.Now().UTC(), RequestID: entry.model, CallerProject: "local", CallerEnvironment: entry.env, RequestedModel: entry.model, ResolvedGroup: "group", InputTokens: 10, OutputTokens: 4, TotalTokens: 14})).Error; err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest("POST", "/console", nil)
	reader := assistantReportReader{svc, req, adminAuthSubject{source: "basic", subject: "basic:admin", domain: "local/test"}}
	raw, err := reader.read("requestedModels", "{}")
	if err != nil {
		t.Fatal(err)
	}
	var projected struct {
		Scope      map[string]string
		Period     adminReportPeriod
		Pagination struct {
			HasMore *bool `json:"has_more"`
		}
		Rows []assistantAggregateRow
	}
	if json.Unmarshal([]byte(raw), &projected) != nil || projected.Scope["kind"] != "domain" || projected.Scope["project"] != "local" || projected.Scope["environment"] != "test" || projected.Period.From == "" || projected.Period.To == "" || projected.Pagination.HasMore == nil || *projected.Pagination.HasMore || len(projected.Rows) != 1 || projected.Rows[0].OutputTokens == nil || *projected.Rows[0].OutputTokens != 4 {
		t.Fatalf("unexpected scoped report: %s", raw)
	}
	for _, tc := range []struct{ name, args string }{{"requestedModels", `{"project":"other"}`}, {"deleteProject", "{}"}, {"getCallerQuota", "{}"}} {
		if _, err := reader.read(tc.name, tc.args); err == nil {
			t.Fatal("accepted unintended operation or scope")
		}
	}
	for _, subject := range []adminAuthSubject{{source: "basic", subject: "basic:chatonly", domain: "local/test"}, {source: "basic", subject: "basic:viewer", domain: "local/test"}, {source: "basic", subject: "basic:admin", domain: "local/other"}, {source: "machine", subject: "basic:admin", domain: "local/test"}} {
		reader.subject = subject
		if len(reader.definitions()) != 0 {
			t.Fatal("unauthorized discovery")
		}
		if _, err := reader.read("requestedModels", "{}"); err == nil {
			t.Fatal("unauthorized direct read")
		}
	}
	server := httptest.NewServer(svc.Handler())
	defer server.Close()
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	call := func(user, method, path, csrf string, want int) string {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+path, strings.NewReader(`{"threadId":"thread","runId":"run","messages":[{"role":"user","content":"Hello"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		req.Header.Set("Origin", server.URL)
		req.Header.Set("X-Forwarded-Proto", "https")
		req.Header.Set("X-CSRF-Token", csrf)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != want {
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
		return string(body)
	}
	const root = "/admin/reports/ops"
	const api = root + "/api/assistant/"
	call("", "GET", api+"info", "", 401)
	call("viewer", "GET", api+"info", "", 403)
	call("admin", "GET", api+"info", "", 200)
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
	stream := call("admin", "POST", api+"agent/default/run", csrf.Token, 200)
	for _, marker := range []string{"RUN_STARTED", "TEXT_MESSAGE_CONTENT", "render_chart", "visible-model", "Chart prepared.", "RUN_FINISHED"} {
		if !strings.Contains(stream, marker) {
			t.Fatalf("missing %s in %s", marker, stream)
		}
	}
	call("admin", "POST", api+"run", csrf.Token, 429)
	reader.subject = adminAuthSubject{source: "basic", subject: "basic:admin", domain: "local/test"}
	// A full response page must distinguish a complete census from top-N.
	for i := 0; i < 25; i++ {
		model := fmt.Sprintf("page-%02d", i)
		err := svc.usage.db.Create(recordFromRow(usageRow{TS: time.Now().UTC(), RequestID: model, CallerProject: "local", CallerEnvironment: "test", RequestedModel: model, ResolvedGroup: "group"})).Error
		if err != nil {
			t.Fatal(err)
		}
	}
	page, err := reader.read("requestedModels", "{}")
	if err != nil || json.Unmarshal([]byte(page), &projected) != nil || projected.Pagination.HasMore == nil || !*projected.Pagination.HasMore || len(projected.Rows) != 25 {
		t.Fatalf("top-N coverage %v", err)
	}
	// The assistant has its own grant and must fail closed without policy enforcement.
	svc.cfg.Server.AdminAuth.Authorization.Enabled = false
	call("admin", "GET", api+"info", "", 403)
	svc.cfg.Server.AdminAuth.Authorization.Enabled = true
	t.Setenv("ASSISTANT_TEST_MODEL_KEY", "")
	call("admin", "GET", api+"info", "", 404)
}

func TestAssistantProviderBoundary(t *testing.T) {
	dest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed provider redirect") }))
	defer dest.Close()
	upstream := httptest.NewServer(http.RedirectHandler(dest.URL, http.StatusTemporaryRedirect))
	defer upstream.Close()
	cfg := AssistantConfig{Enabled: true, BaseURL: upstream.URL, APIKeyEnv: "ASSISTANT_BOUNDARY_KEY"}
	cfg.defaults()
	t.Setenv(cfg.APIKeyEnv, "local-test")
	s := Service{httpClient: upstream.Client()}
	if _, _, err := s.runAssistantModel(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "hello"}}); err == nil {
		t.Fatal("expected redirect rejection")
	}
	for _, endpoint := range []string{"http://provider.example/v1", "https://user@provider.example", "https://provider.example/?key=x"} {
		cfg.BaseURL = endpoint
		if err := cfg.validate(); err == nil {
			t.Errorf("accepted invalid endpoint %q", endpoint)
		}
	}
}
