// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMountedPartialConfigForms(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg = strings.ReplaceAll(cfg, "domain: search/dev", "domain: search")
		cfg = strings.ReplaceAll(cfg, ", search/dev, admin:", ", search, admin:")
		cfg = strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, admin:projects, read"
        - "p, basic:admin, *, admin:budgets, read|write"
        - "p, basic:admin, *, admin:retention, write|force"
        - "p, basic:admin, *, admin:config, read"
        - "p, basic:other, *, admin:projects, read|write"
        - "p, basic:other, *, admin:budgets, read"
        - "p, basic:other, *, admin:retention, write"
        - "p, basic:other, *, admin:config, read"
        - "p, basic:elsewhere, *, admin:projects, read|write"
        - "p, basic:elsewhere, *, admin:budgets, read|write"
  retention:
    enabled: true
    dry_run: true
    default_batch_size: 20
    classes:
      - {data_class: usage_diagnostics, retention_days: 30, batch_size: 7}
      - {data_class: content_capture, retention_days: 60, batch_size: 8}
  identifiers:`, 1)
		return cfg + `
users: [{id: alice}]
projects:
  - id: search
    name: Search
    description: Kept
    quota_defaults: {day: {requests: 99}}
    share_cache_within_project: true
    budget: {daily_usd: 10.5, monthly_usd: 88, alert_thresholds: [50, 75]}
    environments:
      - {id: dev, name: Dev, quota_defaults: {day: {requests: 10}}}
      - {id: prod, name: Production, description: Untouched}
