// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"gorm.io/gorm"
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
	s, cfg := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		c = strings.Replace(c, "  admin_auth:", "  admin_api: {rate_limit: {write_burst: 64}}\n  admin_auth:", 1)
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
	// A second service writes policy using its own connection. The first
	// replica keeps its already-published mount authorizer throughout.
	peer, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	const set = "key-policy"
	lines := cfg.Server.AdminAuth.Authorization.Policy
	if err := peer.usage.db.Create(&authzPolicySetRecord{ID: set, Name: set, Status: authzPolicyStatusActive, Version: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := insertAuthzPolicyLines(peer.usage.db, set, lines); err != nil {
		t.Fatal(err)
	}
	durableCfg := *cfg
	durableCfg.Server.AdminAuth.Authorization.Source = "db"
	s.configSnapshot.Store(&durableCfg)
	peer.configSnapshot.Store(&durableCfg)
	update := func(fn func(*gorm.DB) error) {
		t.Helper()
		err := peer.usage.db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&policyMutationRevision{}).Where("id=?", 1).Updates(map[string]any{"active_set_id": set, "revision": gorm.Expr("revision+1")}).Error; err != nil {
				return err
			}
			return fn(tx)
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	rule := authzPolicyRuleRecord{PolicySetID: set, Sequence: len(lines) + 1, PType: "p", SubjectOrRole: "adminkey:" + id, Domain: "*", Object: "admin:policy", Action: "activate"}
	update(func(tx *gorm.DB) error { return tx.Create(&rule).Error })
	apply(blocked, blocked.Phrase, 403)
	update(func(tx *gorm.DB) error {
		return tx.Where("policy_set_id=? AND sequence=?", set, rule.Sequence).Delete(&authzPolicyRuleRecord{}).Error
	})
	revokedGrant := form("rotateAdminKey", params, "overlap", "0s")
	setActions := func(actions string) {
		update(func(tx *gorm.DB) error {
			return tx.Model(&authzPolicyRuleRecord{}).Where("policy_set_id=? AND subject_or_role=? AND object=?", set, "basic:admin", adminKeyObject).Update("action", actions).Error
		})
	}
	deniedIssue := form("issueAdminKey", nil, "expires_at", time.Now().UTC().Add(time.Hour).Format(time.RFC3339))
	setActions("list|get|revoke")
	apply(deniedIssue, deniedIssue.Phrase, 403)
	keys, err := peer.adminKeys.list(r.Context(), adminKeyListRequest{})
	if err != nil || len(keys.Keys) != 1 {
		t.Fatal("denied issue changed key inventory", err)
	}
	var rejectedIssues int64
	if err := s.usage.db.Model(&securityAccessEventRecord{}).Where("operation_id=? AND action=? AND status_code=? AND admin_subject=? AND reason_code=?", "issueAdminKey", "issue", 403, "basic:admin", "admin-forbidden").Count(&rejectedIssues).Error; err != nil || rejectedIssues != 1 {
		t.Fatalf("issue denial audit %d: %v", rejectedIssues, err)
	}
	apply(revokedGrant, revokedGrant.Phrase, 403)
	var denied int64
	if err := s.usage.db.Model(&securityAccessEventRecord{}).Where("event_type=? AND status_code=? AND operation_id=? AND action=? AND object=? AND credential_kind=? AND admin_subject=? AND path_template=? AND reason_code=? AND request_id<>''", "admin_access", 403, "rotateAdminKey", "rotate", adminKeyObject, "console", "basic:admin", "/admin/v1/admin-keys/{id}/rotate", "admin-forbidden").Count(&denied).Error; err != nil || denied != 2 {
		t.Fatalf("rotation denial audit count %d: %v", denied, err)
	}
	setActions("list|get|issue|rotate|revoke")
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
	// Publish both recovery credentials on both replicas, then revoke the
	// first on the peer. The unrefreshed catalog still contains both.
	issueRecovery := func() adminKeySecret {
		key, err := peer.adminKeys.issue(r.Context(), adminKeyIssueRequest{ExpiresAt: time.Now().UTC().Add(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	first, last := issueRecovery(), issueRecovery()
	for _, replica := range []*Service{s, peer} {
		if err := replica.reloadMachineCredentials(); err != nil {
			t.Fatal(err)
		}
		catalog := replica.machineGeneration.Load().storeKeys
		if catalog == nil || len(catalog.keys) != 2 {
			t.Fatal("replica did not publish both recovery keys")
		}
	}
	update(func(tx *gorm.DB) error {
		if err := tx.Where("policy_set_id=? AND subject=?", set, "adminkey:recovery").Delete(&authzRoleLinkRecord{}).Error; err != nil {
			return err
		}
		for i, key := range []adminKeySecret{first, last} {
			if err := tx.Create(&authzPolicyRuleRecord{PolicySetID: set, Sequence: 100 + i, PType: "p", SubjectOrRole: key.Subject, Domain: "*", Object: "admin:policy", Action: "write|activate"}).Error; err != nil {
				return err
			}
			if err := tx.Create(&authzRoleLinkRecord{PolicySetID: set, Sequence: 200 + i, Subject: key.Subject, Domain: "*", Role: "security-admin"}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	raw, _ = json.Marshal(map[string]any{"operation": "revokeAdminKey", "params": map[string]string{"id": last.ID}})
	lastProposal, err := s.prepareRegistryProposal(r, sub, s.assistantRegistryProposals(r, sub, reg), raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := peer.adminKeys.revoke(r.Context(), first.ID); err != nil {
		t.Fatal(err)
	}
	apply(lastProposal, lastProposal.Phrase, 409)
	remaining, err := peer.adminKeys.get(r.Context(), last.ID)
	if err != nil || remaining.Status != "active" || remaining.Revision != 1 {
		t.Fatal("last recovery key changed", err)
	}
	if err := s.usage.db.Model(&securityAccessEventRecord{}).Where("operation_id=? AND admin_subject=? AND status_code=? AND reason_code=?", "revokeAdminKey", "basic:admin", 409, "last-policy-administrator").Count(&denied).Error; err != nil || denied != 1 {
		t.Fatalf("last administrator denial audit %d: %v", denied, err)
	}

}
