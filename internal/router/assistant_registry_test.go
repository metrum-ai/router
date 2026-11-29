// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"gorm.io/gorm"
)

func fullAssistantTestRegistry(t *testing.T) *AdminV1Registry {
	t.Helper()
	// Production registry composition only checks whether these stores are mounted.
	svc := &Service{usage: &usageStore{db: &gorm.DB{}}, adminKeys: &adminKeyStore{}}
	registry, err := svc.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	return registry
}

func TestAssistantRegistryCoverage(t *testing.T) {
	registry := fullAssistantTestRegistry(t)
	for _, op := range registry.Operations() {
		policy, ok := assistantOperationPolicies[op.ID]
		if !ok {
			t.Errorf("missing policy for %s", op.ID)
			continue
		}
		if strings.TrimSpace(policy.Reason) == "" {
			t.Errorf("missing reason for %s", op.ID)
		}
		switch policy.Class {
		case assistantRead:
			if (op.Method != http.MethodGet && !policyPreviewRead(op)) || op.SensitiveResponse {
				t.Errorf("unsafe read %s", op.ID)
			}
		case assistantPropose, assistantExcluded:
		default:
			t.Errorf("invalid class for %s", op.ID)
		}
		resolved, metadata, proposable := registry.assistantProposalMetadata(op.ID)
		if proposable != (policy.Class == assistantPropose) {
			t.Errorf("proposal availability for %s", op.ID)
		}
		if proposable && (resolved.ID != op.ID || resolved.Method != op.Method || resolved.Path != op.Path || resolved.SensitiveResponse != op.SensitiveResponse || metadata != policy) {
			t.Errorf("proposal metadata mismatch for %s", op.ID)
		}
		destructive := op.ID == "issueAdminKey" || op.ID == "containCaller" || policyWriteOperation(op.ID) || consoleClientOperation(op.ID)
		for _, prefix := range []string{"delete", "revoke", "rotate", "purge", "rollback", "activate"} {
			if strings.HasPrefix(op.ID, prefix) && policy.Class == assistantPropose {
				destructive = true
			}
		}
		if policy.Destructive != destructive {
			t.Errorf("destructive flag for %s = %t, want %t", op.ID, policy.Destructive, destructive)
		}
	}
	for id := range assistantOperationPolicies {
		if _, ok := registry.Lookup(id); !ok {
			t.Errorf("stale assistant policy for %s", id)
		}
	}
	if _, _, ok := registry.assistantProposalMetadata("unknown"); ok {
		t.Error("unknown operation accepted")
	}
}

func TestAssistantRegistryConfirmation(t *testing.T) {
	registry := fullAssistantTestRegistry(t)
	for _, id := range strings.Fields("containCaller deleteAdminAuditEvent deleteProject deleteProjectEnvironment deletePolicySet deleteAdminClient revokeCaller revokeAdminClientCredential rotateCaller purgeExpiredContentCaptures rollbackConfigSet rollbackPolicySet activateConfigSet activatePolicySet") {
		if _, policy, ok := registry.assistantProposalMetadata(id); !ok || !policy.Destructive {
			t.Errorf("%s requires typed confirmation", id)
		}
	}
}

func TestAllProposalOperationsHaveAConsolePath(t *testing.T) {
	t.Setenv("INVENTORY_ADMIN_HASH", configAdminTestTokenHash())
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg = strings.Replace(cfg, "    path_prefix: /admin", "    path_prefix: /admin\n    security: {enabled: true}", 1)
		cfg = strings.Replace(cfg, "    basic:", "    api_keys:\n      - {key_id: bootstrap, key_hash_env: INVENTORY_ADMIN_HASH, domain: '*', permissions: ['config:read']}\n    basic:", 1)
		cfg = strings.Replace(cfg, `subject: "basic:admin", domain: search/dev`, `subject: "basic:admin", domain: '*'`, 1)
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, *, .*"
        - "p, basic:admin, *, admin:policy, read|write|activate|rollback"
        - "p, basic:admin, *, admin:clients, list|get|review|create|update|disable|enable|delete|register|revoke"
        - "p, basic:admin, *, admin:keys, list|get|issue|rotate|revoke"
        - "g, basic:admin, security-admin, *"
  identifiers:`, 1)
	})
	r := httptest.NewRequest(http.MethodPost, "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("fixture login")
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	forms := s.assistantInputOperations(r, sub, reg)
	proposals := s.assistantRegistryProposals(r, sub, reg)
	for _, op := range reg.Operations() {
		policy := assistantOperationPolicies[op.ID]
		if policy.Class == assistantPropose && !slices.Contains(forms, op.ID) && !slices.Contains(proposals, op.ID) {
			t.Errorf("%s has no discoverable proposal or form", op.ID)
		}
		if consoleGovernanceObject(op.Object) && !op.NoSideEffect && adminOperationMutates(op) && (policy.Class != assistantPropose || !policy.Destructive) {
			t.Errorf("%s requires a typed proposal", op.ID)
		}
	}
}
