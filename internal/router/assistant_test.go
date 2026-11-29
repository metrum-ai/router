// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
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
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "gpt-6-luna" || len(req.Tools) != 0 {
			t.Error("invalid model request")
			w.WriteHeader(400)
			return
		}
		turn := map[string]string{"role": "assistant", "content": "Hello."}
		writeJSON(w, 200, map[string]any{"choices": []any{map[string]any{"message": turn}}, "usage": map[string]int{"completion_tokens": 5, "total_tokens": 50}})
	}))
	defer provider.Close()
	dir := t.TempDir()
	cfg := testConfig(t, provider.URL, "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, PathPrefix: "/admin/reports/ops", DefaultSince: "24h", MaxRange: "31d", MaxRows: 100, Assistant: AssistantConfig{Enabled: true, BaseURL: provider.URL, APIKeyEnv: "ASSISTANT_TEST_MODEL_KEY", RequestsPerMinute: 1}}
	cfg.Server.AdminReports.Assistant.defaults()
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, TrustedProxyCIDRs: []string{"127.0.0.1/32"}}
	for _, user := range []string{"admin", "viewer"} {
		cfg.Server.AdminAuth.Basic.Users = append(cfg.Server.AdminAuth.Basic.Users, AdminBasicAuthUser{Username: user, Subject: "basic:" + user, Domain: "local/test", PasswordHashEnv: "ASSISTANT_TEST_HASH"})
	}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:admin, local/test, admin:assistant, use", "p, basic:admin, local/test, admin:reports, read", "p, basic:viewer, local/test, admin:reports, read"}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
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
	stream := call("admin", "POST", api+"agent/default/run", csrf.Token, 200)
	for _, marker := range []string{"RUN_STARTED", "TEXT_MESSAGE_CONTENT", "Hello.", "RUN_FINISHED"} {
		if !strings.Contains(stream, marker) {
			t.Fatalf("missing %s in %s", marker, stream)
		}
	}
	call("admin", "POST", api+"run", csrf.Token, 429)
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
