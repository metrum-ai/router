// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMountedAssistantAdminKeys(t *testing.T) {
	t.Chdir(t.TempDir())
	recovery, err := GenerateAdminAPIKey("recovery", nil, callerTokenHashMinIterations)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECOVERY_KEY_HASH", recovery.TokenHash)
	s, _ := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		c = strings.Replace(c, "    basic:", `    api_keys:
      - {key_id: recovery,key_hash_env: RECOVERY_KEY_HASH,domain: "*",permissions: ["config:read"]}
    basic:`, 1)
		return strings.Replace(c, "  identifiers:", `        - "g, adminkey:recovery, security-admin, *"
        - "p, adminkey:recovery, *, admin:policy, write|activate"
        - "p, basic:admin, *, admin:keys, list|get|issue|rotate|revoke"
        - "p, basic:other, *, *, .*"
  identifiers:`, 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("fixture login")
		}
		return sub
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	other := login("other")
	if slices.Contains(s.assistantInputOperations(r, other, reg), "issueAdminKey") || slices.Contains(s.assistantRegistryProposals(r, other, reg), "revokeAdminKey") {
		t.Fatal("wildcard grant exposed writes")
	}
	if _, err := s.assistantRegistryRead(r, other, "listAdminKeys", json.RawMessage("{}")); err == nil {
		t.Fatal("wildcard grant exposed keys")
	}
	sub := login("admin")
	form := func(op string, params map[string]string, field, value string) consoleWriteProposal {
		t.Helper()
		id, err := s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: op, Params: params, Fields: []string{field}})
		if err != nil {
			t.Fatal(op, err)
		}
		body, _ := json.Marshal(map[string]any{"form_id": id, "values": map[string]string{field: value}})
		w := mountedInputDevice(t, s, "admin", "POST", "forms/submit", string(body), true)
		var out struct{ Proposal consoleWriteProposal }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Proposal.Operation != op || !out.Proposal.Destructive {
			t.Fatalf("%s submit %d", op, w.Code)
		}
		return out.Proposal
	}
	apply := func(p consoleWriteProposal, phrase string, want int) []byte {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": phrase})
		w := mountedInputDevice(t, s, "admin", "POST", "apply", string(body), true)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s apply %d want %d", p.Operation, w.Code, want)
		}
		return w.Body.Bytes()
	}
	secret := func(p consoleWriteProposal) (string, string) {
		t.Helper()
		var out struct{ ID, Token string }
		if json.Unmarshal(apply(p, p.Phrase, 201), &out) != nil || out.ID == "" || !strings.HasPrefix(out.Token, adminAPIKeyPrefix) {
			t.Fatal("missing one-time credential")
		}
		if len(apply(p, p.Phrase, 201)) != 0 {
			t.Fatal("replayed secret")
		}
		return out.ID, out.Token
	}
	p := form("issueAdminKey", map[string]string{}, "expires_at", time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	apply(p, "", 400)
	staleIssue := form("issueAdminKey", map[string]string{}, "expires_at", time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	id, token := secret(p)
	if err := s.configControlPlane.Exec("UPDATE router_config_runtime SET config_revision=config_revision+1 WHERE runtime_scope=?", "prod").Error; err != nil {
		t.Fatal(err)
	}
	apply(staleIssue, staleIssue.Phrase, 412)
	params := map[string]string{"id": id}
	read := func(op, args string) {
		t.Helper()
		result, err := s.assistantRegistryRead(r, sub, op, json.RawMessage(args))
		if err != nil {
			t.Fatal(op, err)
		}
		b, _ := json.Marshal(result)
		if !bytes.Contains(b, []byte(id)) || bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte("verifier")) {
			t.Fatal("invalid metadata projection", op)
		}
	}
	read("listAdminKeys", "{}")
	read("getAdminKey", `{"id":"`+id+`"}`)
	blocked := form("rotateAdminKey", params, "overlap", "0s")
	auth := s.currentAuthorizer()
	if _, err := auth.enforcer.AddPolicy("adminkey:"+id, "*", "admin:policy", "activate"); err != nil {
		t.Fatal(err)
	}
	apply(blocked, blocked.Phrase, 403)
	if _, err := auth.enforcer.RemovePolicy("adminkey:"+id, "*", "admin:policy", "activate"); err != nil {
		t.Fatal(err)
	}
	rotate := form("rotateAdminKey", params, "overlap", "0s")
	stale := form("rotateAdminKey", params, "overlap", "0s")
	_, next := secret(rotate)
	if next == token {
		t.Fatal("rotation did not replace credential")
	}
	apply(stale, stale.Phrase, 412)
	raw, _ := json.Marshal(map[string]any{"operation": "revokeAdminKey", "params": params})
	revoke, err := s.prepareRegistryProposal(r, sub, s.assistantRegistryProposals(r, sub, reg), raw)
	if err != nil || !revoke.Destructive {
		t.Fatal("missing revoke", err)
	}
	apply(revoke, revoke.Phrase, 200)
	key, err := s.adminKeys.get(r.Context(), id)
	if err != nil || key.Status != "revoked" || key.Revision != 3 {
		t.Fatal("unexpected key lifecycle", err)
	}
	var approvals []consoleApproval
	if err := s.usage.db.Find(&approvals).Error; err != nil {
		t.Fatal(err)
	}
	rawApprovals, _ := json.Marshal(approvals)
	if bytes.Contains(rawApprovals, []byte(token)) || bytes.Contains(rawApprovals, []byte(next)) {
		t.Fatal("one-time credential persisted in approval")
	}
	var count int64
	if err := s.configControlPlane.Table(adminCredentialEventsTable).Where("kind=? AND actor=? AND credential_id=? AND lifecycle IN ?", "console", "basic:admin", id, []string{"issue", "rotate", "revoke"}).Count(&count).Error; err != nil || count != 3 {
		t.Fatal("console lifecycle audit", count, err)
	}
}
