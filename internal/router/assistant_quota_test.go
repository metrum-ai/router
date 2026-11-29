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
`
	if err := s.configControlPlane.Exec("UPDATE router_config_documents SET canonical_yaml=canonical_yaml || ? WHERE config_set_id='set-1'", extra).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.configControlPlane.Exec("INSERT INTO router_config_callers (config_set_id,caller_id,owner_user,project,environment,status) VALUES ('set-1','writer','alice','local','test','disabled')").Error; err != nil {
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
		s.quota.callers[c.ID] = &callerRuntime{cfg: c, quotaScope: "shared"}
	}
	result, err := s.assistantQuotaPivot(r, sub, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(result)
	want := `{"rows":[{"user":"alice","callerKey":"visible","dailyRequestLimit":42,"remainingRequests":0},{"user":"alice","callerKey":"writer","dailyRequestLimit":null,"remainingRequests":null}]}`
	if string(raw) != want {
		t.Fatalf("pivot = %s", raw)
	}
	if len(s.quota.state.Callers) != 1 || !s.quota.state.Callers["shared"].MonthStart.IsZero() {
		t.Fatal("quota observation changed the counters")
	}
	report := httptest.NewRecorder()
	s.handleAdminQuotaStatus(report, r, sub, false)
	var status struct {
		Callers []struct {
			ID    string `json:"caller_id"`
			Quota struct {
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
		if caller.ID == "visible" && (caller.Quota.Day.Limit != 42 || caller.Quota.Day.Left != 0) {
			t.Fatal("canonical report disagrees", caller)
		}
	}
	s.quota.state.Callers["shared"].DayRequests = 39
	near, err := s.assistantQuotaPivot(r, sub, json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := near.(assistantQuotaPivotResult).Rows
	if rows[0].RemainingRequests == nil || *rows[0].RemainingRequests != 3 {
		t.Fatalf("near-limit row: %+v", rows[0])
	}
	scalar, err := s.assistantKeyRead(r, sub, "getCallerQuota", json.RawMessage(`{"id":"writer"}`))
	if err != nil {
		t.Fatal(err)
	}
	summary := scalar.(assistantKeyResult).Rows[0].Quota
	if !strings.Contains(summary, "unlimited requests") || strings.Contains(summary, "0 requests") {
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
