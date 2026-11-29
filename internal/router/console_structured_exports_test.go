// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/metrum-ai/router/internal/structuredfile"
)

func TestConsoleStructuredExportGrantsAndMachineMount(t *testing.T) {
	const password = "fixture-password"
	t.Setenv("EXPORT_TEST_HASH", mustBcryptHash(t, password))
	dir := t.TempDir()
	cfg := testConfig(t, "http://127.0.0.1", "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, PathPrefix: "/admin/reports/ops", DefaultSince: "24h", MaxRange: "31d", MaxRows: 100, ExportMarkdown: true}
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, TrustedProxyCIDRs: []string{"127.0.0.1/32"}}
	for _, u := range []string{"reader", "writer", "providers"} {
		cfg.Server.AdminAuth.Basic.Users = append(cfg.Server.AdminAuth.Basic.Users, AdminBasicAuthUser{Username: u, Subject: "basic:" + u, Domain: "local/test", PasswordHashEnv: "EXPORT_TEST_HASH"})
	}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, basic:reader, local/test, admin:reports, read", "p, basic:reader, local/test, admin:providers, read",
		"p, basic:writer, local/test, admin:reports, read", "p, basic:writer, local/test, admin:reports, export",
		"p, basic:providers, local/test, admin:reports, read", "p, basic:providers, *, admin:providers, read",
		"p, machine-reader, *, admin:reports, read",
		"p, machine-export, *, admin:reports, read", "p, machine-export, *, admin:reports, export",
	}}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, env := range []string{"test", "other"} {
		if err := s.usage.db.Create(recordFromRow(usageRow{TS: time.Now().UTC(), RequestID: env, CallerProject: "local", CallerEnvironment: env})).Error; err != nil {
			t.Fatal(err)
		}
	}
	console := s.Handler()
	machine := http.NewServeMux()
	if err := s.MountAdminV1(machine, &fakeAuthenticator{principal: Principal{Kind: "mtls", Subject: "machine-export", CredentialID: "fixture-machine"}}, s.Authorize); err != nil {
		t.Fatal(err)
	}
	request := func(h http.Handler, path, user, accept string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("GET", path, nil)
		req.RemoteAddr = "127.0.0.1:54091"
		req.Header.Set("Accept", accept)
		if h == machine && user != "" {
			req.Header.Set("X-Test-Principal", user)
		} else if user != "" {
			req.SetBasicAuth(user, password)
			req.Header.Set("X-Forwarded-Proto", "https")
		}
		out := httptest.NewRecorder()
		h.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %.300s", user, path, out.Code, want, out.Body.String())
		}
		if want != 200 && out.Header().Get("Content-Disposition") != "" {
			t.Fatal("denial returned attachment")
		}
		return out
	}
	const report = "/admin/reports/ops/api/reports/export.md"
	const provider = "/admin/reports/ops/api/files/export?kind=ProviderConfiguration"
	request(console, report, "reader", structuredExportMedia, 403)
	request(console, provider, "reader", "", 403)
	prov := request(console, provider, "providers", "", 200)
	if !strings.Contains(prov.Body.String(), `"kind":"ProviderConfiguration"`) || strings.Contains(prov.Body.String(), "api_key_env") {
		t.Fatal("unexpected provider projection")
	}
	checkReport := func(out *httptest.ResponseRecorder, want int) {
		t.Helper()
		var file struct {
			Kind    string
			Records []struct{ Body struct{ Requests int } }
		}
		if out.Header().Get("Content-Type") != structuredExportMedia || out.Header().Get("Cache-Control") != "no-store" || !strings.HasPrefix(out.Header().Get("Content-Disposition"), "attachment;") || json.Unmarshal(out.Body.Bytes(), &file) != nil || file.Kind != "ReportSummary" || len(file.Records) != 1 || file.Records[0].Body.Requests != want {
			t.Fatalf("wrong export or scope: %.400s", out.Body.String())
		}
	}
	checkReport(request(console, report, "writer", structuredExportMedia, 200), 1)
	request(machine, "/admin/v1/reports/export.md", "machine-reader", structuredExportMedia, 403)
	checkReport(request(machine, "/admin/v1/reports/export.md", "", structuredExportMedia, 200), 2)
	md := request(machine, "/admin/v1/reports/export.md?mode=summary", "", "text/markdown", 200)
	if !strings.HasPrefix(md.Header().Get("Content-Type"), "text/markdown") {
		t.Fatal("missing default markdown representation")
	}
	plain := request(console, "/admin/reports/ops/api/reports/summary", "reader", structuredExportMedia, 200)
	if plain.Header().Get("Content-Disposition") != "" || strings.Contains(plain.Body.String(), `"kind":"ReportSummary"`) {
		t.Fatal("summary read returned an export")
	}
}

func TestConsoleStructuredExportBound(t *testing.T) {
	out := httptest.NewRecorder()
	writeStructuredExport(out, "ReportSummary", func(w http.ResponseWriter) { _, _ = w.Write(bytes.Repeat([]byte("x"), structuredfile.MaxFileBytes+1)) })
	if out.Code != 413 || out.Header().Get("Content-Disposition") != "" || out.Body.Len() > 100 {
		t.Fatal("oversize source escaped bounded capture")
	}
}
