// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestEveryAdminOperationHasAChatPath(t *testing.T) {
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
	turn, _ := s.newConsoleProposalTurn(r, sub)
	if turn == nil {
		t.Fatal("write tools are disabled in the inventory fixture")
	}
	reader := assistantReportReader{service: s, request: r, subject: sub}
	readTools := map[string]bool{}
	for _, def := range reader.definitions() {
		spec := def.(map[string]any)["function"].(map[string]any)
		readTools[spec["name"].(string)] = true
	}
	for _, op := range reg.Operations() {
		if op.ID == "containCallerWebhook" {
			continue
		} // Signed machine callback. Operators use containCaller.
		policy, classified := assistantOperationPolicies[op.ID]
		if !classified {
			t.Errorf("%s: no chat classification", op.ID)
			continue
		}
		if slices.Contains(turn.inputOps, op.ID) || slices.Contains(turn.registryOps, op.ID) {
			continue
		}
		if policy.Class == assistantRead {
			if op.ID == "getCallerQuota" && turn.tools[op.ID] {
				continue
			}
			if readTools[op.ID] {
				continue
			}
		}
		t.Errorf("%s: no discoverable chat path (registry classification %s)", op.ID, policy.Class)
	}
}
