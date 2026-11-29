// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func consoleURLTestService(t *testing.T, enabled bool, root string) *Service {
	t.Helper()
	dir := t.TempDir()
	cfg := testConfig(t, "http://127.0.0.1:1", "provider-key", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: enabled, PathPrefix: root, ExportMarkdown: true, Security: AdminSecurityReportsConfig{Enabled: enabled}}
	const env = "ROUTER_CONSOLE_URL_TEST_HASH"
	t.Setenv(env, mustBcryptHash(t, "test-password"))
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true}
	for _, user := range []string{"operator", "reader", "assistant-only", "unprivileged"} {
		cfg.Server.AdminAuth.Basic.Users = append(cfg.Server.AdminAuth.Basic.Users, AdminBasicAuthUser{Username: user, Subject: "basic:" + user, Domain: "local/test", PasswordHashEnv: env})
	}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, basic:operator, local/test, admin:reports, read|export|drilldown",
		"p, basic:operator, local/test, admin:security_reports, read|export",
		"p, basic:reader, local/test, admin:reports, read",
		"p, basic:assistant-only, local/test, admin:assistant, use",
	}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	return svc
}

func consoleURLRequest(t *testing.T, svc *Service, method, path, user string, status int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if user != "" {
		req.SetBasicAuth(user, "test-password")
	}
	w := httptest.NewRecorder()
	svc.Handler().ServeHTTP(w, req)
	if w.Code != status {
		t.Errorf("%s %s as %q = %d, want %d", method, path, user, w.Code, status)
	}
	return w
}

func TestConsoleURLDefaultRoot(t *testing.T) {
	svc := consoleURLTestService(t, true, "")
	for _, path := range []string{"/admin/", "/admin/reports", "/admin/reports/usage?since=24h", "/admin/reports/cfo", "/admin/security", "/admin/requests/req-123"} {
		w := consoleURLRequest(t, svc, "GET", path, "operator", 200)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || !strings.Contains(w.Body.String(), `id="root"`) {
			t.Errorf("%s did not return the app shell", path)
		}
	}
	for _, tc := range []struct{ path, media string }{
		{"/admin/api/reports/summary", "application/json"}, {"/admin/api/security/events", "application/json"},
		{"/admin/api/reports/export.md?mode=summary", "text/markdown"}, {"/admin/api/security/export.csv", "text/csv"},
	} {
		w := consoleURLRequest(t, svc, "GET", tc.path, "operator", 200)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), tc.media) {
			t.Errorf("%s Content-Type = %q", tc.path, w.Header().Get("Content-Type"))
		}
		if tc.media == "application/json" && !json.Valid(w.Body.Bytes()) {
			t.Errorf("%s returned invalid JSON", tc.path)
		}
	}
	assets, err := fs.Glob(embeddedAdminReports, "admindist/static/assets/*.js")
	if err != nil || len(assets) == 0 {
		t.Fatalf("embedded JS assets = %v, err = %v", assets, err)
	}
	w := consoleURLRequest(t, svc, "GET", "/admin/"+strings.TrimPrefix(assets[0], "admindist/"), "operator", 200)
	if !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Errorf("hashed asset Cache-Control = %q", w.Header().Get("Cache-Control"))
	}
}

func TestConsoleURLAccess(t *testing.T) {
	svc := consoleURLTestService(t, true, "")
	for _, path := range []string{"/admin/reports/usage", "/admin/api/reports/summary", "/admin/reports/api/summary"} {
		consoleURLRequest(t, svc, "GET", path, "", 401)
		consoleURLRequest(t, svc, "GET", path, "unprivileged", 403)
	}
	for _, path := range []string{"/admin/security", "/admin/requests/req-123", "/admin/api/security/events", "/admin/api/reports/export.md", "/admin/api/security/export.csv"} {
		consoleURLRequest(t, svc, "GET", path, "reader", 403)
	}
	consoleURLRequest(t, svc, "GET", "/admin/reports/usage", "reader", 200)
	flushUsageForTest(t, svc)
	var denied int64
	if err := svc.usage.db.Model(&securityAccessEventRecord{}).Where("event_type = ? AND admin_subject = ?", "admin_authz_failed", "basic:unprivileged").Count(&denied).Error; err != nil {
		t.Fatal(err)
	}
	if denied != 3 {
		t.Errorf("audited page, API and alias denials = %d, want 3", denied)
	}
}

