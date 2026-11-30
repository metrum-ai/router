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
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("login")
	}
	open := func() string { return openMountedQuotaForm(t, s) }
	id := open()
	submit := func(id, values string) string { return `{"form_id":"` + id + `","values":` + values + `}` }
	cancel := func(id string) string { return `{"form_id":"` + id + `"}` }
	if w := mountedInputDevice(t, replica, "admin", "GET", "forms", "", false); w.Code != 200 || !strings.Contains(w.Body.String(), id) {
		t.Fatalf("restore %d", w.Code)
	}
	for _, user := range []string{"other", "elsewhere"} {
		if w := mountedInputDevice(t, replica, user, "GET", "forms", "", false); strings.Contains(w.Body.String(), id) {
			t.Fatal("foreign restore")
		}
		if w := mountedInputDevice(t, replica, user, "POST", "forms/cancel", cancel(id), true); w.Code != 404 {
			t.Fatalf("foreign cancel %d", w.Code)
		}
	}
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/cancel", cancel(id), false); w.Code != 403 {
		t.Fatalf("csrf %d", w.Code)
	}
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/submit", submit(id, `{"unexpected":"sensitive-input-canary"}`), true); w.Code != 422 || strings.Contains(w.Body.String(), "sensitive-input-canary") {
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
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":29}`), true); w.Code != 503 {
		t.Fatalf("interrupted submit %d", w.Code)
	}
	if err := s.usage.db.Exec("DROP TRIGGER input_test_interrupt").Error; err != nil {
		t.Fatal(err)
	}
	if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "" {
		t.Fatal("failed proposal consumed form")
	}
	stale := open()
	w := mountedInputDevice(t, replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":29}`), true)
	if w.Code != 200 {
		t.Fatalf("submit %d %s", w.Code, w.Body.String())
	}
	var reply struct{ Proposal consoleWriteProposal }
	if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil || reply.Proposal.ID == "" {
		t.Fatal("missing proposal")
	}
	restored := mountedInputDevice(t, replica, "admin", "GET", "forms?form_id="+id, "", false)
	var saved struct{ Forms []assistantBrowserForm }
	if restored.Code != 200 || json.Unmarshal(restored.Body.Bytes(), &saved) != nil || len(saved.Forms) != 1 || saved.Forms[0].ID != id || saved.Forms[0].State != "submitted" || saved.Forms[0].ProposalID != reply.Proposal.ID {
		t.Fatal("submitted form did not restore its exact proposal")
	}
	for _, tc := range []struct {
		user, proposal string
		want           int
	}{
		{"admin", reply.Proposal.ID, 1}, {"admin", "missing", 0}, {"other", reply.Proposal.ID, 0}, {"elsewhere", reply.Proposal.ID, 0},
	} {
		got := mountedInputDevice(t, replica, tc.user, "GET", "approvals?proposal_id="+tc.proposal, "", false)
		var records struct{ Proposals []consoleWriteProposal }
		if got.Code != 200 || json.Unmarshal(got.Body.Bytes(), &records) != nil || len(records.Proposals) != tc.want || (tc.want == 1 && records.Proposals[0].ID != tc.proposal) {
			t.Fatalf("unexpected scoped proposal lookup for %s, status %d", tc.user, got.Code)
		}
	}
	if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "submitted" {
		t.Fatalf("submitted %q %v", state, err)
	}
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":30}`), true); w.Code != 409 {
		t.Fatalf("repeated submit %d", w.Code)
	}
	cfgBefore, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
	if err != nil || cfgBefore.Callers[0].Quota.Day.Requests == 29 {
		t.Fatal("unexpected mutation before confirmation")
	}
	if w := mountedInputDevice(t, replica, "admin", "POST", "apply", `{"proposal_id":"`+reply.Proposal.ID+`","confirmation":""}`, true); w.Code != 200 {
		t.Fatalf("confirm %d", w.Code)
	}
	cfgAfter, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
	if err != nil || cfgAfter.Callers[0].Quota.Day.Requests != 29 {
		t.Fatal("confirmation did not apply quota")
	}
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/submit", submit(stale, `{"quota.day.requests":31}`), true); w.Code != 412 {
		t.Fatalf("stale form submitted %d", w.Code)
	}
	id = open()
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/cancel", cancel(id), true); w.Code != 200 {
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
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":30}`), true); w.Code != 409 {
		t.Fatalf("expired submit %d", w.Code)
	}
	id = open()
	// Revoke the grant in the authoritative configuration. An in-memory
	// authorizer replacement can be superseded by the quota revision poller.
	active, _, err := loadConfigAdminRuntime(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ExportCanonicalYAML(s.configControlPlane, active.ActiveSetID)
	if err != nil {
		t.Fatal(err)
	}
	const grant = "p, basic:admin, search/dev, admin:quotas, read|write"
	if strings.Count(string(raw), grant) != 1 {
		t.Fatal("expected exactly one fixture quota grant")
	}
	updated := strings.Replace(string(raw), grant, "p, basic:admin, search/dev, admin:quotas, read", 1)
	setID, err := ImportCanonicalYAML(s.configControlPlane, "prod", "revoke-quota-write", []byte(updated), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateConfigSet(s.configControlPlane, "prod", setID, "fixture"); err != nil {
		t.Fatal(err)
	}
	for _, host := range []*Service{s, replica} {
		if err := host.reloadActiveConfigFromDB(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.assistantInputOutcome(r, sub, id); err == nil {
		t.Fatal("poll accepted a revoked grant pinned at run start")
	}
	if w := mountedInputDevice(t, replica, "admin", "GET", "forms", "", false); w.Code != 200 || strings.Contains(w.Body.String(), id) {
		t.Fatal("restore exposed a revoked form")
	}
	if w := mountedInputDevice(t, replica, "admin", "POST", "forms/submit", submit(id, `{"quota.day.requests":30}`), true); w.Code != 404 {
		t.Fatalf("revoked submit %d", w.Code)
	}
}

func mountedInputDevice(t *testing.T, service *Service, user, method, path, body string, csrf bool) *httptest.ResponseRecorder {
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

func openMountedQuotaForm(t *testing.T, s *Service) string {
	t.Helper()
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("login")
	}

	id, err := s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: "updateCallerQuota", Params: map[string]string{"id": "alice"}, Fields: []string{"quota.day.requests"}})
	if err != nil {
		t.Fatal(err)
	}
	return id
}
