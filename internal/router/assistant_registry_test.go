// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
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
		destructive := op.ID == "containCaller" || policyWriteOperation(op.ID)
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
