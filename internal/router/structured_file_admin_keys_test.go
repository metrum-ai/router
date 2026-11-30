// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStructuredFileMountedAdminKeyLifecycle(t *testing.T) {
	t.Chdir(t.TempDir())
	recovery, err := GenerateAdminAPIKey("recovery", nil, callerTokenHashMinIterations)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("FILE_RECOVERY_HASH", recovery.TokenHash)
	s, _ := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		c = strings.Replace(c, "    basic:", `    api_keys:
      - {key_id: recovery, key_hash_env: FILE_RECOVERY_HASH, domain: "*", permissions: ["config:read"]}
    basic:`, 1)
		return strings.Replace(c, "  identifiers:", `        - "g, adminkey:recovery, security-admin, *"
        - "p, adminkey:recovery, *, admin:policy, write|activate"
        - "p, basic:admin, *, admin:keys, list|get|issue|rotate"
        - "p, basic:admin, search/dev, admin:reports, read"
  identifiers:`, 1)
	})
	call := func(path, body string, headers http.Header, cookies []*http.Cookie) *httptest.ResponseRecorder {
		method := "POST"
		if body == "" {
			method = "GET"
		}
		r := httptest.NewRequest(method, "http://localhost/admin/api/files/"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth("admin", "fixture")
		r.Header.Set("Origin", "http://localhost")
		for k := range headers {
			r.Header.Set(k, headers.Get(k))
		}
		for _, cookie := range cookies {
			r.AddCookie(cookie)
			if cookie.Name == adminReportsCSRFCookie {
				r.Header.Set("X-CSRF-Token", cookie.Value)
			}
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	login := call("csrf", "", nil, nil)
	if login.Code != 200 {
		t.Fatalf("login status %d", login.Code)
	}
	cookies := login.Result().Cookies()
	preview := func(body string) http.Header {
		t.Helper()
		w := call("preview?format=json", body, nil, cookies)
		var report fileReport
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &report) != nil || len(report.Records) != 1 {
			t.Fatalf("preview status %d", w.Code)
		}
		headers := http.Header{}
		headers.Set("If-Match", w.Header().Get("ETag"))
		headers.Set("X-File-Batch", report.Batch)
		headers.Set("X-File-Digest", w.Header().Get("X-File-Digest"))
		headers.Set("X-File-Confirm", report.Confirmation)
		return headers
	}
	issued := func(body string, h http.Header) (string, string) {
		t.Helper()
		w := call("apply?format=json", body, h, cookies)
		typ, params, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
		if w.Code != 200 || typ != "multipart/form-data" || w.Header().Get("Cache-Control") != "no-store" {
			var report fileReport
			_ = json.Unmarshal(w.Body.Bytes(), &report)
			t.Fatalf("apply status %d, rows %v", w.Code, report.Records)
		}
		parts := multipart.NewReader(w.Body, params["boundary"])
		for {
			p, err := parts.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal("invalid attachment")
			}
			if p.FormName() != "credentials" {
				continue
			}
			var out struct {
				Records []struct {
					ID   string
					Body struct{ Secret string }
				}
			}
			if json.NewDecoder(p).Decode(&out) != nil || len(out.Records) != 1 || !strings.HasPrefix(out.Records[0].Body.Secret, adminAPIKeyPrefix) {
				t.Fatal("missing issued credential")
			}
			return out.Records[0].ID, out.Records[0].Body.Secret
		}
		t.Fatal("missing credential part")
		return "", ""
	}
	issue := fmt.Sprintf(`{"apiVersion":"metrum.ai/router/v1","kind":"AdminCredentials","records":[{"id":"issue","action":"issue","body":{"expires_at":%q}}]}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	h := preview(issue)
	id, secret := issued(issue, h)
	replay := call("apply?format=json", issue, h, cookies)
	if bytes.Contains(replay.Body.Bytes(), []byte(secret)) || strings.Contains(replay.Header().Get("Content-Type"), "multipart/") {
		t.Fatal("issue returned a second credential")
	}
	rotate := fmt.Sprintf(`{"apiVersion":"metrum.ai/router/v1","kind":"AdminCredentials","records":[{"id":%q,"action":"rotate","body":{"overlap":"0s"}}]}`, id)
	first, second := preview(rotate), preview(rotate)
	rotatedID, rotated := issued(rotate, first)
	if rotatedID != id || rotated == secret {
		t.Fatal("rotation did not replace the credential")
	}
	stale := call("apply?format=json", rotate, second, cookies)
	if stale.Code != 400 && stale.Code != 412 {
		t.Fatalf("stale rotation status %d", stale.Code)
	}
	key, err := s.adminKeys.get(t.Context(), id)
	if err != nil || key.Revision != 2 {
		t.Fatal("stale rotation changed the key revision")
	}
}
