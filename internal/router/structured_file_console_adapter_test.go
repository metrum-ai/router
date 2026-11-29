// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStructuredFileConsoleAdapter(t *testing.T) {
	s, _ := newMountedConsoleFixture(t)
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	op, ok := reg.Lookup("updateCallerQuota")
	if !ok {
		t.Fatal("quota operation missing")
	}
	for _, tc := range []struct {
		user   string
		status int
	}{{"elsewhere", 403}, {"admin", 200}} {
		t.Run(tc.user, func(t *testing.T) {
			parent := httptest.NewRequest("POST", "http://localhost/admin/api/files/apply", nil)
			parent.RemoteAddr = "127.0.0.1:1234"
			parent.SetBasicAuth(tc.user, "fixture")
			sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), parent)
			if !ok {
				t.Fatal("browser authentication failed")
			}
			r := httptest.NewRequest(op.Method, strings.Replace(op.Path, "{id}", "alice", 1), strings.NewReader(`{"quota":{"day":{"requests":17}}}`))
			r.SetPathValue("id", "alice")
			etag, _, err := s.adminV1CurrentETag(r)
			if err != nil {
				t.Fatal(err)
			}
			r.Header.Set("If-Match", etag)
			r.Header.Set("Idempotency-Key", "structured-file-record")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			s.dispatchStructuredFile(parent, sub, op, w, r)
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tc.status, w.Body.String())
			}
		})
	}
}
