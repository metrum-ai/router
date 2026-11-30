// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestAssistantInputRegistryAndGrants(t *testing.T) {
	t.Setenv("ALPHA_API_KEY", "schema-alpha")
	t.Setenv("BETA_API_KEY", "schema-beta")
	fixture := strings.Replace(configAdminTestYAML, "quota_defaults: {unlimited: true}", "quota_defaults: {day: {requests: 90, tokens: 777}, month: {tokens: 8800}, soft_pct: 80}", 1)
	fixture = strings.Replace(fixture, "  - id: alice", "  - id: alice\n    quota: {month: {requests: 450}}\n    labels: {team: infrastructure}\n    rate: {rpm: 75}", 1)
	db := configAdminTestDBWithYAML(t, fixture)
	cfg, err := LoadActiveCanonicalConfig(db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Server.ConfigSource.RuntimeScope = "prod"
	cfg.Server.AdminReports.Enabled = true
	cfg.Server.AdminReports.Assistant.Enabled = true
	cfg.Server.AdminReports.Assistant.AllowConsoleWrites = true
	svc := Service{cfg: cfg, configControlPlane: db}
	grants := []string{"p, basic:admin, search/dev, admin:assistant, use", "p, basic:admin, search/dev, admin:quotas, write|read", "p, basic:admin, search/dev, admin:callers, update|list", "p, basic:admin, *, admin:config, read"}
	policy := func(lines []string) {
		t.Helper()
		auth, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: lines}, nil, nil, AdminAuthConfig{})
		if err != nil {
			t.Fatal(err)
		}
		svc.authorizerSnapshot.Store(auth)
	}
	policy(grants)
	r := httptest.NewRequest("POST", "/admin/api/assistant/run", nil)
	r.SetBasicAuth("admin", "fixture")
	sub := adminAuthSubject{source: "basic", subject: "basic:admin", domain: "search/dev", credentialID: "admin"}
	params := map[string]string{"id": "alice"}
	get := func(op string, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
		return svc.assistantInputSchema(r, sub, op, params, fields, suggestions)
	}
	quota, err := get("updateCallerQuota", []string{"quota.day.requests", "quota.month.requests"}, map[string]json.RawMessage{"quota.day.requests": json.RawMessage("15")})
	if err != nil {
		t.Fatal(err)
	}
	if quota.Fields[0].Prefill != int64(90) || quota.Fields[0].Source != "global_default (global)" || quota.Fields[1].Source != "key (alice)" || string(quota.Fields[0].Suggestion) != "15" {
		t.Fatalf("incorrect effective quota descriptors %+v", quota.Fields)
	}
	body, invalid := quota.validate(map[string]json.RawMessage{"quota.day.requests": json.RawMessage("14"), "quota.month.requests": json.RawMessage("450")})
	if len(invalid) > 0 {
		t.Fatal(invalid)
	}
	var patch adminCallerQuotaRequest
	if json.Unmarshal(body, &patch) != nil || patch.Quota.Day.Requests != 14 || patch.Quota.Day.Tokens != 777 || patch.Quota.Month.Tokens != 8800 || patch.Quota.SoftPct != 80 {
		t.Fatal("unrequested effective limits lost")
	}
	for _, bad := range []string{"-1", "1.25", "9007199254740992", "null", "true"} {
		if _, badFields := quota.validate(map[string]json.RawMessage{"quota.day.requests": json.RawMessage(bad)}); badFields["quota.day.requests"] == "" {
			t.Fatal("invalid numeric accepted")
		}
	}
	edit, err := get("updateCaller", []string{"allow", "rate.rpm", "labels", "rate.remove"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(edit.Fields[0].Choices, []string{"agent-default", "contract-group"}) || edit.Fields[1].Prefill != 75 || !reflect.DeepEqual(edit.Fields[2].Prefill, map[string]string{"team": "infrastructure"}) {
		t.Fatal("missing authorized options or prefill")
	}
	if _, err := get("updateCaller", []string{"allow"}, map[string]json.RawMessage{"allow": json.RawMessage(`["invented"]`)}); err == nil {
		t.Fatal("model supplied choice accepted")
	}
	if _, err := get("updateCaller", []string{"labels"}, map[string]json.RawMessage{"labels": json.RawMessage(`{"api_key":"sensitive-input-canary"}`)}); err == nil {
		t.Fatal("credential-shaped suggestion accepted")
	}
	if _, err := get("updateCallerQuota", []string{"quota.unlimited"}, nil); err == nil {
		t.Fatal("unreviewed registry field offered")
	}
	if _, err := get("updateCaller", []string{"token_hash"}, nil); err == nil {
		t.Fatal("non-registry field offered")
	}
	unknown := "private-untrusted-input"
	_, errs := edit.validate(map[string]json.RawMessage{unknown: json.RawMessage(`"private-untrusted-input"`)})
	encoded, _ := json.Marshal(errs)
	if strings.Contains(string(encoded), unknown) || errs["form"] != "unknown-field" {
		t.Fatal("unsafe field error")
	}
	valid := map[string]json.RawMessage{"allow": json.RawMessage(`["contract-group"]`), "rate.rpm": json.RawMessage("9"), "labels": json.RawMessage(`{"team":"engineering"}`), "rate.remove": json.RawMessage(`["concurrent"]`)}
	if _, e := edit.validate(valid); len(e) != 0 {
		t.Fatal(e)
	}
	valid["rate.remove"] = json.RawMessage(`["rpm"]`)
	if _, e := edit.validate(valid); e["rate.remove"] != "conflict" {
		t.Fatal("conflicting edits accepted")
	}
	policy(grants[:3])
	if _, err := get("updateCaller", []string{"allow"}, nil); err == nil {
		t.Fatal("hidden group choices exposed")
	}
	withoutLabels, err := get("updateCaller", []string{"labels"}, nil)
	if err != nil || withoutLabels.Fields[0].Prefill != nil {
		t.Fatal("hidden config labels exposed")
	}
	policy([]string{grants[0], "p, basic:admin, search/dev, admin:callers, update", "p, basic:admin, search/dev, admin:quotas, write"})
	noRead, err := get("updateCaller", []string{"rate.rpm"}, nil)
	if err != nil || noRead.Fields[0].Prefill != nil {
		t.Fatal("write-only caller read prefill")
	}
	if _, err := get("updateCallerQuota", []string{"quota.day.requests"}, nil); err == nil {
		t.Fatal("quota disclosed without read")
	}
	policy(grants[:1])
	if _, err := get("updateCaller", []string{"rate.rpm"}, nil); err == nil {
		t.Fatal("viewer obtained write form")
	}
	policy(grants)
	sub.domain = "search/prod"
	if _, err := get("updateCallerQuota", []string{"quota.day.requests"}, nil); err == nil {
		t.Fatal("foreign target accepted")
	}
}

func TestAssistantInputFieldTypesAndUnsetQuota(t *testing.T) {
	for _, tc := range []struct{ kind, yes, no string }{
		{"key-value", `{"a":"b"}`, `{"a":null}`}, {"boolean", "false", " null "}, {"boolean", "true", `"true"`}, {"date", `"2026-11-29"`, `"2026-11-31"`}, {"duration", `"90m"`, `"someday"`},
		{"single-choice", `"known"`, `"invented"`}, {"text", `"approved label"`, `"a\nline"`}, {"secret", `"browser-only"`, "false"},
	} {
		f := assistantFormField{Type: tc.kind, Choices: []string{"known"}}
		if _, err := f.value(json.RawMessage(tc.yes)); err != "" {
			t.Fatalf("%s refused valid field", tc.kind)
		}
		if _, err := f.value(json.RawMessage(tc.no)); err == "" {
			t.Fatalf("%s accepted invalid field", tc.kind)
		}
	}
	for _, tc := range []struct {
		quota  QuotaConfig
		source string
	}{
		{QuotaConfig{Unlimited: true}, "Unlimited (explicit), key (alice)"}, {QuotaConfig{Month: BudgetConfig{Tokens: 50}}, "No daily request limit"},
	} {
		f := assistantFormField{Name: "quota.day.requests"}
		if !f.quotaField(reflect.TypeOf(int64(0)), ResolvedCallerQuota{Quota: tc.quota, Source: "key", Scope: "alice"}) || f.Prefill != nil || f.Source != tc.source {
			t.Fatalf("unset quota misrepresented %+v", f)
		}
	}
}
