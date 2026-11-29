// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
)

func TestConsoleWriteMountedApply(t *testing.T) {
	dir := t.TempDir()

	t.Setenv("OPENAI_API_KEY", "test-provider")
	t.Setenv("ALPHA_API_KEY", "test-alpha")
	t.Setenv("BETA_API_KEY", "test-beta")
	t.Setenv("WRITE_TEST_HASH", mustBcryptHash(t, "fixture"))
	canonical := strings.Replace(configAdminTestYAML, "  identifiers:", `  admin_reports:
    enabled: true
    path_prefix: /admin
    assistant: {enabled: true, allow_console_writes: true}
  admin_auth:
    basic:
      enabled: true
      allow_insecure_http: true
      trusted_proxy_cidrs: ["127.0.0.1/32"]
      users: [{username: admin, subject: "basic:admin", domain: search/dev, password_hash_env: WRITE_TEST_HASH}]
    authorization:
      enabled: true
      policy:
        - "p, basic:admin, search/dev, admin:assistant, use"
        - "p, basic:admin, search/dev, admin:quotas, read|write"
        - "p, basic:admin, search/dev, admin:callers, update|revoke"
        - "p, basic:admin, *, admin:projects, write"
  identifiers:`, 1)
	// Preserve the caller's unrelated lifetime cap and inherited daily token origin.
	canonical = strings.Replace(canonical, "quota_defaults: {unlimited: true}", "quota_defaults: {day: {tokens: 32}}", 1)
	canonical = strings.Replace(canonical, "  - id: alice", "  - id: alice\n    quota: {lifetime_tokens: 9000}", 1)
	canonical = "state_path: " + filepath.Join(dir, "state.json") + "\n" + strings.Replace(canonical, "server:", "server:\n  data_dir: "+dir, 1)
	var fixture Config
	if err := yamlUnmarshalForTest(canonical, &fixture); err != nil {
		t.Fatal(err)
	}
	if err := fixture.validate(false); err != nil {
		t.Fatal(err)
	}
	db := configAdminTestDBWithYAML(t, canonical)
	cfg, err := LoadActiveCanonicalConfig(db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.ConfigSource = ConfigSourceConfig{Mode: "database", Driver: "sqlite", Path: db.Dialector.(*sqlite.Dialector).DSN, RuntimeScope: "prod"}
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := func(method, path, body string) *http.Request {
		r := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth("admin", "fixture")
		r.Header.Set("Origin", "http://localhost")
		return r
	}
	csrf := httptest.NewRecorder()
	s.Handler().ServeHTTP(csrf, req("GET", "/admin/api/assistant/csrf", ""))
	if csrf.Code != 200 {
		t.Fatalf("csrf %d", csrf.Code)
	}
	withCookies := func(r *http.Request) {
		for _, cookie := range csrf.Result().Cookies() {
			r.AddCookie(cookie)
			if cookie.Name == adminReportsCSRFCookie {
				r.Header.Set("X-CSRF-Token", cookie.Value)
			}
		}
	}
	origin := req("POST", "/admin/api/assistant/agent/default/run", "")
	withCookies(origin)
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), origin)
	if !ok {
		t.Fatal("fixture auth")
	}
	propose := func() consoleWriteProposal {
		p, err := s.proposeConsoleWrite(origin, sub, "updateCallerQuota", map[string]string{"id": "alice"}, json.RawMessage(`{"quota":{"day":{"requests":17,"tokens":32},"month":{"requests":20,"tokens":60},"soft_pct":80}}`))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	apply := func(p consoleWriteProposal, phrase string, edit func(*http.Request)) int {
		t.Helper()
		b, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": phrase})
		r := req("POST", "/admin/api/assistant/apply", string(b))
		withCookies(r)
		if edit != nil {
			edit(r)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w.Code
	}
	p := propose()
	stale := propose()
	// Mutating the returned review copy must not change the stored request body.
	copy(p.Body, strings.Repeat("x", len(p.Body)))
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Origin", "https://elsewhere.invalid") },
		func(r *http.Request) { r.Header.Set("X-CSRF-Token", "bad") },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer caller-fixture") },
		func(r *http.Request) { r.Header.Set("X-API-Key", "fixture") },
		func(r *http.Request) { r.Header.Del("Cookie") },
	} {
		if code := apply(p, "", edit); code < 400 {
			t.Fatalf("accepted invalid request %d", code)
		}
	}
	if code := apply(p, "", nil); code != 200 {
		t.Fatalf("apply %d", code)
	}
	if code := apply(p, "", nil); code != 200 {
		t.Fatalf("replay %d", code)
	}
	if code := apply(stale, "", nil); code != 412 {
		t.Fatalf("stale %d", code)
	}
	updated, err := LoadActiveCanonicalConfig(db, "prod")
	if err != nil || updated.Callers[0].Quota.Day.Requests != 17 || updated.Callers[0].Quota.LifetimeTokens != 9000 || updated.Callers[0].Quota.Day.Tokens != 0 {
		t.Fatal("bound quota was not applied", err)
	}
	var count int64
	if err := db.Table("router_config_change_events").Where("actor_kind=? AND actor=? AND operation_id=?", "console", sub.subject, p.Operation).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("committed audits=%d err=%v", count, err)
	}
	deletion, err := s.proposeConsoleWrite(origin, sub, "deleteProject", map[string]string{"project": "unused"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !deletion.Destructive || apply(deletion, "", nil) != 400 {
		t.Fatal("typed confirmation bypassed")
	}
	bad := sub
	bad.source = "admin_key"
	if _, err := s.proposeConsoleWrite(origin, bad, "updateCallerQuota", nil, nil); !errors.Is(err, forbiddenTool) {
		t.Fatal("accepted machine identity")
	}
	if _, err := s.proposeConsoleWrite(origin, sub, "issueCaller", nil, json.RawMessage(`{"secret":"private"}`)); !errors.Is(err, forbiddenTool) {
		t.Fatal("accepted secret operation")
	}
	if _, err := s.proposeConsoleWrite(origin, sub, "updateCallerQuota", map[string]string{"id": "alice"}, json.RawMessage(`{"quota":{"secret":"private"}}`)); !errors.Is(err, invalidToolArgs) {
		t.Fatal("accepted unknown field")
	}
	if _, err := s.proposeConsoleWrite(origin, sub, "updateCallerQuota", map[string]string{"id": "../other"}, nil); !errors.Is(err, invalidToolArgs) {
		t.Fatal("accepted path traversal")
	}
	edit, err := s.assistantPrepareProposal(origin, sub, proposeCallerEdit, json.RawMessage(`{"id":"alice","patch":{"rate":{"rpm":77},"labels":{"team":"ops"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if edit.Operation != "updateCaller" || edit.Method != "PATCH" || edit.Destructive || apply(edit, "", nil) != 200 {
		t.Fatal("edit failed", edit.Operation)
	}
	updated, err = LoadActiveCanonicalConfig(db, "prod")
	if err != nil || updated.Callers[0].Rate.RPM != 77 || updated.Callers[0].Labels["team"] != "ops" || updated.Callers[0].Quota.Day.Requests != 17 {
		t.Fatal("caller edit did not preserve quota", err)
	}
	revoke, err := s.assistantPrepareProposal(origin, sub, proposeCallerRevocation, json.RawMessage(`{"id":"alice"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !revoke.Destructive || revoke.Phrase != "POST /admin/v1/callers/alice/revoke" || apply(revoke, "", nil) != 400 {
		t.Fatal("revoke did not require exact phrase")
	}
	if code := apply(revoke, revoke.Phrase, nil); code != 200 {
		t.Fatalf("confirmed revoke %d", code)
	}
	denied := propose()
	a, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:admin, search/dev, admin:assistant, use"}}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(a)
	if code := apply(denied, "", nil); code != 403 {
		t.Fatalf("revoked grant returned %d", code)
	}
	current := *s.configSnapshot.Load()
	current.Server.AdminReports.Assistant.AllowConsoleWrites = false
	s.configSnapshot.Store(&current)
	if code := apply(p, "", nil); code != 403 {
		t.Fatalf("flag off %d", code)
	}
}

func TestConsoleWritePrivateAuthentication(t *testing.T) {
	s := &Service{}
	r := httptest.NewRequest("POST", "/admin/v1/projects/test", nil)
	r.Header.Set("X-Console-Principal", "basic:admin")
	if _, err := (consoleWriteAuthenticator{s}).Authenticate(context.Background(), r); err == nil {
		t.Fatal("header forged a principal")
	}
	if validMachinePrincipal(Principal{Kind: "console", Subject: "basic:admin"}) {
		t.Fatal("machine chain accepts console kind")
	}
	cfg := &Config{}
	cfg.Server.AdminReports.Enabled = true
	cfg.Server.AdminReports.Assistant = AssistantConfig{Enabled: true, AllowConsoleWrites: true}
	s.cfg = cfg
	s.adminSession = newAdminSessionStore(AdminSessionConfig{})
	sub := adminAuthSubject{source: "oidc_session", subject: "user:alice", domain: "search/dev"}
	session, err := s.adminSession.create(sub)
	if err != nil {
		t.Fatal(err)
	}
	r.AddCookie(s.adminSession.cookie(session.cookieValue, time.Now().Add(time.Minute)))
	binding, ok := s.consoleBinding(r, sub)
	if !ok {
		t.Fatal("OIDC binding missing")
	}
	r2 := r.Clone(context.Background())
	r2.Header = r.Header.Clone()
	r2.Header.Del("Cookie")
	other, err := s.adminSession.create(sub)
	if err != nil {
		t.Fatal(err)
	}
	r2.AddCookie(s.adminSession.cookie(other.cookieValue, other.expiresAt))
	binding2, ok := s.consoleBinding(r2, sub)
	if !ok || binding == binding2 {
		t.Fatal("OIDC sessions share binding")
	}
}

func TestConsoleWriteRequiresCompleteQuota(t *testing.T) {
	registry, err := AdminV1DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	op, _ := registry.Lookup("updateCallerQuota")
	const complete = `{"quota":{"day":{"requests":0,"tokens":0},"month":{"requests":0,"tokens":0},"soft_pct":0}}`
	if _, ok := consoleWriteBody(op, json.RawMessage(complete)); !ok {
		t.Fatal("explicit zero replacement refused")
	}
	for _, path := range [][]string{{"day", "requests"}, {"day", "tokens"}, {"month", "requests"}, {"month", "tokens"}, {"soft_pct"}, {"day"}, {"month"}} {
		for _, remove := range []bool{true, false} {
			var body map[string]map[string]any
			if err := json.Unmarshal([]byte(complete), &body); err != nil {
				t.Fatal(err)
			}
			fields := body["quota"]
			if len(path) == 2 {
				fields = fields[path[0]].(map[string]any)
			}
			if remove {
				delete(fields, path[len(path)-1])
			} else {
				fields[path[len(path)-1]] = nil
			}
			raw, _ := json.Marshal(body)
			if _, ok := consoleWriteBody(op, raw); ok {
				t.Fatalf("accepted incomplete quota %v", path)
			}
		}
	}
}
