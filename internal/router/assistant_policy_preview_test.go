// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestMountedConsolePolicyPreview(t *testing.T) {
	const grant = "p, basic:admin, *, admin:policy, read"
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg = strings.Replace(cfg, "  identifiers:", "        - \"p, basic:other, *, *, .*\"\n  identifiers:", 1)
		cfg = strings.Replace(cfg, "allow_console_writes: true", "allow_console_writes: false", 1)
		return strings.Replace(cfg, "  identifiers:", "        - \""+grant+"\"\n  identifiers:", 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("console login")
		}
		return sub
	}
	names := func(sub adminAuthSubject) []string {
		var names []string
		for _, def := range (assistantReportReader{s, r, sub}).policyDefinitions() {
			tool := def.(map[string]any)
			names = append(names, tool["function"].(map[string]any)["name"].(string))
		}
		return names
	}
	sub := login("admin")
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	if s.consoleWrites.mux != nil || len(s.assistantRegistryProposals(r, sub, reg)) != 0 {
		t.Fatal("write gate opened")
	}
	offered := names(sub)
	for _, id := range []string{"simulatePolicySet", "validatePolicySet"} {
		if !slices.Contains(offered, id) {
			t.Fatalf("missing read %s", id)
		}
	}
	db := s.usage.db
	if err := db.FirstOrCreate(&policyMutationRevision{ID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&authzPolicySetRecord{ID: "candidate", Name: "candidate", Version: 1, Status: "draft"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&authzPolicyRuleRecord{PolicySetID: "candidate", PType: "p", SubjectOrRole: "basic:admin", Domain: "*", Object: "admin:reports", Action: "read"}).Error; err != nil {
		t.Fatal(err)
	}
	validation := json.RawMessage(`{"set_id":"candidate"}`)
	simulation := json.RawMessage(`{"set_id":"candidate","object":"admin:reports","action":"read"}`)
	before, _, err := s.policyCurrentETag(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id      string
		args    json.RawMessage
		verdict string
		value   bool
		keys    int
	}{
		{"validatePolicySet", validation, "valid", true, 3},
		{"simulatePolicySet", simulation, "allowed", true, 2},
		{"simulatePolicySet", json.RawMessage(`{"set_id":"candidate","object":"admin:reports","action":"write"}`), "allowed", false, 2},
	} {
		result, err := s.assistantRegistryRead(r, sub, tc.id, tc.args)
		if err != nil {
			t.Fatalf("%s: %v", tc.id, err)
		}
		rows := result.(assistantRegistryRows).Rows
		if len(rows) != 1 || len(rows[0]) != tc.keys || rows[0][tc.verdict] != tc.value || rows[0]["revision"] == nil {
			t.Fatalf("%s wrong projection: %v", tc.id, rows)
		}
		if tc.id == "validatePolicySet" && rows[0]["can_activate"] != false {
			t.Fatal("unexpected activation authority")
		}
	}
	for id, args := range map[string]json.RawMessage{"validatePolicySet": validation, "simulatePolicySet": simulation} {
		encoded, err := (assistantReportReader{s, r, sub}).read(id, string(args))
		if err != nil || !json.Valid([]byte(encoded)) {
			t.Fatalf("model-facing %s: %v", id, err)
		}

	}
	after, _, err := s.policyCurrentETag(r)
	if err != nil || after != before {
		t.Fatal("preview advanced policy revision")
	}
	for _, bad := range []string{`{"set_id":"candidate","object":"*","action":"read"}`, `{"set_id":"candidate","object":"admin:reports","action":"read","subject":"other"}`} {
		if _, err := s.assistantRegistryRead(r, sub, "simulatePolicySet", json.RawMessage(bad)); err != invalidToolArgs {
			t.Fatal("accepted unscoped simulation")
		}
	}
	// Wildcard candidate actions cannot confer console governance authority.
	if err := db.Create(&authzPolicyRuleRecord{PolicySetID: "candidate", Sequence: 1, PType: "p", SubjectOrRole: "basic:admin", Domain: "*", Object: "admin:policy", Action: ".*"}).Error; err != nil {
		t.Fatal(err)
	}
	decision, err := s.assistantRegistryRead(r, sub, "simulatePolicySet", json.RawMessage(`{"set_id":"candidate","object":"admin:policy","action":"activate"}`))
	if err != nil || decision.(assistantRegistryRows).Rows[0]["allowed"] != false {
		t.Fatalf("wildcard governance simulation: %v", err)
	}
	other := login("other")
	if slices.Contains(names(other), "validatePolicySet") || slices.Contains(names(other), "simulatePolicySet") {
		t.Fatal("ungranted preview advertised")
	}
	for id, args := range map[string]json.RawMessage{"validatePolicySet": validation, "simulatePolicySet": simulation} {
		if _, err := s.assistantRegistryRead(r, other, id, args); err != forbiddenTool {
			t.Fatalf("%s without policy read: %v", id, err)
		}
	}

	// An ongoing model turn may still hold the earlier authorization pin.
	r.SetBasicAuth("admin", "fixture")
	setPolicyPreviewGrants(t, s, []string{"p, basic:admin, search/dev, admin:assistant, use"})
	if _, err := s.assistantRegistryRead(r, sub, "validatePolicySet", validation); err != forbiddenTool {
		t.Fatalf("revoked policy read: %v", err)
	}
}

func setPolicyPreviewGrants(t *testing.T, s *Service, policy []string) {
	t.Helper()
	auth, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: policy}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(auth)
	s.machineGeneration.Store(&adminMachineGeneration{authorizer: auth})
}
