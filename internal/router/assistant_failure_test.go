// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssistantProviderFailureAllowlist(t *testing.T) {
	for _, tc := range []struct {
		status                         int
		body, class, code, kind, param string
	}{
		{400, `{"error":{"code":null,"type":"invalid_request_error","param":"reasoning_effort","message":"private details"}}`, "provider-rejected", "", "invalid_request_error", "reasoning_effort"},
		{400, `{"error":{"code":"private details","type":"arbitrary","param":"messages[0].private"}}`, "provider-rejected", "", "", ""},
		{400, `{"error":{"code":"context_length_exceeded"}}`, "provider-context-limit", "context_length_exceeded", "", ""},
		{404, `{"error":{"code":"model_not_found"}}`, "provider-model", "model_not_found", "", ""},
		{403, "private details", "provider-auth", "", "", ""},
		{429, `{"error":{"code":429}}`, "provider-rate-limit", "", "", ""},
		{504, "private details", "provider-timeout", "", "", ""},
		{502, strings.Repeat("x", 17000), "provider-unavailable", "", "", ""},
	} {
		f := assistantProviderFailure(&http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))})
		if f.status != tc.status || f.class != tc.class || f.providerCode != tc.code || f.providerType != tc.kind || f.parameter != tc.param {
			t.Errorf("status %d: unexpected failure fields %+v", tc.status, f)
		}
	}
	for _, tc := range []struct {
		err   error
		class string
	}{{context.Canceled, "assistant-canceled"}, {context.DeadlineExceeded, "assistant-timeout"}, {errAssistantSize, "message-size"}, {errAssistantCall, "tool-call-invalid"}, {errAssistantTool, "tool-failed"}, {errors.New("private details"), "assistant-failed"}} {
		f := classifyAssistantFailure(tc.err)
		if f.class != tc.class || strings.Contains(f.reason, "private details") {
			t.Errorf("unexpected classification %+v", f)
		}
	}
}

func TestAssistantRunFailureEventAndLog(t *testing.T) {
	requireAssistantIntegration(t)
	t.Setenv("DATA_DIR", t.TempDir())
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error":{"message":"private-provider-body","type":"invalid_request_error","param":"reasoning_effort","code":null}}`)
	}))
	defer upstream.Close()
	s := newTestService(t, upstream.URL, "fixture")
	defer s.Close()
	a := AssistantConfig{Enabled: true, BaseURL: upstream.URL, APIKeyEnv: "ASSISTANT_FAILURE_TEST_KEY"}
	a.defaults()
	t.Setenv(a.APIKeyEnv, "private-provider-key")
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"threadId":"t","runId":"r","messages":[{"role":"user","content":"private-prompt"}]}`))
	w := httptest.NewRecorder()
	req.URL.Path = cleanAdminReportsPrefix(s.cfg.Server.AdminReports.PathPrefix) + "/api/assistant/run"
	s.observeAssistantRun(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.serveAssistantRun(w, r, adminAuthSubject{source: "basic"}, a)
	})).ServeHTTP(w, req)
	stream := w.Body.String()
	if strings.Count(stream, `"RUN_ERROR"`) != 1 || !strings.Contains(stream, `"code":"provider-rejected"`) || !strings.Contains(stream, `"message":"The model provider rejected the request."`) {
		t.Fatal("missing safe terminal error")
	}
	var entry struct {
		Msg, Class string
		Status     int    `json:"upstream_status"`
		Param      string `json:"provider_param"`
	}
	if strings.Count(logs.String(), "\n") != 1 || json.Unmarshal(logs.Bytes(), &entry) != nil || entry.Msg != "assistant_run_failed" || entry.Class != "provider-rejected" || entry.Status != 400 || entry.Param != "reasoning_effort" {
		t.Fatal("expected one structured, classified failure log")
	}
	for _, secret := range []string{"private-prompt", "private-provider-body", "private-provider-key"} {
		if strings.Contains(stream, secret) || strings.Contains(logs.String(), secret) {
			t.Fatal("diagnostics leaked private data")
		}
	}
}

func TestAssistantRejectedRunsLogAndAudit(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(t, "http://127.0.0.1:1", "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, Security: AdminSecurityReportsConfig{Enabled: true}, Assistant: AssistantConfig{Enabled: true, APIKeyEnv: "ASSISTANT_TEST_DIAG_KEY"}}
	t.Setenv("ASSISTANT_TEST_DIAG_KEY", "fixture")
	t.Setenv("ASSISTANT_TEST_DIAG_HASH", mustBcryptHash(t, "test-password"))
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true}
	for _, user := range []string{"operator", "reader"} {
		cfg.Server.AdminAuth.Basic.Users = append(cfg.Server.AdminAuth.Basic.Users, AdminBasicAuthUser{Username: user, Subject: "basic:" + user, Domain: "local/test", PasswordHashEnv: "ASSISTANT_TEST_DIAG_HASH"})
	}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:operator, local/test, admin:assistant, use", "p, basic:reader, local/test, admin:reports, read"}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	handler := svc.Handler()
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	defer slog.SetDefault(old)
	for _, tc := range []struct {
		method, path, user string
		status             int
		class              string
	}{
		{"GET", "info", "reader", 403, ""},
		{"POST", "run", "", 401, "login-required"},
		{"POST", "agent/default/run", "reader", 403, "permission-denied"},
		{"DELETE", "run", "operator", 405, "method-not-allowed"},
		{"POST", "run", "operator", 403, "csrf-invalid"},
		{"POST", "run", "operator", 404, "assistant-unavailable"},
	} {
		if tc.class == "assistant-unavailable" {
			t.Setenv("ASSISTANT_TEST_DIAG_KEY", "")
		}
		req := httptest.NewRequest(tc.method, "/admin/api/assistant/"+tc.path+"?secret=private-query", strings.NewReader("private-prompt"))
		if tc.user != "" {
			req.SetBasicAuth(tc.user, "test-password")
		}
		w := httptest.NewRecorder()
		logs.Reset()
		handler.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s: HTTP %d want %d", tc.class, w.Code, tc.status)
		}
		if tc.class == "" {
			if strings.Contains(logs.String(), "assistant_run_failed") {
				t.Error("discovery emitted run diagnostic")
			}
			continue
		}
		if strings.Count(logs.String(), "assistant_run_failed") != 1 || !strings.Contains(logs.String(), `"class":"`+tc.class+`"`) {
			t.Errorf("%s: missing unique diagnostic", tc.class)
		}
		flushUsageForTest(t, svc)
		var rows []securityAccessEventRecord
		if err := svc.usage.db.Where("reason_code = ?", tc.class).Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 || rows[0].StatusCode != tc.status {
			t.Errorf("%s: expected one classified audit row", tc.class)
		}
		audit, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"test-password", "private-prompt", "private-query"} {
			if strings.Contains(logs.String()+string(audit)+w.Body.String(), secret) {
				t.Fatal("private data in rejection diagnostics")
			}
		}
	}
}
