// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/metrum-ai/router/internal/structuredfile"
)

func TestStructuredFileConsole(t *testing.T) {
	const password = "console-files-test"
	t.Setenv("FILE_TEST_HASH", mustBcryptHash(t, password))
	dir := t.TempDir()
	cfg := testConfig(t, "http://127.0.0.1", "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, PathPrefix: "/admin/reports/ops", DefaultSince: "24h", MaxRange: "31d", MaxRows: 100}
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, TrustedProxyCIDRs: []string{"127.0.0.1/32"}, Users: []AdminBasicAuthUser{{Username: "operator", Subject: "basic:operator", Domain: "local/test", PasswordHashEnv: "FILE_TEST_HASH"}}}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:operator, local/test, admin:reports, read", "p, basic:operator, local/test, admin:callers, issue"}}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	server := httptest.NewTLSServer(s.Handler())
	defer server.Close()
	client := server.Client()
	client.Jar, _ = cookiejar.New(nil)
	headers := http.Header{}
	call := func(path, body string, want int) (http.Header, []byte) {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req, err := http.NewRequest(method, server.URL+"/admin/reports/ops/"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.SetBasicAuth("operator", password)
		for k := range headers {
			req.Header.Set(k, headers.Get(k))
		}
		req.Header.Set("Origin", server.URL)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || want != resp.StatusCode {
			t.Fatalf("%s: status %d, wanted %d: %s", path, resp.StatusCode, want, data)
		}
		return resp.Header, data
	}
	pageHeaders, html := call("files", "", 200)
	if !strings.Contains(pageHeaders.Get("Content-Security-Policy"), "script-src 'self'") || bytes.Count(html, []byte("<script")) != 1 || !bytes.Contains(html, []byte(`<script defer src="./static/structured-files.js"></script>`)) {
		t.Fatal("expected only the same-origin external script")
	}
	call("static/structured-files.js", "", 200)
	_, schema := call("api/files/template?kind=CallerKeys&schema=true", "", 200)
	if !bytes.Contains(schema, []byte(`"properties"`)) {
		t.Fatal("missing schema")
	}
	_, example := call("api/files/template?kind=CallerKeys", "", 200)
	var template map[string]any
	if json.Unmarshal(example, &template) != nil {
		t.Fatal("invalid template")
	}
	rows := []map[string]any{}
	for _, env := range []string{"test", "other"} {
		rows = append(rows, map[string]any{"id": "issue-" + env, "action": "issue", "body": map[string]any{"owner_user": "example", "project": "local", "environment": env, "key_slug": "slug", "allow": []string{"example-group"}}})
	}
	template["records"] = rows
	input, _ := json.Marshal(template)
	raw := string(input)
	const preview = "api/files/preview?format=json"
	const apply = "api/files/apply?format=json"
	call(preview, raw, 403)
	_, token := call("api/files/csrf", "", 200)
	var csrf map[string]string
	json.Unmarshal(token, &csrf)
	headers.Set("X-CSRF-Token", csrf["csrf_token"])
	h, summary := call(preview, raw, 200)
	if bytes.Contains(summary, []byte("owner_user")) || bytes.Contains(summary, []byte("example-group")) {
		t.Fatal("preview disclosed file values")
	}
	var review fileReport
	if json.Unmarshal(summary, &review) != nil || len(review.Records) != 2 {
		t.Fatal("missing record report")
	}
	headers.Set("X-File-Digest", h.Get("X-File-Digest"))
	headers.Set("If-Match", h.Get("ETag"))
	headers.Set("X-File-Batch", "1.old-preview")
	headers.Set("X-File-Confirm", review.Confirmation)
	call(apply, raw, 400)
	headers.Set("X-File-Batch", review.Batch)
	headers.Del("X-File-Confirm")
	call(apply, raw, 400)
	headers.Set("X-File-Confirm", review.Confirmation)
	headers.Set("If-Match", AdminETagForRevision(999))
	call(apply, raw, 412)
	headers.Set("If-Match", h.Get("ETag"))
	call(apply, strings.ReplaceAll(raw, "example-group", "different-group"), 400)
	call(apply, raw, 503)
	// Exercise response handling through the authenticated HTTP route. The private
	// mux belongs to the integration branch; this fixture uses a real policy decision.
	calls := 0
	s.structuredFileDispatch = func(parent *http.Request, sub adminAuthSubject, op Operation, w http.ResponseWriter, r *http.Request) {
		calls++
		var target callerAdminIssueRequest
		if op.ID != "issueCaller" || json.NewDecoder(r.Body).Decode(&target) != nil {
			t.Error("invalid issue operation")
			w.WriteHeader(400)
			return
		}
		sub.domain = authzDomainForProjectEnvironment(target.Project, target.Environment)
		if !s.authorizeAdmin(sub, op.Object, op.Action) {
			http.Error(w, "denied", 403)
			return
		}
		if r.Header.Get("If-Match") != h.Get("ETag") || r.Header.Get("Idempotency-Key") == "" {
			t.Error("missing preconditions")
		}
		writeJSON(w, 201, map[string]any{"caller": map[string]string{"id": "real-caller"}, "token": "private-fixture", "token_id": "omit"})
	}
	h, data := call(apply, raw, 200)
	if calls != 2 || h.Get("Cache-Control") != "no-store" || !strings.HasPrefix(h.Get("Content-Disposition"), "attachment;") {
		t.Fatal("missing download protection or dispatch")
	}
	_, params, _ := mime.ParseMediaType(h.Get("Content-Type"))
	parts := multipart.NewReader(bytes.NewReader(data), params["boundary"])
	part, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	summary, err = io.ReadAll(part)
	if err != nil || bytes.Contains(summary, []byte("private-fixture")) || json.Unmarshal(summary, &review) != nil || review.Records[1].Status != 403 || review.Records[0].Status != 201 {
		t.Fatal("invalid per-record result")
	}
	part, err = parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	var output struct {
		Records []struct {
			ID, Action string
			Body       map[string]string
		}
	}
	if json.NewDecoder(part).Decode(&output) != nil || len(output.Records) != 1 {
		t.Fatal("invalid attachment")
	}
	secret := output.Records[0]
	if secret.ID != "real-caller" || secret.Action != "issued" || len(secret.Body) != 1 || secret.Body["token"] != "private-fixture" {
		t.Fatal("incorrect credential projection")
	}
}

func TestStructuredFileProviderReferenceAndAdminAttachment(t *testing.T) {
	registry, err := NewAdminV1Registry(append(AdminV1Operations(), adminKeyOperations()...))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"putProvider", "issueAdminKey", "rotateCaller"} {
		t.Run(name, func(t *testing.T) {
			op, ok := registry.Lookup(name)
			if !ok {
				t.Fatal("missing operation")
			}
			rec := structuredfile.Record{ID: "record-id", Body: map[string]any{"api_key_env": "EXAMPLE_KEY", "ignored": "hidden"}}
			service := &Service{structuredFileDispatch: func(parent *http.Request, subject adminAuthSubject, op Operation, w http.ResponseWriter, r *http.Request) {
				if name == "putProvider" {
					var body map[string]string
					if r.URL.Query().Get("reference_only") != "true" || r.Method != "PUT" || r.PathValue("provider") != rec.ID || json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 1 || body["api_key_env"] != "EXAMPLE_KEY" {
						t.Error("invalid provider reference request")
					}
					writeJSON(w, 200, map[string]string{"provider": "safe"})
					return
				}
				if name == "issueAdminKey" {
					writeJSON(w, 201, map[string]string{"id": "issued-id", "secret": "fixture"})
					return
				}
				writeJSON(w, 200, map[string]string{"caller_id": "issued-id", "token": "fixture"})
			}}
			status, entry := service.runFileRecord(httptest.NewRequest("POST", "/admin/api/files/apply", nil), adminAuthSubject{}, op, rec, "batch-key", AdminETagForRevision(1))
			if status >= 300 {
				t.Fatal(status)
			}
			if name == "putProvider" {
				if entry != nil {
					t.Fatal("provider produced credential output")
				}
				return
			}
			field := "secret"
			if name == "rotateCaller" {
				field = "token"
			}
			body, ok := entry["body"].(map[string]string)
			if !ok || len(body) != 1 || body[field] != "fixture" || entry["id"] != "issued-id" || entry["action"] != "issued" {
				t.Fatal("invalid issued record")
			}
		})
	}
}

func TestStructuredFileReceiptExpiresAtDeadline(t *testing.T) {
	for _, tc := range []struct {
		batch string
		now   int64
		valid bool
	}{
		{"100.preview", 99, true}, {"100.preview", 100, false}, {"100.preview", 101, false},
		{"no-expiry", 0, false}, {"100.", 0, false},
	} {
		if currentFileBatch(tc.batch, time.Unix(0, tc.now)) != tc.valid {
			t.Fatal("unexpected receipt lifetime")
		}
	}
}
