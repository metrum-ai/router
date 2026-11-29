// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestMountedPolicyGovernanceConversation(t *testing.T) {
	t.Chdir(t.TempDir())
	key, err := GenerateAdminAPIKey("recovery", nil, callerTokenHashMinIterations)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECOVERY_KEY_HASH", key.TokenHash)
	s, _ := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		// This scenario confirms more operations than the default ten-write burst.
		c = strings.Replace(c, "  admin_auth:", "  admin_api: {rate_limit: {write_burst: 64}}\n  admin_auth:", 1)
		c = strings.Replace(c, "    basic:", `    api_keys:
      - {key_id: recovery, key_hash_env: RECOVERY_KEY_HASH, domain: "*", permissions: ["config:read"]}
    basic:`, 1)
		return strings.Replace(c, "  identifiers:", `        - "p, adminkey:recovery, *, admin:policy, read|write|activate"
        - "g, adminkey:recovery, security-admin, *"
        - "g, basic:admin, security-admin, *"
        - "p, basic:admin, *, admin:policy, write|activate|rollback"
        - "p, basic:admin, *, admin:reports, read"
        - "p, basic:other, *, admin:policy, write|activate|rollback"
        - "g, basic:elsewhere, security-admin, *"
        - "p, basic:elsewhere, *, *, .*"
  identifiers:`, 1)
	})
	if err := s.usage.db.FirstOrCreate(&policyMutationRevision{ID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("sign in", user)
		}
		return sub
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"other", "elsewhere"} {
		sub := login(user)
		if slices.Contains(s.assistantInputOperations(r, sub, reg), "createPolicySet") || slices.Contains(s.assistantRegistryProposals(r, sub, reg), "activatePolicySet") {
			t.Fatal("unauthorized governance", user)
		}
	}
	sub := login("admin")
	forms := s.assistantInputOperations(r, sub, reg)
	fixed := s.assistantRegistryProposals(r, sub, reg)
	if slices.Contains(fixed, "simulatePolicySet") || slices.Contains(forms, "simulatePolicySet") {
		t.Fatal("simulation exposed as write")
	}
	prepare := func(id string, params map[string]string, values map[string]any) consoleWriteProposal {
		t.Helper()
		if values == nil {
			raw, _ := json.Marshal(map[string]any{"operation": id, "params": params})
			p, err := s.prepareRegistryProposal(r, sub, fixed, raw)
			if err != nil {
				t.Fatal(id, err)
			}
			return p
		}
		if !slices.Contains(forms, id) {
			t.Fatal("missing form", id)
		}
		form, err := s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: id, Params: params, Fields: slices.Sorted(maps.Keys(values))})
		if err != nil {
			t.Fatal(id, err)
		}
		b, _ := json.Marshal(map[string]any{"form_id": form, "values": values})
		w := mountedInputDevice(t, s, "admin", "POST", "forms/submit", string(b), true)
		var out struct{ Proposal consoleWriteProposal }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Proposal.Operation != id {
			t.Fatalf("%s submit %d %s", id, w.Code, w.Body)
		}
		return out.Proposal
	}
	apply := func(p consoleWriteProposal, phrase string, want int) {
		t.Helper()
		if !p.Destructive || p.Phrase != p.Method+" "+p.Path || p.ETag == "" {
			t.Fatal("untyped policy proposal", p.Operation)
		}
		b, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": phrase})
		w := mountedInputDevice(t, s, "admin", "POST", "apply", string(b), true)
		if w.Code != want {
			t.Fatalf("%s apply %d want %d %s", p.Operation, w.Code, want, w.Body)
		}
	}
	params := map[string]string{"set_id": "draft"}
	base := map[string]any{"rules.0.subject_or_role": "adminkey:recovery", "rules.0.domain": "*", "rules.0.object": "admin:policy", "rules.0.action": "read|write|activate", "role_memberships.0.subject": "adminkey:recovery", "role_memberships.0.role": "security-admin", "role_memberships.0.domain": "*"}
	create := func(id string, version int) consoleWriteProposal {
		values := maps.Clone(base)
		values["id"], values["name"], values["version"] = id, "candidate", version
		return prepare("createPolicySet", map[string]string{}, values)
	}
	p := create("draft", 1)
	stale := create("stale", 2)
	if p.ETag != AdminETagForRevision(0) {
		t.Fatal("wrong policy revision", p.ETag)
	}
	apply(p, "", 400)
	apply(p, p.Phrase, 201)
	// A replica may stop after the canonical commit but before recording the
	// approval outcome. Re-enter the mount with the original replay key.
	if err := s.usage.db.Model(&consoleApproval{}).Where("id = ?", p.ID).Updates(map[string]any{"state": "applying", "status": 0}).Error; err != nil {
		t.Fatal(err)
	}
	apply(p, p.Phrase, 201)
	apply(stale, stale.Phrase, 412)
	run := func(id string, params map[string]string, values map[string]any, status int) {
		t.Helper()
		p := prepare(id, params, values)
		apply(p, p.Phrase, status)
	}
	run("replacePolicySet", params, base, 200)
	record := func(kind string) map[string]string {
		t.Helper()
		view, err := s.usage.getPolicyResource("draft")
		if err != nil {
			t.Fatal(err)
		}
		var id uint
		if kind == "rule" {
			id = view.Rules[len(view.Rules)-1].ID
		} else {
			id = view.Memberships[len(view.Memberships)-1].ID
		}
		return map[string]string{"set_id": "draft", "record_id": strconv.FormatUint(uint64(id), 10)}
	}
	rule := map[string]any{"subject_or_role": "team-reader", "domain": "search/dev", "object": "admin:reports", "action": "read"}
	run("createPolicyRule", params, rule, 201)
	rule["domain"] = "search/prod"
	run("replacePolicyRule", record("rule"), rule, 200)
	member := map[string]any{"subject": "observer", "role": "team-reader", "domain": "search/prod"}
	run("createPolicyRoleMembership", params, member, 201)
	member["subject"] = "observer2"
	run("replacePolicyRoleMembership", record("membership"), member, 200)
	run("deletePolicyRoleMembership", record("membership"), nil, 200)
	run("deletePolicyRule", record("rule"), nil, 200)
	for version, id := range []string{"second", "third"} {
		p := create(id, version+2)
		apply(p, p.Phrase, 201)
	}
	run("deletePolicySet", map[string]string{"set_id": "third"}, nil, 200)
	run("activatePolicySet", params, nil, 200)
	run("activatePolicySet", map[string]string{"set_id": "second"}, nil, 200)
	run("rollbackPolicySet", params, nil, 200)
	var rev policyMutationRevision
	if err := s.usage.db.First(&rev, 1).Error; err != nil || rev.Revision != 14 || rev.ActiveSetID == "draft" || rev.ActiveSetID == "second" {
		t.Fatalf("policy runtime %s %v", fmt.Sprint(rev), err)
	}
	var audits []adminPolicyAuditRow
	if err := s.usage.db.Table(usageAdminAuditTable).Where("object = ? AND outcome = ?", "admin:policy", "committed").Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if len(audits) != 14 {
		t.Fatalf("committed policy audits %d, want 14", len(audits))
	}
	for _, row := range audits {
		if row.PrincipalSubject != "basic:admin" || row.PrincipalKind != "console" || row.RequestID == "" {
			t.Fatalf("unexpected audit identity %s %s for %s", row.PrincipalSubject, row.PrincipalKind, row.OperationID)
		}
	}
}

