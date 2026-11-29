// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestMountedIssueCallerForm(t *testing.T) {
	s, cfg := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		return strings.Replace(cfg, "update|revoke", "update|revoke|issue\"\n        - \"p, basic:admin, *, admin:config, read", 1)
	})
	form := assistantInputRequest{Operation: "issueCaller", Params: map[string]string{"project": "search", "environment": "dev"}, Fields: []string{"owner_user", "allow"}}
	open := func(user string) (string, error) {
		r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		return s.openAssistantInputForm(r, sub, form)
	}
	if _, err := open("other"); err == nil {
		t.Fatal("missing issue grant accepted")
	}
	form.Params["environment"] = "prod"
	if _, err := open("admin"); err == nil {
		t.Fatal("cross-domain form accepted")
	}
	form.Params["environment"] = "dev"
	id, err := open("admin")
	if err != nil {
		t.Fatal(err)
	}
	post := func(user, path, body string, csrf bool) *httptest.ResponseRecorder {
		return mountedInputDevice(t, s, user, "POST", path, body, csrf)
	}
	submit := func(extra string) *httptest.ResponseRecorder {
		return post("admin", "forms/submit", `{"form_id":"`+id+`","values":{"owner_user":"alice","allow":["agent-default"]`+extra+`}}`, true)
	}
	if w := submit(`,"metrics_admin":true`); w.Code != 422 {
		t.Fatalf("unexpected field status %d", w.Code)
	}
	w := submit("")
	var reply struct{ Proposal consoleWriteProposal }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Proposal.ID == "" {
		t.Fatalf("submit status %d", w.Code)
	}
	body := `{"proposal_id":"` + reply.Proposal.ID + `","confirmation":""}`
	if w := post("other", "apply", body, true); w.Code != 404 {
		t.Fatalf("foreign apply %d", w.Code)
	}
	if w := post("admin", "apply", body, false); w.Code != 403 {
		t.Fatalf("csrf %d", w.Code)
	}
	w = post("admin", "apply", body, true)
	var secret struct{ Token string }
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &secret) != nil || secret.Token == "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("initial delivery status %d", w.Code)
	}
	if replay := post("admin", "apply", body, true); replay.Code != 201 || replay.Body.Len() != 0 {
		t.Fatal("unexpected replay")
	}
	for _, path := range []string{"forms", "approvals"} {
		w := mountedInputDevice(t, s, "admin", "GET", path, "", false)
		if strings.Contains(w.Body.String(), secret.Token) {
			t.Fatal("credential visible on restore")
		}
	}
	for _, suffix := range []string{"", "-wal", "-journal"} {
		data, err := os.ReadFile(cfg.Server.UsageDB.Path + suffix)
		if suffix != "" && os.IsNotExist(err) {
			continue
		}
		if err != nil {
			t.Fatal("could not inspect usage database")
		}
		if bytes.Contains(data, []byte(secret.Token)) {
			t.Fatal("issued credential present in usage database")
		}
	}

}
