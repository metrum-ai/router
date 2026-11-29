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

func TestMountedAssistantPostureReport(t *testing.T) {
	const grant = "p, basic:admin, search/dev, admin:security_reports, write"
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg = strings.Replace(cfg, "    path_prefix: /admin", "    path_prefix: /admin\n    security: {enabled: true}", 1)
		return strings.Replace(cfg, "  identifiers:", "        - \""+grant+"\"\n  identifiers:", 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("sign-in")
		}
		return sub
	}
	if slices.Contains(s.assistantInputOperations(r, login("other"), reg), savePostureReport) {
		t.Fatal("ungranted form")
	}
	sub := login("admin")
	allowed := s.assistantInputOperations(r, sub, reg)
	if !slices.Contains(allowed, savePostureReport) {
		t.Fatal("missing form")
	}
	in := assistantInputRequest{Operation: savePostureReport, Fields: []string{"report"}}
	in.Suggestions = map[string]json.RawMessage{"report": json.RawMessage(`"pass"`)}
	if _, err := s.openAssistantInputForm(r, sub, in); err == nil {
		t.Fatal("accepted invented outcomes")
	}
	in.Suggestions = nil
	args, _ := json.Marshal(in)
	post := func(path string, body any, csrf bool) *httptest.ResponseRecorder {
		data, _ := json.Marshal(body)
		return mountedInputDevice(t, s, "admin", "POST", path, string(data), csrf)
	}
	var proposal consoleWriteProposal
	result, err := s.assistantRequestInput(r, sub, allowed, args, func(_ string, event map[string]any) {
		id := event["value"].(map[string]string)["form_id"]
		submit := func(values map[string]string) *httptest.ResponseRecorder {
			return post("forms/submit", map[string]any{"form_id": id, "values": values}, true)
		}
		for _, bad := range []map[string]string{{"generated_at": "2026-11-01T00:00:00Z", "detail": "private fixture"}, {"generated_at": "2026-11-01T00:00:00Z", "admin-listener": "unknown"}, {"admin-listener": "pass"}} {
			if w := submit(bad); w.Code != 422 || strings.Contains(w.Body.String(), "private fixture") {
				t.Fatalf("invalid input: %d", w.Code)
			}
		}
		w := submit(map[string]string{"generated_at": "2026-11-01T00:00:00Z", "admin-listener": "warn"})
		var reply struct{ Proposal consoleWriteProposal }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Proposal.ID == "" {
			t.Fatalf("submission: %d", w.Code)
		}
		proposal = reply.Proposal
	})
	if err != nil || !reflect.DeepEqual(result, map[string]string{"status": "submitted"}) {
		t.Fatalf("model projection: %v", err)
	}
	if before, err := s.usage.latestSecurityPostureReport(); err != nil || before != nil {
		t.Fatal("saved before confirmation")
	}
	payload := map[string]string{"proposal_id": proposal.ID, "confirmation": proposal.Phrase}
	if w := post("apply", payload, false); w.Code != 403 {
		t.Fatalf("missing CSRF: %d", w.Code)
	}
	if w := post("apply", payload, true); w.Code != 200 || w.Body.Len() != 0 {
		t.Fatalf("mounted apply: %d", w.Code)
	}
	report, err := s.usage.latestSecurityPostureReport()
	if err != nil || report == nil || report.Outcome != "warn" || !slices.Equal(report.Findings, []SecurityPostureReportCheck{{Check: "admin-listener", Status: "warn", Severity: "medium"}}) {
		t.Fatal("stored summary")
	}
	// A later report must survive both a confirmed replay and an ambiguous prior dispatch.
	report.GeneratedAt = "2026-11-02T00:00:00Z"
	if err := s.usage.saveSecurityPostureReport(*report); err != nil {
		t.Fatal(err)
	}
	if w := post("apply", payload, true); w.Code != 200 {
		t.Fatalf("confirmed replay: %d", w.Code)
	}
	if err := s.usage.db.Model(&consoleApproval{}).Where("id = ?", proposal.ID).Update("state", "applying").Error; err != nil {
		t.Fatal(err)
	}
	if w := post("apply", payload, true); w.Code != 409 {
		t.Fatalf("ambiguous replay: %d", w.Code)
	}
	latest, err := s.usage.latestSecurityPostureReport()
	if err != nil || latest.GeneratedAt != report.GeneratedAt {
		t.Fatal("replayed write")
	}
	raw, err := LoadActiveCanonicalYAML(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	next, err := ImportCanonicalYAML(s.configControlPlane, "prod", "remove-posture-grant", []byte(strings.Replace(string(raw), grant, "p, basic:other, search/dev, admin:security_reports, write", 1)), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateConfigSet(s.configControlPlane, "prod", next, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := s.reloadActiveConfigFromDB(); err != nil {
		t.Fatal(err)
	}
	if w := post("apply", payload, true); w.Code != 403 {
		t.Fatalf("revoked grant: %d", w.Code)
	}
}
