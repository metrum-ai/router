// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssistantChangeManifestIsRunScoped(t *testing.T) {
	m := assistantChangeManifest{definitions: []map[string]any{assistantInputDefinition([]string{"putProvider"})}}
	call := json.RawMessage(`{"tool":"request_input","arguments":{"operation":"putProvider"}}`)
	if _, _, err := m.resolve(call); !errors.Is(err, forbiddenTool) {
		t.Fatal(err)
	}
	if _, _, err := m.resolve(json.RawMessage("{}")); err != nil {
		t.Fatal(err)
	}
	name, args, err := m.resolve(call)
	if err != nil || name != assistantInputTool || string(args) != `{"operation":"putProvider"}` {
		t.Fatal(name, string(args), err)
	}
	m.definitions = nil
	if _, _, err := m.resolve(call); !errors.Is(err, forbiddenTool) {
		t.Fatal("accepted a revoked tool")
	}
	for _, raw := range []string{`{"tool":"propose_change","arguments":{}}`, `{"tool":"console_change","arguments":{}}`, `null`, `{}{}`, `{"method":"POST"}`, `{"tool":"request_input","arguments":[]}`} {
		if _, _, err := m.resolve(json.RawMessage(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestAssistantChangeManifestRevokedGrant(t *testing.T) {
	s, _ := newMountedConsoleFixture(t)
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/agent/default/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("other", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("fixture auth")
	}
	discovered := s.consoleChangeManifest(r, sub)
	if _, _, err := discovered.resolve(json.RawMessage("{}")); err != nil || !discovered.offered[assistantInputTool] {
		t.Fatal("quota form discovery", err)
	}
	active, _, err := loadConfigAdminRuntime(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := ExportCanonicalYAML(s.configControlPlane, active.ActiveSetID)
	if err != nil {
		t.Fatal(err)
	}
	const grant = "p, basic:other, search/dev, admin:quotas, read|write"
	if strings.Count(string(raw), grant) != 1 {
		t.Fatal("missing fixture grant")
	}
	doc := strings.Replace(string(raw), grant, "p, basic:other, search/dev, admin:quotas, read", 1)
	id, err := ImportCanonicalYAML(s.configControlPlane, "prod", "read-only", []byte(doc), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateConfigSet(s.configControlPlane, "prod", id, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := s.reloadActiveConfigFromDB(); err != nil {
		t.Fatal(err)
	}
	if err := discovered.refresh(s, r, sub); err != nil {
		t.Fatal(err)
	}
	_, _, err = discovered.resolve(json.RawMessage(`{"tool":"request_input","arguments":{"operation":"updateCallerQuota","params":{"id":"alice"},"fields":["quota.day.requests"]}}`))
	if !errors.Is(err, forbiddenTool) {
		t.Fatal("quota write survived grant revocation", err)
	}
}