func TestPolicySetFormRejectsIncompleteAndUnboundedRows(t *testing.T) {
	reg := fullAssistantTestRegistry(t)
	op, ok := reg.Lookup("replacePolicySet")
	if !ok {
		t.Fatal("missing policy set operation")
	}
	for _, names := range [][]string{
		{"rules"}, {"rules.0.action"}, {"rules.-1.subject_or_role"}, {"rules.16.subject_or_role"},
		{"role_memberships.1.subject", "role_memberships.1.role", "role_memberships.1.domain"},
		{"rules.0.subject_or_role", "rules.0.domain", "rules.0.object", "rules.0.action", "rules.0.effect"},
	} {
		if _, err := policyInputSchema(op, names, nil); err == nil {
			t.Fatalf("accepted invalid row fields %v", names)
		}
	}
	for _, raw := range []string{
		`{"rules":[],"role_memberships":[]}`,
		`{"rules":[{"subject_or_role":"viewer","domain":"search/*","object":"admin:reports","action":"read"}]}`,
		`{"rules":[{"subject_or_role":"viewer","domain":"*","object":"admin:reports","action":"read","force":true}]}`,
	} {
		if _, ok := canonicalPolicyBody(op, json.RawMessage(raw)); ok {
			t.Fatal("accepted invalid body")
		}
	}
}
