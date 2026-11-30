// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMountedResourceBodyConversation(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg += "\nusers: [{id: alice}]\nprojects: [{id: search, environments: [{id: dev}]}]\nproject_memberships: [{user_id: alice, project: search, environment: dev, role: developer}]\n"
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, admin:config, read|write|activate"
        - "p, basic:admin, *, admin:catalog, read"
        - "p, basic:admin, *, admin:shadow, write"
        - "p, basic:admin, search/dev, admin:memberships, write"
        - "p, basic:other, *, admin:shadow, write"
  identifiers:`, 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		return sub
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	other := login("other")
	if slices.Contains(s.assistantRegistryProposals(r, other, reg), "promoteConfigGroupShadow") || slices.Contains(s.assistantInputOperations(r, other, reg), "startConfigGroupShadow") {
		t.Fatal("missing secondary grant admitted")
	}
	sub := login("admin")
	_, original, err := s.assistantQuotaConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	post := func(path string, v any, want int) []byte {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		w := mountedInputDevice(t, s, "admin", "POST", path, string(raw), true)
		if w.Code != want {
			t.Fatalf("%s HTTP %d want %d %s", path, w.Code, want, w.Body)
		}
		return w.Body.Bytes()
	}
	confirm := func(p consoleWriteProposal, status int) {
		t.Helper()
		if p.ETag == "" {
			t.Fatal("missing revision")
		}
		post("apply", map[string]string{"proposal_id": p.ID, "confirmation": p.Phrase}, status)
	}
	group := map[string]string{"group": "agent-default"}
	form := func(op string, params map[string]string, fields []string, values map[string]any, status int) {
		t.Helper()
		if !slices.Contains(s.assistantInputOperations(r, sub, reg), op) {
			t.Fatal("missing operation", op)
		}
		in := assistantInputRequest{Operation: op, Params: params, Fields: fields}
		id, err := s.openAssistantInputForm(r, sub, in)
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		var out struct{ Proposal consoleWriteProposal }
		if err := json.Unmarshal(post("forms/submit", map[string]any{"form_id": id, "values": values}, 200), &out); err != nil || out.Proposal.Operation != op {
			t.Fatal(op, err)
		}
		confirm(out.Proposal, status)
	}
	fixed := func(op string, params map[string]string) {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"operation": op, "params": params})
		p, err := s.prepareRegistryProposal(r, sub, s.assistantRegistryProposals(r, sub, reg), raw)
		if err != nil {
			t.Fatal(op, err)
		}
		confirm(p, 200)
	}
	form("putProjectEnvironmentMembership", map[string]string{"project": "search", "environment": "dev"}, []string{"user_id", "role"}, map[string]any{"user_id": "alice", "role": "viewer"}, 201)
	form("addConfigGroupTarget", group, []string{"target"}, map[string]any{"target": "alpha/a-two"}, 200)
	form("bulkConfigGroupTargets", group, []string{"changes"}, map[string]any{"changes": []string{"remove alpha/a-two", "add beta/b-one"}}, 200)
	form("replaceConfigGroupTargets", group, []string{"targets"}, map[string]any{"targets": []string{"beta/b-one", "alpha/a-one"}}, 200)
	fixed("removeConfigGroupTarget", map[string]string{"group": "agent-default", "target_id": "alpha/a-one"})
	form("rollbackConfigGroup", group, []string{"set_id"}, map[string]any{"set_id": original}, 200)
	shadow := func() {
		t.Helper()
		form("startConfigGroupShadow", group, []string{"model_ref", "sample_rate", "max_requests"}, map[string]any{"model_ref": "alpha/a-two", "sample_rate": 0.01, "max_requests": 5}, 201)
	}
	// Simulate an intervening revision after the mount precondition succeeds.
	// The transactional writer must still compare the reviewed revision.
	stale := int64(0)
	assertStale := func(err error) {
		t.Helper()
		var e *ConfigAdminError
		if !errors.As(err, &e) || e.Type != "config-revision-conflict" {
			t.Fatalf("missing transactional revision conflict: %v", err)
		}
	}
	meta := AdminAuditMeta{Subject: sub.subject}
	_, err = rollbackGroupAtRevision(s.configControlPlane, "prod", "agent-default", original, "test", sub.subject, meta, &stale, time.Now())
	assertStale(err)
	_, err = startGroupShadowAtRevision(s.configControlPlane, "prod", "agent-default", ShadowStartRequest{Provider: "alpha", ModelRef: "a-two", SampleRate: 0.01, MaxRequests: 1}, sub.subject, GroupWritePolicy{}, meta, &stale, time.Now())
	assertStale(err)
	shadow()
	_, err = stopGroupShadowAtRevision(s.configControlPlane, "prod", "agent-default", sub.subject, "test", meta, &stale, time.Now())
	assertStale(err)
	_, _, err = promoteGroupShadowAtRevision(s.configControlPlane, "prod", "agent-default", sub.subject, "test", false, GroupWritePolicy{}, meta, &stale, time.Now())
	assertStale(err)
	fixed("stopConfigGroupShadow", group)
	shadow()
	fixed("promoteConfigGroupShadow", group)
	_, promoted, err := s.assistantQuotaConfig(r)
	if err != nil {
		t.Fatal(err)
	}
	form("rollbackConfigSet", map[string]string{}, []string{"set_id"}, map[string]any{"set_id": original}, 200)
	missing, err := s.prepareRegistryProposal(r, sub, s.assistantRegistryProposals(r, sub, reg), json.RawMessage(`{"operation":"activateConfigSet","params":{"set_id":"missing-draft"}}`))
	if err != nil {
		t.Fatal(err)
	}
	confirm(missing, 404)
	fixed("activateConfigSet", map[string]string{"set_id": promoted})
	_, active, err := s.assistantQuotaConfig(r)
	if err != nil || active != promoted {
		t.Fatal("activation did not restore selected set", err)
	}

}

func TestReviewedResourceBodyRejectsExtraFields(t *testing.T) {
	reg, err := AdminV1DefaultRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for id, body := range map[string]string{"addConfigGroupTarget": `{"target":{"provider":"alpha","model_ref":"a-one","validation":{}}}`, "replaceConfigGroupTargets": `{"targets":[{"provider":"alpha","model_ref":"a-one"}],"force":true}`, "promoteConfigGroupShadow": `{"force":true}`, "rollbackConfigSet": `{"set_id":"s","reason":"unreviewed"}`, "startConfigGroupShadow": `{"provider":"alpha","model_ref":"a-one","sample_rate":1,"max_requests":0}`} {
		op, _ := reg.Lookup(id)
		if _, ok := consoleWriteBody(op, json.RawMessage(body)); ok {
			t.Fatal("accepted unreviewed body", id)
		}
	}
}

func TestConsoleTargetPath(t *testing.T) {
	const template = "/admin/v1/config/groups/{group}/targets/{target_id...}"
	for _, id := range []string{"alpha/../x", "alpha//x", "alpha/x?force=true", "alpha/%2f", "alpha/a#b", "alpha/sk-secret", "alpha"} {
		if _, ok := consoleWritePath(template, map[string]string{"group": "demo", "target_id": id}); ok {
			t.Fatal("invalid target accepted")
		}
	}
	if path, ok := consoleWritePath(template, map[string]string{"group": "demo", "target_id": "provider/namespace/model"}); !ok || path != "/admin/v1/config/groups/demo/targets/provider/namespace/model" {
		t.Fatal("nested model ref")
	}
}