func TestConsoleURLAllowList(t *testing.T) {
	svc := consoleURLTestService(t, true, "")
	for _, path := range []string{"/admin/assistant", "/admin/api/assistant/info", "/admin/unknown", "/admin/reports/typo", "/admin/requests/id/extra", "/admin/requests/id%2Fextra", "/admin/api/typo", "/admin/api/reports/typo", "/admin/static/typo", "/admin/auth/typo", "/admin/v1/reports/summary"} {
		consoleURLRequest(t, svc, "GET", path, "operator", 404)
	}
	// Removed machine routes must win even before console authentication.
	for _, path := range []string{"/admin/config/status", "/admin/config/groups", "/admin/callers", "/admin/training/export", "/admin/v1/callers"} {
		for _, method := range []string{"GET", "POST", "DELETE"} {
			consoleURLRequest(t, svc, method, path, "", 404)
			consoleURLRequest(t, svc, method, path, "operator", 404)
		}
	}
	// OIDC login retains its own disabled-handler response in this Basic-only fixture.
	consoleURLRequest(t, svc, http.MethodGet, "/admin/auth/login", "", 404)
}

func TestConsoleURLCompatibility(t *testing.T) {
	svc := consoleURLTestService(t, true, "")
	const query = "?since=24h&model_group=a%2Fb&model_group=c"
	for bookmark, target := range map[string]string{"/admin/reports/": "/admin/reports", "/admin/reports/assistant": "/admin/"} {
		consoleURLRequest(t, svc, "GET", bookmark+query, "", 401)
		consoleURLRequest(t, svc, "GET", bookmark+query, "unprivileged", 403)
		w := consoleURLRequest(t, svc, "GET", bookmark+query, "reader", 308)
		if got := w.Header().Get("Location"); got != target+query {
			t.Errorf("%s Location = %q, want %q", bookmark, got, target+query)
		}
	}
	consoleURLRequest(t, svc, "GET", "/admin/"+query, "reader", 200)
	for _, path := range []string{"/admin/api/reports/summary", "/admin/reports/api/summary"} {
		w := consoleURLRequest(t, svc, "GET", path+"?since=1h", "operator", 200)
		var report map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || report["summary"] == nil {
			t.Errorf("%s did not return a report summary", path)
		}
		if got := w.Header().Get("Deprecation") != ""; got != strings.HasPrefix(path, "/admin/reports/api/") {
			t.Errorf("%s Deprecation = %q", path, w.Header().Get("Deprecation"))
		}
		consoleURLRequest(t, svc, "GET", path+"?since=bogus", "operator", 400)
	}
}

func TestConsoleURLAssistantHome(t *testing.T) {
	svc := consoleURLTestService(t, true, "")
	t.Setenv("ROUTER_TEST_HOME_MODEL_KEY", "fixture")
	svc.cfg.Server.AdminReports.Assistant = AssistantConfig{Enabled: true, APIKeyEnv: "ROUTER_TEST_HOME_MODEL_KEY"}
	consoleURLRequest(t, svc, "GET", "/admin/reports/assistant", "assistant-only", 308)
	consoleURLRequest(t, svc, "GET", "/admin/", "assistant-only", 200)
	consoleURLRequest(t, svc, "GET", "/admin/assistant", "assistant-only", 404)
	consoleURLRequest(t, svc, "GET", "/admin/api/reports/overview", "assistant-only", 403)
	assets, err := fs.Glob(embeddedAdminReports, "admindist/static/assets/*.js")
	if err != nil || len(assets) == 0 {
		t.Fatal("missing embedded assets")
	}
	consoleURLRequest(t, svc, "GET", "/admin/"+strings.TrimPrefix(assets[0], "admindist/"), "assistant-only", 200)
}

func TestConsoleURLExplicitRoot(t *testing.T) {
	for _, root := range []string{"/admin/reports", "/admin/reports/team"} {
		t.Run(root, func(t *testing.T) {
			svc := consoleURLTestService(t, true, root)
			for _, suffix := range []string{"/", "/reports/usage", "/api/reports/summary"} {
				consoleURLRequest(t, svc, "GET", root+suffix, "operator", 200)
			}
			for _, path := range []string{"/admin/", "/admin/api/reports/summary"} {
				consoleURLRequest(t, svc, "GET", path, "operator", 404)
			}
		})
	}
}

func TestConsoleURLReportsDisabled(t *testing.T) {
	svc := consoleURLTestService(t, false, "")
	for _, path := range []string{"/admin/", "/admin/assistant", "/admin/api/assistant/info", "/admin/api/reports/summary", "/admin/reports/api/summary", "/admin/reports/assistant", "/admin/api/security/export.csv", "/admin/static/admin.js", "/admin/config/status", "/admin/v1/callers"} {
		for _, user := range []string{"", "operator"} {
			consoleURLRequest(t, svc, "GET", path, user, 404)
		}
	}
}
