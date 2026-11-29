// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestMountedAssistantInputLifecycle(t *testing.T) {
	s, cfg := newMountedConsoleFixture(t)
	replica, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	device := func(service *Service, user, method, path, body string, csrf bool) *httptest.ResponseRecorder {
		t.Helper()
		request := func(method, path, body string) *http.Request {
			r := httptest.NewRequest(method, "http://localhost/admin/api/assistant/"+path, strings.NewReader(body))
			r.RemoteAddr = "127.0.0.1:1234"
			r.SetBasicAuth(user, "fixture")
			r.Header.Set("Origin", "http://localhost")
			return r
		}
		login := httptest.NewRecorder()
		service.Handler().ServeHTTP(login, request("GET", "csrf", ""))
		r := request(method, path, body)
		for _, cookie := range login.Result().Cookies() {
			r.AddCookie(cookie)
			if csrf && cookie.Name == adminReportsCSRFCookie {
				r.Header.Set("X-CSRF-Token", cookie.Value)
			}
		}
		w := httptest.NewRecorder()
		service.Handler().ServeHTTP(w, r)
		return w
	}
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("login")
	}
	open := func() string {
		t.Helper()
		id, err := s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: "updateCallerQuota", Params: map[string]string{"id": "alice"}, Fields: []string{"quota.day.requests"}})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	id := open()
	submit := func(id, values string) string { return `{"form_id":"` + id + `","values":` + values + `}` }
	cancel := func(id string) string { return `{"form_id":"` + id + `"}` }
	if w := device(replica, "admin", "GET", "forms", "", false); w.Code != 200 || !strings.Contains(w.Body.String(), id) {
		t.Fatalf("restore %d", w.Code)
	}
	for _, user := range []string{"other", "elsewhere"} {
		if w := device(replica, user, "GET", "forms", "", false); strings.Contains(w.Body.String(), id) {
			t.Fatal("foreign restore")
		}
		if w := device(replica, user, "POST", "forms/cancel", cancel(id), true); w.Code != 404 {
			t.Fatalf("foreign cancel %d", w.Code)
		}
	}
	if w := device(replica, "admin", "POST", "forms/cancel", cancel(id), false); w.Code != 403 {
		t.Fatalf("csrf %d", w.Code)
	}
	if w := device(replica, "admin", "POST", "forms/submit", submit(id, `{"unexpected":"sensitive-input-canary"}`), true); w.Code != 422 || strings.Contains(w.Body.String(), "sensitive-input-canary") {
		t.Fatalf("validation %d", w.Code)
	}
	var stored assistantInputRecord
	if err := s.usage.db.Where("id = ?", id).Take(&stored).Error; err != nil || strings.Contains(stored.Request, "sensitive-input-canary") {
		t.Fatal("validation input leaked into durable form", err)
	}
	if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "" {
		t.Fatalf("pending %q %v", state, err)
	}
	// A failed approval insert must roll back the pending-form transition.
	if err := s.usage.db.Exec("CREATE TRIGGER input_test_interrupt BEFORE INSERT ON router_assistant_approvals BEGIN SELECT RAISE(ABORT, 'interrupted'); END").Error; err != nil {
		t.Fatal(err)
	}
	if w := device(replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":29}`), true); w.Code != 503 {
		t.Fatalf("interrupted submit %d", w.Code)
	}
	if err := s.usage.db.Exec("DROP TRIGGER input_test_interrupt").Error; err != nil {
		t.Fatal(err)
	}
	if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "" {
		t.Fatal("failed proposal consumed form")
	}
	stale := open()
	w := device(replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":29}`), true)
	if w.Code != 200 {
		t.Fatalf("submit %d %s", w.Code, w.Body.String())
	}
	var reply struct{ Proposal consoleWriteProposal }
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Proposal.ID == "" {
		t.Fatal("missing proposal")
	}
	if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "submitted" {
		t.Fatalf("submitted %q %v", state, err)
	}
	if w := device(replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":30}`), true); w.Code != 409 {
		t.Fatalf("repeated submit %d", w.Code)
	}
	cfgBefore, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
	if err != nil || cfgBefore.Callers[0].Quota.Day.Requests == 29 {
		t.Fatal("unexpected mutation before confirmation")
	}
	if w := device(replica, "admin", "POST", "apply", `{"proposal_id":"`+reply.Proposal.ID+`","confirmation":""}`, true); w.Code != 200 {
		t.Fatalf("confirm %d", w.Code)
	}
	cfgAfter, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
	if err != nil || cfgAfter.Callers[0].Quota.Day.Requests != 29 {
		t.Fatal("confirmation did not apply quota")
	}
	if w := device(replica, "admin", "POST", "forms/submit", submit(stale, `{"quota.day.requests":31}`), true); w.Code != 412 {
		t.Fatalf("stale form submitted %d", w.Code)
	}
	id = open()
	if w := device(replica, "admin", "POST", "forms/cancel", cancel(id), true); w.Code != 200 {
		t.Fatalf("cancel %d", w.Code)
	}
	if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "cancelled" {
		t.Fatalf("cancelled %q %v", state, err)
	}
	id = open()
	if err := s.usage.db.Model(&assistantInputRecord{}).Where("id = ?", id).Update("expires", time.Now().Add(-time.Second).UnixMilli()).Error; err != nil {
		t.Fatal(err)
	}
	if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "expired" {
		t.Fatalf("expired %q %v", state, err)
	}
	if w := device(replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":30}`), true); w.Code != 409 {
		t.Fatalf("expired submit %d", w.Code)
	}
	// Two authenticated devices racing the same form can publish only one approval.
	id = open()
	before := int64(0)
	if err := s.usage.db.Model(&consoleApproval{}).Count(&before).Error; err != nil {
		t.Fatal(err)
	}
	results := make(chan int, 2)
	for _, host := range []*Service{s, replica} {
		go func(service *Service) {
			results <- device(service, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":31}`), true).Code
		}(host)
	}
	a, b := <-results, <-results
	if (a != 200 || b != 409) && (b != 200 || a != 409) {
		t.Fatalf("concurrent submit statuses %d %d", a, b)
	}
	var after int64
	if err := s.usage.db.Model(&consoleApproval{}).Count(&after).Error; err != nil || after != before+1 {
		t.Fatalf("concurrent submit created %d proposals", after-before)
	}
	id = open()
	revoked, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:admin, search/dev, admin:assistant, use"}}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(revoked)
	replica.authorizerSnapshot.Store(revoked)
	if _, err := s.assistantInputOutcome(r, sub, id); err == nil {
		t.Fatal("poll accepted a revoked grant pinned at run start")
	}
	if w := device(replica, "admin", "GET", "forms", "", false); w.Code != 200 || strings.Contains(w.Body.String(), id) {
		t.Fatal("restore exposed a revoked form")
	}
	if w := device(replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":30}`), true); w.Code != 404 {
		t.Fatalf("revoked submit %d", w.Code)
	}
}
