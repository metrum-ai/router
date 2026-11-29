// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func assistantKeysTestService(t *testing.T) *Service {
	t.Helper()
	auth, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, basic:operator, local/test, admin:assistant, use",
		"p, basic:pivot, local/test, admin:assistant, use",
		"p, basic:pivot, local/test, admin:reports, read",
		"p, basic:pivot, local/test, admin:quotas, read",
		"p, basic:pivot, local/test, admin:callers, list",
		"p, basic:security, *, admin:assistant, use",
		"p, basic:security, *, admin:callers, list",
		"p, basic:security, local/test, admin:security_reports, read",
		"p, basic:operator, local/test, admin:callers, list",
		"p, basic:operator, local/test, admin:quotas, read",
		"p, basic:operator, *, admin:clients, list|get|review",
		"p, basic:limited, local/test, admin:assistant, use",
		"p, basic:limited, local/test, admin:clients, list|get|review",
		"p, basic:listonly, local/test, admin:assistant, use",
		"p, basic:listonly, *, admin:clients, list",
		"p, service:private-subject, local/test, admin:reports, read",
	}}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{configSnapshot: NewConfigSnapshot()}
	s.authorizerSnapshot.Store(auth)
	s.machineGeneration.Store(&adminMachineGeneration{authorizer: auth})
	s.configSnapshot.Store(&Config{Callers: []CallerConfig{
		{ID: "hidden", Project: "other", Environment: "test"},
		{ID: "visible", OwnerUser: "alice", Project: "local", Environment: "test", MetricsAdmin: true, Allow: []string{"summary", "chat"}, TokenHash: "private-verifier", TokenID: "private-token-id", RevokedTokenHash: "private-revoked", Honeytoken: &HoneytokenConfig{Label: "private-decoy-location"}, Quota: QuotaConfig{Day: BudgetConfig{Requests: 42, Tokens: 100}, Month: BudgetConfig{Requests: 80, Tokens: 999}}, Key: KeyConfig{LifetimeTokens: 5000}},
	}})
	s.cfg = &Config{}
	s.cfg.Server.ConfigSource.RuntimeScope = "staging"
	s.configControlPlane = callerAdminTestDB(t)
	doc := strings.NewReplacer("id: alice", "id: visible", "project: search", "project: local", "environment: dev", "environment: test").Replace(configAdminTestYAML) + `
    token_issued_at: '2026-07-21T12:00:00Z'
    quota:
      day: {requests: 42, tokens: 100}
      month: {requests: 80, tokens: 999}
    key: {lifetime_tokens: 5000}
  - id: hidden
    status: disabled
    owner_user: alice
    project: other
    environment: test
    quota: {unlimited: true}
`
	if err := s.configControlPlane.Exec("UPDATE router_config_documents SET canonical_yaml=? WHERE config_set_id='set-1'", doc).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range [][]any{{"visible", "local", "private-decoy-location"}, {"hidden", "other", ""}} {
		if err := s.configControlPlane.Exec(`INSERT INTO router_config_callers (config_set_id, caller_id, owner_user, project, environment, status, token_sha256, token_id, honeytoken_label) VALUES ('set-1', ?, 'alice', ?, 'test', 'disabled', '', '', ?)`, row...).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, group := range []string{"premium", "default"} {
		if err := s.configControlPlane.Exec(`INSERT INTO router_config_caller_allowed_groups (config_set_id,caller_id,group_name) VALUES ('set-1','visible',?)`, group).Error; err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestAssistantKeysScopeAndProjection(t *testing.T) {
	s := assistantKeysTestService(t)
	r := httptest.NewRequest("POST", "/?domain=other/test", nil)
	sub := adminAuthSubject{source: "basic", domain: "local/test", subject: "basic:operator"}
	if len(assistantKeyDefinitions()) != 5 {
		t.Fatal("wrong tool count")
	}
	for _, c := range assistantKeyContracts {
		args := `{}`
		if c.arg != "" {
			args = `{"` + c.arg + `":"visible"}`
		}
		for _, bad := range []adminAuthSubject{{}, {source: "basic", subject: "basic:limited", domain: "local/test"}, {source: "basic", subject: "basic:operator", domain: "other/test"}} {
			if _, err := s.assistantKeyRead(r, bad, c.name, json.RawMessage(args)); !errors.Is(err, forbiddenTool) {
				t.Fatalf("%s unauthorized result: %v", c.name, err)
			}
		}
		value, err := s.assistantKeyRead(r, sub, c.name, json.RawMessage(args))
		if c.global {
			if value != nil || !errors.Is(err, clientDirectoryUnavailable) {
				t.Fatalf("%s nil store: %v", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		rows := value.(assistantKeyResult).Rows
		if len(rows) != 1 || rows[0].ID != "visible" || (c.name == "listCallers" && (rows[0].Honeytoken != nil || rows[0].Owner != "alice" || rows[0].Created != "2026-07-21T12:00:00Z" || rows[0].Groups != "default, premium" || rows[0].Allow == nil || !slices.Equal(*rows[0].Allow, []string{"default", "premium"}))) {
			t.Fatal("incorrect caller projection")
		}
		data, _ := json.Marshal(value)
		if strings.Contains(string(data), "honeytoken") || strings.Contains(string(data), "private-") || strings.Contains(string(data), "hidden") {
			t.Fatal("caller projection leaked out-of-scope data")
		}
		if c.name == "getCallerQuota" {
			for _, v := range []string{"42 requests", "100 tokens", "80 requests", "999 tokens", "5000 tokens"} {
				if !strings.Contains(rows[0].Quota, v) {
					t.Fatal("quota limits missing")
				}
			}
		} else if rows[0].Quota != "" {
			t.Fatal("list disclosed quota detail")
		}
	}
	for _, id := range []string{"hidden", "absent"} {
		if _, err := s.assistantKeyRead(r, sub, "getCallerQuota", json.RawMessage(`{"id":"`+id+`"}`)); !errors.Is(err, callerQuotaNotFound) {
			t.Fatal("caller existence oracle", err)
		}
	}
	for _, bad := range []string{`{"id":"visible","domain":"*"}`, `{"id":"visible","id":"other"}`, `null`, `{}`, `{"id":1}`, `{"id":"visible"}{}`} {
		if _, err := s.assistantKeyRead(r, sub, "getCallerQuota", json.RawMessage(bad)); !errors.Is(err, invalidToolArgs) {
			t.Fatal("accepted malformed tool args")
		}
	}
	if assistantKeyOperation("issueAdminKey") {
		t.Fatal("advertised a credential mutation")
	}
}
func TestAssistantKeysClientProjection(t *testing.T) {
	s := assistantKeysTestService(t)
	_, db := newAdminKeyStoreForTest(t)
	if err := applyAdminClientSchema(db); err != nil {
		t.Fatal(err)
	}
	s.adminClients = &adminClientStore{db: db, now: time.Now}
	ctx := t.Context()
	if err := s.adminClients.create(ctx, adminClient{ID: "worker", Name: "private-label"}); err != nil {
		t.Fatal(err)
	}
	if err := s.adminClients.registerCredential(ctx, "worker", adminClientCredential{ID: "credential-one", Kind: "oauth", Identity: "private-identity", Subject: "service:private-subject", ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", nil)
	for _, c := range assistantKeyContracts {
		if !c.global {
			continue
		}
		args := `{}`
		if c.arg != "" {
			args = `{"client":"worker"}`
		}
		sub := adminAuthSubject{subject: "basic:operator", domain: "local/test", source: "basic"}
		result, err := s.assistantKeyRead(r, sub, c.name, json.RawMessage(args))
		if err != nil {
			t.Fatal(err)
		}
		rows := result.(assistantKeyResult).Rows
		if len(rows) != 2 || rows[1].ID != "credential-one" || rows[1].Owner != "worker" || rows[1].Expiry == "" {
			t.Fatal("incorrect credential projection")
		}
		raw, _ := json.Marshal(result)
		if strings.Contains(string(raw), "private-") {
			t.Fatal("disclosed raw identity or client label")
		}
		if (c.name == "getAdminClientAccessReview") != strings.Contains(rows[1].Permissions, "admin:reports read") {
			t.Fatal("wrong permission projection")
		}
		sub.subject = "basic:listonly"
		_, err = s.assistantKeyRead(r, sub, c.name, json.RawMessage(args))
		if c.action != "list" && !errors.Is(err, forbiddenTool) {
			t.Fatal("global list grant permitted detail or access review")
		}
	}
}

func TestAssistantKeysPerDomainSecurityGrant(t *testing.T) {
	s := assistantKeysTestService(t)
	r := httptest.NewRequest("POST", "/", nil)
	sub := adminAuthSubject{source: "basic", subject: "basic:security", domain: AdminGlobalDomain}
	for _, want := range []bool{true, false} {
		value, err := s.assistantKeyRead(r, sub, "listCallers", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		rows := value.(assistantKeyResult).Rows
		if len(rows) != 2 || rows[0].ID != "hidden" || rows[0].Honeytoken != nil || rows[1].Honeytoken == nil || *rows[1].Honeytoken != want || rows[1].Status != "disabled" {
			t.Fatalf("unexpected rows: %+v", rows)
		}
		if want {
			if err := s.configControlPlane.Exec("UPDATE router_config_callers SET honeytoken_label='' WHERE caller_id='visible'").Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	s.configControlPlane = nil
	if _, err := s.assistantKeyRead(r, sub, "listCallers", json.RawMessage(`{}`)); !errors.Is(err, callerDirectoryFileMode) {
		t.Fatal(err)
	}
}

func TestAssistantKeysClientDirectoryFileMode(t *testing.T) {
	s := assistantKeysTestService(t)
	s.configControlPlane = nil
	sub := adminAuthSubject{source: "basic", subject: "basic:operator", domain: "local/test"}
	_, err := s.assistantKeyRead(httptest.NewRequest("POST", "/", nil), sub, "listAdminClients", json.RawMessage(`{}`))
	if !errors.Is(err, clientDirectoryFileMode) {
		t.Fatal(err)
	}
}

func TestAssistantCallerQuotaRetryWithDirectoryID(t *testing.T) {
	s := assistantKeysTestService(t)
	r := httptest.NewRequest("POST", "/", nil)
	sub := adminAuthSubject{source: "basic", subject: "basic:operator", domain: "local/test"}
	call := func(name string, args json.RawMessage) (any, error) { return s.assistantKeyRead(r, sub, name, args) }
	// The Pi callback returns the same actionable message for absent and hidden IDs.
	for _, id := range []string{"test", "hidden"} {
		args, _ := json.Marshal(map[string]string{"id": id})
		var frame bytes.Buffer
		if err := assistantPiToolResult(&frame, "rpc", "getCallerQuota", args, true, call); err != nil {
			t.Fatal(err)
		}
		var reply struct{ Error assistantToolError }
		if err := json.Unmarshal(frame.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if reply.Error != callerQuotaNotFound || reply.Error.Class != "not-found" {
			t.Fatal(reply.Error)
		}
		for _, instruction := range []string{"listCallers", "status, environment and project", "Retry getCallerQuota", "If several match"} {
			if !strings.Contains(reply.Error.Message, instruction) {
				t.Fatalf("missing recovery instruction %q", instruction)
			}
		}
	}
	directory, err := call("listCallers", json.RawMessage("{}"))
	if err != nil {
		t.Fatal(err)
	}
	rows := directory.(assistantKeyResult).Rows
	if len(rows) != 1 || rows[0].Status != "disabled" || rows[0].Environment != "test" || rows[0].Project != "local" {
		t.Fatal(rows)
	}
	args, err := json.Marshal(map[string]string{"id": rows[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	result, err := call("getCallerQuota", args)
	if err != nil {
		t.Fatal(err)
	}
	policy := result.(assistantKeyResult).EffectiveQuota
	if policy == nil || policy.Quota.Month.Requests != 80 {
		t.Fatalf("retry policy: %+v", policy)
	}
}

func TestAssistantInventoryCoverage(t *testing.T) {
	s := assistantKeysTestService(t)
	_, db := newAdminKeyStoreForTest(t)
	if err := applyAdminClientSchema(db); err != nil {
		t.Fatal(err)
	}
	s.adminClients = &adminClientStore{db: db, now: time.Now}
	r := httptest.NewRequest("POST", "/", nil)
	for _, tc := range []struct {
		subject string
		reads   []string
		want    []map[string]string
	}{
		{"basic:pivot", []string{"listCallers"}, []map[string]string{{"listCallers": "read"}}},
		{"basic:listonly", []string{"listAdminClients"}, []map[string]string{{"listAdminClients": "read"}}},
		{"basic:operator", []string{"listCallers", "listAdminClients"}, []map[string]string{{"listCallers": "read", "listAdminClients": "unread"}, {"listCallers": "read", "listAdminClients": "read"}}},
	} {
		t.Run(tc.subject, func(t *testing.T) {
			sub := adminAuthSubject{subject: tc.subject, domain: "local/test", source: "basic"}
			status := map[string]string{}
			for i, name := range tc.reads {
				value, err := s.assistantKeyRead(r, sub, name, json.RawMessage("{}"))
				if err != nil {
					t.Fatal(err)
				}
				fields := map[string]json.RawMessage{}
				// Even a stale manifest must not reveal a directory outside the current grant.
				s.addInventoryCoverage(r, sub, map[string]bool{"listCallers": true, "listAdminClients": true}, status, name, value.(assistantKeyResult), fields)
				var coverage struct {
					Complete bool                                        `json:"complete_for_granted_sources"`
					Sources  []struct{ Operation, Status, Scope string } `json:"granted_sources"`
				}
				if err := json.Unmarshal(fields["inventory_coverage"], &coverage); err != nil {
					t.Fatal(err)
				}
				want := tc.want[i]
				if len(coverage.Sources) != len(want) || coverage.Complete != (i == len(tc.reads)-1) {
					t.Fatalf("unexpected coverage %s", fields["inventory_coverage"])
				}
				for _, source := range coverage.Sources {
					if want[source.Operation] != source.Status || source.Scope == "" {
						t.Fatalf("unexpected source %+v", source)
					}
				}
			}
		})
	}
	sub := adminAuthSubject{subject: "basic:listonly", domain: "local/test", source: "basic"}
	for i := 0; i <= assistantKeyMaxRows; i++ {
		if err := s.adminClients.create(t.Context(), adminClient{ID: fmt.Sprintf("worker-%d", i), Name: "test"}); err != nil {
			t.Fatal(err)
		}
		if i < assistantKeyMaxRows-1 {
			continue
		}
		v, err := s.assistantKeyRead(r, sub, "listAdminClients", json.RawMessage("{}"))
		if err != nil {
			t.Fatal(err)
		}
		rows := v.(assistantKeyResult)
		if len(rows.Rows) != assistantKeyMaxRows || rows.truncated != (i == assistantKeyMaxRows) {
			t.Fatalf("rows=%d truncated=%t after %d clients", len(rows.Rows), rows.truncated, i+1)
		}
	}
}

func TestCallerGroupAccess(t *testing.T) {
	for _, allow := range [][]string{nil, {}, {"default"}} {
		cfg := testConfig(t, "http://127.0.0.1:1", "test", t.TempDir())
		cfg.Callers[0].Allow = allow
		callers, err := prepareQuotaCallers(cfg)
		if err != nil {
			t.Fatal(err)
		}
		rc := requestContext{caller: callers[cfg.Callers[0].ID]}
		if got := rc.callerCanUseGroup(cfg.Server.DefaultModelGroup); got != (len(allow) > 0) {
			t.Fatalf("allow=%v default model authorized=%v", allow, got)
		}
		if rc.callerCanUseGroup("unlisted") {
			t.Fatal("unlisted group authorized")
		}
		if len(allow) == 0 {
			svc, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Authorization", "Bearer "+testToken)
			w := httptest.NewRecorder()
			svc.Handler().ServeHTTP(w, req)
			svc.Close()
			if w.Code != 404 {
				t.Fatalf("omitted model with empty allowlist returned %d", w.Code)
			}
		}
		_, err = GenerateCallerToken(TokenGenerateOptions{OwnerUser: "user", Project: "project", Allow: allow})
		if (err == nil) != (len(allow) > 0) {
			t.Fatalf("ordinary key issuance allow=%v error=%v", allow, err)
		}
	}
}

func TestAssistantSeededCallerGroupParity(t *testing.T) {
	s := assistantKeysTestService(t)
	mux := callerAdminTestMux(t, s.configControlPlane, nil)
	issued := callerAdminRequest(t, mux, "POST", "/admin/v1/callers/issue", map[string]any{
		"owner_user": "alex", "project": "demo", "environment": "staging", "key_slug": "decoy", "honeytoken_label": "synthetic-decoy",
	}, true)
	if issued.Code != 201 {
		t.Fatalf("seed issuance returned %d", issued.Code)
	}
	const id = "alex-demo-staging"
	var raw string
	if err := s.configControlPlane.Raw("SELECT canonical_yaml FROM router_config_documents WHERE config_set_id='set-1'").Scan(&raw).Error; err != nil {
		t.Fatal(err)
	}
	var doc Config
	if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range doc.Callers {
		if c.ID == id {
			found = true
			if len(c.Allow) != 0 || c.Honeytoken == nil {
				t.Fatal("unexpected seed declaration")
			}
		}
	}
	if !found {
		t.Fatal("seed declaration missing")
	}
	listed := callerAdminRequest(t, mux, "GET", "/admin/v1/callers", nil, true)
	var view callerAdminPublicListResponse
	if listed.Code != 200 || json.Unmarshal(listed.Body.Bytes(), &view) != nil {
		t.Fatalf("list returned %d", listed.Code)
	}
	var adminAllow []string
	for _, c := range view.Callers {
		if c.ID == id {
			adminAllow = c.Allow
		}
	}
	if adminAllow == nil || len(adminAllow) != 0 {
		t.Fatal("admin list did not return an empty array")
	}
	r := httptest.NewRequest("POST", "/", nil)
	// This subject can list callers across domains but can read security reports only in local/test.
	sub := adminAuthSubject{subject: "basic:security", domain: "demo/staging", source: "basic"}
	v, err := s.assistantKeyRead(r, sub, "listCallers", json.RawMessage("{}"))
	if err != nil {
		t.Fatal(err)
	}
	rows := v.(assistantKeyResult).Rows
	if len(rows) != 1 || rows[0].ID != id || rows[0].Groups != "" || rows[0].Honeytoken != nil {
		t.Fatal("incorrect caller metadata or domain scope")
	}
	b, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(b, &fields) != nil || string(fields["allow"]) != "[]" {
		t.Fatal("projected allow must be an empty array")
	}
}
