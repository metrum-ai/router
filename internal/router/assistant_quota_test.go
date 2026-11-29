// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAssistantQuotaPivotCanonicalAndRemaining(t *testing.T) {
	s := assistantKeysTestService(t)
	r := httptest.NewRequest("POST", "/?domain=other/test", nil)
	sub := adminAuthSubject{subject: "basic:pivot", source: "basic", domain: "local/test"}
	const extra = `
  - id: writer
    owner_user: alice
    project: local
    environment: test
    status: disabled
    quota: {unlimited: true}
`
	if err := s.configControlPlane.Exec("UPDATE router_config_documents SET canonical_yaml=canonical_yaml || ? WHERE config_set_id='set-1'", extra).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.configControlPlane.Exec("INSERT INTO router_config_callers (config_set_id,caller_id,owner_user,project,environment,status) VALUES ('set-1','writer','alice','local','test','disabled')").Error; err != nil {
		t.Fatal(err)
	}
	// The visible key overrides monthly requests; its daily limit comes from the global policy.
	if err := s.configControlPlane.Exec("UPDATE router_config_documents SET canonical_yaml=replace(replace(replace(canonical_yaml, ?, ?), ?, ?), ?, ?) WHERE config_set_id='set-1'",
		"  quota_defaults: {unlimited: true}\n", "", "server:", "server:\n  quota_defaults: {day: {requests: 42}}", "day: {requests: 42, tokens: 100}", "day: {tokens: 100}").Error; err != nil {
		t.Fatal(err)
	}
	cfg, _, err := s.assistantQuotaConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	s.configSnapshot.Store(&Config{}) // The DB admin read and the assistant must agree even if live config differs.
	now := time.Now().UTC()
	s.quota = &quotaStore{callers: map[string]*callerRuntime{}, state: persistentState{Callers: map[string]*callerState{"shared": {DayStart: dayStart(now), DayRequests: 42}}}}
	for _, c := range cfg.Callers {
		effective, err := cfg.ResolveCallerQuota(c)
		if err != nil {
			t.Fatal(err)
		}
		c.Quota = effective.Quota
		s.quota.callers[c.ID] = &callerRuntime{cfg: c, quotaScope: "shared", effectiveQuota: effective}
	}
	result, err := s.assistantQuotaPivot(r, sub, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := result.(assistantQuotaPivotResult).Rows
	if len(rows) != 2 {
		t.Fatal(rows)
	}
	if v := rows[0]; v.CallerKey != "visible" || v.User != "alice" || v.DailyRequestLimit == nil || *v.DailyRequestLimit != 42 ||
		v.RemainingRequests == nil || *v.RemainingRequests != 0 || v.Source != "global_default" || v.Scope != "global" || v.Unlimited {
		t.Fatal(v)
	}
	if u := rows[1]; u.CallerKey != "writer" || u.DailyRequestLimit != nil || u.RemainingRequests != nil || !u.Unlimited || u.Source != "key" || u.Scope != "writer" {
		t.Fatal(u)
	}
	if len(s.quota.state.Callers) != 1 || !s.quota.state.Callers["shared"].MonthStart.IsZero() {
		t.Fatal("quota observation changed the counters")
	}
	report := httptest.NewRecorder()
	s.handleAdminQuotaStatus(report, r, sub, false)
	var status struct {
		Callers []struct {
			ID        string              `json:"caller_id"`
			Effective ResolvedCallerQuota `json:"effective_quota"`
			Quota     struct {
				Day struct {
					Limit int64 `json:"configured_requests"`
					Left  int64 `json:"remaining_requests"`
				} `json:"day"`
			} `json:"quota"`
		} `json:"callers"`
	}
	if err := json.Unmarshal(report.Body.Bytes(), &status); err != nil || len(status.Callers) != 2 {
		t.Fatal(err, status)
	}
	for _, caller := range status.Callers {
		if caller.ID == "visible" && (caller.Quota.Day.Limit != 42 || caller.Quota.Day.Left != 0 || caller.Effective.Source != "key" || caller.Effective.Origins["day.requests"].Source != "global_default" || caller.Effective.Origins["month.requests"].Source != "key") {
			t.Fatal("canonical report disagrees", caller)
		}
	}
	s.quota.state.Callers["shared"].DayRequests = 39
	near, err := s.assistantQuotaPivot(r, sub, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	rows = near.(assistantQuotaPivotResult).Rows
	if rows[0].RemainingRequests == nil || *rows[0].RemainingRequests != 3 {
		t.Fatalf("near-limit row: %+v", rows[0])
	}
	// Follow an incomplete daily inventory with the selected caller's detail lookup.
	args, err := json.Marshal(map[string]string{"id": rows[0].CallerKey})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := s.assistantKeyRead(r, sub, "getCallerQuota", args)
	if err != nil {
		t.Fatal(err)
	}
	got := detail.(assistantKeyResult)
	policy := got.EffectiveQuota
	if policy == nil || policy.Quota.Day.Requests != 42 || policy.Quota.Month.Requests != 80 ||
		policy.Origins["day.requests"] != (QuotaOrigin{Source: "global_default", Scope: "global"}) ||
		policy.Origins["month.requests"] != (QuotaOrigin{Source: "key", Scope: "visible"}) {
		t.Fatalf("detail after pivot: %+v", policy)
	}
	for _, field := range []string{"42 requests (global_default, global)", "80 requests (key, visible)"} {
		if !strings.Contains(got.Rows[0].Quota, field) {
			t.Fatalf("missing %q in %q", field, got.Rows[0].Quota)
		}
	}
	scalar, err := s.assistantKeyRead(r, sub, "getCallerQuota", json.RawMessage(`{"id":"writer"}`))
	if err != nil {
		t.Fatal(err)
	}
	summary := scalar.(assistantKeyResult).Rows[0].Quota
	if !strings.Contains(summary, "Unlimited (explicit)") || strings.Contains(summary, "0 requests") {
		t.Fatal(summary)
	}
	for _, args := range []string{`{"domain":"*"}`, `{"groupBy":"token_id"}`, `null`, `[]`} {
		if _, err := s.assistantQuotaPivot(r, sub, json.RawMessage(args)); !errors.Is(err, invalidToolArgs) {
			t.Fatal("accepted pivot arguments", args, err)
		}
	}
	for _, subject := range []string{"basic:operator", "basic:limited", "basic:security"} {
		denied := sub
		denied.subject = subject
		if _, err := s.assistantQuotaPivot(r, denied, json.RawMessage(`{}`)); !errors.Is(err, forbiddenTool) {
			t.Fatal("missing grant", subject, err)
		}
	}
	delete(s.quota.callers, "visible")
	if value, err := s.assistantQuotaPivot(r, sub, json.RawMessage(`{}`)); value != nil || !errors.Is(err, quotaStatusUnavailable) {
		t.Fatal("missing usage returned a partial pivot", value, err)
	}
}

func TestAssistantQuotaPivotFiniteBoundsWithoutDailyRequests(t *testing.T) {
	for _, tc := range []struct {
		name, declaration string
		want              assistantQuotaBound
	}{
		{"monthly requests", "month: {requests: 4500}", assistantQuotaBound{"month.requests", 4500, "requests", "key", "visible"}},
		{"daily tokens", "day: {tokens: 900}", assistantQuotaBound{"day.tokens", 900, "tokens", "key", "visible"}},
		{"monthly tokens", "month: {tokens: 6000}", assistantQuotaBound{"month.tokens", 6000, "tokens", "key", "visible"}},
		{"lifetime tokens", "lifetime_tokens: 7500", assistantQuotaBound{"lifetime_tokens", 7500, "tokens", "key", "visible"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := assistantKeysTestService(t)
			const old = "day: {requests: 42, tokens: 100}\n      month: {requests: 80, tokens: 999}\n    key: {lifetime_tokens: 5000}"
			if err := s.configControlPlane.Exec("UPDATE router_config_documents SET canonical_yaml=replace(canonical_yaml, ?, ?) WHERE config_set_id='set-1'", old, tc.declaration).Error; err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", "/", nil)
			cfg, _, err := s.assistantQuotaConfig(r)
			if err != nil {
				t.Fatal(err)
			}
			s.quota = &quotaStore{callers: map[string]*callerRuntime{}}
			for _, c := range cfg.Callers {
				policy, err := cfg.ResolveCallerQuota(c)
				if err != nil {
					t.Fatal(err)
				}
				c.Quota = policy.Quota
				s.quota.callers[c.ID] = &callerRuntime{cfg: c, effectiveQuota: policy}
			}
			value, err := s.assistantQuotaPivot(r, adminAuthSubject{subject: "basic:pivot", source: "basic", domain: "local/test"}, json.RawMessage("{}"))
			if err != nil {
				t.Fatal(err)
			}
			rows := value.(assistantQuotaPivotResult).Rows
			if len(rows) != 1 {
				t.Fatal(rows)
			}
			got := rows[0]
			if got.Unlimited || got.DailyRequestLimit != nil || got.RemainingRequests != nil ||
				got.Source != tc.want.Source || got.Scope != tc.want.Scope || len(got.Bounds) != 1 || got.Bounds[0] != tc.want {
				t.Fatalf("pivot row %+v, want bound %+v", got, tc.want)
			}
		})
	}
}