project_memberships: [{user_id: alice, project: search, environment: dev, role: developer}]
`
	})
	project := map[string]string{"project": "search"}
	login := func(user string) (*http.Request, adminAuthSubject) {
		r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		return r, sub
	}
	open := func(user, op string, params map[string]string, names ...string) (string, error) {
		r, sub := login(user)
		return s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: op, Params: params, Fields: names})
	}
	mustOpen := func(user, op string, params map[string]string, names ...string) string {
		t.Helper()
		id, err := open(user, op, params, names...)
		if err != nil {
			t.Fatalf("open %s: %v", op, err)
		}
		return id
	}
	post := func(user, path string, payload any, status int) []byte {
		t.Helper()
		body, _ := json.Marshal(payload)
		w := mountedInputDevice(t, s, user, "POST", path, string(body), true)
		if w.Code != status {
			t.Fatalf("%s: %d want %d %s", path, w.Code, status, w.Body)
		}
		return w.Body.Bytes()
	}
	submit := func(user, id string, values map[string]any, status int) consoleWriteProposal {
		t.Helper()
		raw := post(user, "forms/submit", map[string]any{"form_id": id, "values": values}, status)
		var out struct{ Proposal consoleWriteProposal }
		if status == 200 {
			if err := json.Unmarshal(raw, &out); err != nil || out.Proposal.ETag == "" {
				t.Fatal("missing proposal", err)
			}
		}
		return out.Proposal
	}
	toolSubmit := func(user string, form assistantInputRequest, values map[string]any) consoleWriteProposal {
		t.Helper()
		r, sub := login(user)
		reg, err := s.adminV1ProductionRegistry()
		if err != nil {
			t.Fatal(err)
		}
		args, err := json.Marshal(form)
		if err != nil {
			t.Fatal(err)
		}
		var proposal consoleWriteProposal
		result, err := s.assistantRequestInput(r, sub, s.assistantInputOperations(r, sub, reg), args, func(_ string, event map[string]any) {
			id := event["value"].(map[string]string)["form_id"]
			proposal = submit(user, id, values, 200)
		})
		if err != nil || !reflect.DeepEqual(result, map[string]string{"status": "submitted"}) {
			t.Fatalf("%s tool outcome: %v %v", form.Operation, result, err)
		}
		return proposal
	}
	apply := func(user string, p consoleWriteProposal, phrase string, status int) {
		t.Helper()
		post(user, "apply", map[string]string{"proposal_id": p.ID, "confirmation": phrase}, status)
	}
	load := func() map[string]any {
		t.Helper()
		raw, err := LoadActiveCanonicalYAML(s.configControlPlane, "prod")
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err = yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return doc
	}
	before := load()
	if _, err := open("elsewhere", "putProject", project, "name"); err == nil {
		t.Fatal("environment-only principal received project form")
	}
	if _, err := open("other", "putProject", project, "budget.daily_usd"); err == nil {
		t.Fatal("budget form without budget write")
	}
	if _, err := open("admin", "putRetentionPolicy", nil, "force"); err == nil {
		t.Fatal("operator could set force")
	}
	stale := mustOpen("admin", "putProject", project, "description")
	staleID := mustOpen("admin", "putRetentionPolicy", nil, "retention.default_batch_size")
	staleApproval := submit("admin", staleID, map[string]any{"retention.default_batch_size": 30}, 200)

	p := toolSubmit("other", assistantInputRequest{Operation: "putProject", Params: project, Fields: []string{"name", "environments.dev.name"}}, map[string]any{"name": "Renamed", "environments.dev.name": "Development"})
	if p.Destructive || strings.Contains(string(p.Body), "\"budget\"") {
		t.Fatal("ordinary edit acquired a budget write or typed requirement")
	}
	apply("other", p, "", 200)
	submit("admin", stale, map[string]any{"description": "obsolete"}, 412)
	apply("admin", staleApproval, "", 412)
	id := mustOpen("admin", "putProject", project, "budget.daily_usd")
	p = submit("admin", id, map[string]any{"budget.daily_usd": 9.25}, 200)
	if !p.Destructive || p.Phrase == "" {
		t.Fatal("budget confirmation missing")
	}
	apply("admin", p, "", 400)
	apply("admin", p, p.Phrase, 200)
	const days = "retention.classes.usage_diagnostics.retention_days"
	id = mustOpen("other", "putRetentionPolicy", nil, days)
	submit("other", id, map[string]any{days: 36501}, 422)
	submit("other", id, map[string]any{days: 10}, 403)
	p = submit("other", id, map[string]any{days: 40}, 200)
	if p.Destructive {
		t.Fatal("longer retention requires typed confirmation")
	}
	apply("other", p, "", 200)
	p = toolSubmit("admin", assistantInputRequest{Operation: "putRetentionPolicy", Params: map[string]string{}, Fields: []string{days}}, map[string]any{days: 12})
	if !p.Destructive || p.Phrase == "" || !strings.Contains(string(p.Body), `"force":true`) {
		t.Fatal("missing destructive retention approval")
	}
	apply("admin", p, "", 400)
	apply("admin", p, p.Phrase, 200)
	pending := mustOpen("admin", "putRetentionPolicy", nil, days)
	pendingProposal := submit("admin", pending, map[string]any{days: 8}, 200)
	revoked, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:admin, search, admin:assistant, use", "p, basic:admin, *, admin:config, read", "p, basic:admin, *, admin:retention, write"}}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(revoked)
	apply("admin", pendingProposal, pendingProposal.Phrase, 403)
	// Compare complete canonical documents, including unrelated declarations.
	row := before["projects"].([]any)[0].(map[string]any)
	row["name"] = "Renamed"
	row["environments"].([]any)[0].(map[string]any)["name"] = "Development"
	row["budget"].(map[string]any)["daily_usd"] = 9.25
	before["server"].(map[string]any)["retention"].(map[string]any)["classes"].([]any)[0].(map[string]any)["retention_days"] = 12
	after := load()
	if !reflect.DeepEqual(before, after) {
		for k, v := range before {
			if !reflect.DeepEqual(v, after[k]) {
				t.Errorf("unexpected changes under %s", k)
			}
		}
		t.Fatal("omitted declarations changed")
	}
}

func TestPartialBudgetThresholds(t *testing.T) {
	reg, err := AdminV1DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Lookup("putProject")
	original := &adminProjectWriteRequest{Budget: &ProjectBudgetConfig{DailyUSD: 2.5, MonthlyUSD: 20, AlertThresholds: []int{90}}}
	path := "budget.alert_thresholds"
	v, ok := partialConfigValue(original, path)
	if !ok {
		t.Fatal("budget field")
	}
	field, ok := partialConfigField(path, v)
	if !ok {
		t.Fatal("budget schema")
	}
	schema := assistantFormSchema{operation: op, partial: &partialConfigForm{project: original}, Fields: []assistantFormField{field}}
	for _, bad := range []string{`["101"]`, `["50","50"]`, `[5]`} {
		if _, invalid := schema.validate(map[string]json.RawMessage{path: json.RawMessage(bad)}); invalid[path] == "" {
			t.Fatal("invalid threshold accepted")
		}
	}
	for _, valid := range []string{`["25","75"]`, `[]`} {
		body, invalid := schema.validate(map[string]json.RawMessage{path: json.RawMessage(valid)})
		var out adminProjectWriteRequest
		if len(invalid) > 0 || json.Unmarshal(body, &out) != nil || out.Budget == nil || out.Budget.DailyUSD != 2.5 || out.Budget.MonthlyUSD != 20 {
			t.Fatal("budget merge failed")
		}
		if valid == "[]" && len(out.Budget.AlertThresholds) != 0 || valid != "[]" && !reflect.DeepEqual(out.Budget.AlertThresholds, []int{25, 75}) {
			t.Fatal("threshold merge failed")
		}
	}
}

func TestPartialRetentionInheritedBatch(t *testing.T) {
	reg, err := AdminV1DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	op, _ := reg.Lookup("putRetentionPolicy")
	base := &adminRetentionWriteRequest{Retention: RetentionConfig{Enabled: true, DefaultBatchSize: 30, Classes: []RetentionClassConfig{{DataClass: "content_capture", RetentionDays: 60}, {DataClass: "usage_diagnostics", RetentionDays: 15, BatchSize: 3}}}}
	name := "retention.classes.content_capture.retention_days"
	prototype := adminRetentionWriteRequest{Retention: effectiveRetentionConfig(base.Retention)}
	value, ok := partialConfigValue(&prototype, name)
	if !ok {
		t.Fatal("missing class")
	}
	field, ok := partialConfigField(name, value)
	if !ok {
		t.Fatal("missing retention field")
	}
	schema := assistantFormSchema{operation: op, partial: &partialConfigForm{retention: base}, Fields: []assistantFormField{field}}
	body, invalid := schema.validate(map[string]json.RawMessage{name: json.RawMessage("90")})
	var out adminRetentionWriteRequest
	if len(invalid) > 0 || json.Unmarshal(body, &out) != nil || out.Force || out.Retention.Classes[0].BatchSize != 0 || out.Retention.Classes[0].RetentionDays != 90 || !reflect.DeepEqual(base.Retention.Classes[1], out.Retention.Classes[1]) {
		t.Fatal("class update disturbed the inherited batch or unrelated class", invalid)
	}
}
