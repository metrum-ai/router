// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConsoleGovernanceExplicitActions(t *testing.T) {
	s := mutationGuardService(t, []string{
		"p, reviewers, *, admin:policy, read|validate",
		"p, reviewers, *, admin:clients, list|get",
		"p, reviewers, *, *, .*",
		"p, reviewers, *, admin:policy, .*",
		"p, reviewers, *, admin:clients, .*",
		"g, operator, reviewers, *",
	})
	for _, source := range []string{"basic", "oidc_session"} {
		sub := adminAuthSubject{source: source, subject: "operator", domain: "search/dev"}
		r := httptest.NewRequest("GET", "/admin/", nil)
		for _, tc := range []struct {
			object, action string
			allowed        bool
		}{
			{"admin:policy", "read", true}, {"admin:policy", "write", false}, {"admin:policy", "activate", false},
			{"admin:clients", "get", true}, {"admin:clients", "list", true}, {"admin:clients", "review", false}, {"admin:clients", "update", false},
		} {
			_, _, denied := s.reportsAuthorize(r, sub, tc.object, tc.action, true)
			if denied == tc.allowed {
				t.Errorf("%s %s/%s: denied=%t", source, tc.object, tc.action, denied)
			}
		}
	}
}

func TestConsoleGovernanceMountedPolicyAuditAndGuards(t *testing.T) {
	key, err := GenerateAdminAPIKey("recovery", nil, callerTokenHashMinIterations)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_GOVERNANCE_RECOVERY_HASH", key.TokenHash)
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg = strings.Replace(cfg, "    authorization:", `    api_keys:
      - {key_id: recovery, key_hash_env: TEST_GOVERNANCE_RECOVERY_HASH, domain: '*', permissions: ['config:read']}
    authorization:`, 1)
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, admin:policy, read|write"
        - "g, basic:admin, security-admin, *"
        - "p, basic:other, *, *, .*"
        - "p, adminkey:recovery, *, admin:policy, write|activate"
        - "g, adminkey:recovery, security-admin, *"
  identifiers:`, 1)
	})
	db := s.usage.db
	if err := db.FirstOrCreate(&policyMutationRevision{ID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	login := httptest.NewRequest("GET", "http://localhost/admin/", nil)
	login.RemoteAddr = "127.0.0.1:1234"
	login.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), login)
	if !ok {
		t.Fatal("login")
	}
	owner, ok := s.consoleBinding(login, sub)
	if !ok {
		t.Fatal("binding")
	}
	actor := Principal{Kind: "console", Subject: owner.subject, Issuer: owner.source, CredentialID: owner.credential, consoleDomain: owner.domain}
	create := func(id string, recovery bool, extra []policyRuleInput, rev string, want int, code string) {
		t.Helper()
		doc := policySetCreateRequest{ID: id, Name: id, Version: 1, Rules: []policyRuleInput{{SubjectOrRole: "adminkey:recovery", Domain: "*", Object: "admin:policy", Action: "write|activate"}}}
		if recovery {
			doc.RoleMemberships = []policyMembershipInput{{Subject: "adminkey:recovery", Role: "security-admin", Domain: "*"}}
		}
		doc.Rules = append(doc.Rules, extra...)
		body, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		const path = "/admin/v1/policy-sets"
		ctx := context.WithValue(login.Context(), consoleDispatchKey{}, consoleDispatch{s, actor, "POST", path, AdminGlobalDomain})
		r := httptest.NewRequest("POST", path, strings.NewReader(string(body))).WithContext(ctx)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("If-Match", rev)
		r.Header.Set("Idempotency-Key", id)
		w := httptest.NewRecorder()
		s.consoleWrites.mux.ServeHTTP(w, r)
		if w.Code != want || !strings.Contains(w.Body.String(), code) {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
	}
	create("approved", true, nil, `"rev-0"`, 201, "")
	create("above-ceiling", true, []policyRuleInput{{SubjectOrRole: "reviewer", Domain: "search/dev", Object: "admin:clients", Action: "get"}}, `"rev-1"`, 403, "privilege-escalation")
	create("missing-recovery", false, nil, `"rev-1"`, 409, "last-policy-admin")
	current := s.configSnapshot.Load()
	disabled := *current
	disabled.Server.AdminReports.Assistant.AllowConsoleWrites = false
	s.configSnapshot.Store(&disabled)
	defer s.configSnapshot.Store(current)
	create("disabled", true, nil, `"rev-1"`, 401, "")
	// The switch gates writes; authorized governance reads remain available.
	if _, err := s.assistantRegistryRead(login, sub, "listPolicySets", json.RawMessage("{}")); err != nil {
		t.Fatalf("authorized policy read: %v", err)
	}
	otherLogin := login.Clone(login.Context())
	otherLogin.SetBasicAuth("other", "fixture")
	other, ok := s.authenticateAdminSubject(httptest.NewRecorder(), otherLogin)
	if !ok {
		t.Fatal("second login")
	}
	if _, err := s.assistantRegistryRead(otherLogin, other, "listPolicySets", json.RawMessage("{}")); !errors.Is(err, forbiddenTool) {
		t.Fatalf("wildcard-only policy read: %v", err)
	}
	if _, err := s.assistantKeyRead(otherLogin, other, "listAdminClients", json.RawMessage("{}")); !errors.Is(err, forbiddenTool) {
		t.Fatalf("wildcard-only client read: %v", err)
	}
	var revision policyMutationRevision
	if err := db.First(&revision, 1).Error; err != nil || revision.Revision != 1 {
		t.Fatalf("revision=%d err=%v", revision.Revision, err)
	}
	var rows []adminPolicyAuditRow
	if err := db.Table(usageAdminAuditTable).Where("operation_id = ?", "createPolicySet").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].PrincipalKind != "console" || rows[0].PrincipalSubject != actor.Subject || rows[0].CredentialID != actor.CredentialID || rows[0].ConfigSetID != "approved" || rows[0].ConfigRevision != 1 {
		t.Fatalf("unexpected policy mutation audit: %+v", rows)
	}
}

// A structural delegation proof must be no broader than the actor's effective
// governance authority. Compare the two predicates without creating a policy.
func TestConsoleGovernanceCeilingUsesEffectiveGrant(t *testing.T) {
	for _, tc := range []struct {
		name, grant string
		allowed     bool
	}{
		{"literal", "p, reviewers, *, admin:clients, list|get", true},
		{"object wildcard", "p, reviewers, *, *, get", false},
		{"action regex", "p, reviewers, *, admin:clients, .*", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := mutationGuardService(t, []string{tc.grant, "g, operator, reviewers, *"})
			actor := Principal{Kind: "console", Subject: "operator"}
			snapshot := view.currentAuthorizer()
			policies, err := snapshot.enforcer.GetPolicy()
			if err != nil {
				t.Fatal(err)
			}
			subject := authorizationSubject{subject: actor.Subject, domain: AdminGlobalDomain, source: actor.Kind}
			direct := snapshot.enforceConsoleGovernance(subject, adminClientsObject, "get")
			ceiling := guardCeilingCheck(context.Background(), actor, view, policies, AdminGlobalDomain, adminClientsObject, "get") == nil
			if err := guardCeilingCheck(context.Background(), actor, view, policies, AdminGlobalDomain, "*", "get"); !errors.Is(err, ErrPrivilegeEscalation) {
				t.Fatal("console actor delegated an object wildcard")
			}
			if direct != tc.allowed || ceiling != direct {
				t.Errorf("effective grant=%t, delegation ceiling=%t, want both %t", direct, ceiling, tc.allowed)
			}
		})
	}
}
