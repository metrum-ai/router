// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMountedConsoleClientLifecycle(t *testing.T) {
	t.Setenv("CLIENT_GUARD_HASH", configAdminTestTokenHash())
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg = strings.Replace(cfg, "    basic:", "    api_keys:\n      - {key_id: bootstrap, key_hash_env: CLIENT_GUARD_HASH, domain: '*', permissions: ['config:read']}\n      - {key_id: elevated, key_hash_env: CLIENT_GUARD_HASH, domain: '*', permissions: ['config:read']}\n      - {key_id: worker, key_hash_env: CLIENT_GUARD_HASH, domain: '*', permissions: ['config:read']}\n    basic:", 1)
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, admin:clients, get|create|update|disable|enable|delete|register|revoke"
        - "g, basic:admin, `+securityAdministratorRole+`, *"
        - "p, basic:admin, *, admin:policy, write|activate"
        - "p, basic:admin, *, admin:policy, roll.*"
        - "p, basic:objectpattern, *, *, rollback"
        - "p, adminkey:machineoperator, *, *, rollback"
        - "p, adminkey:elevated, *, admin:policy, rollback"
        - "p, basic:nomembership, *, admin:clients, get|delete"
        - "p, basic:nomembership, *, admin:policy, write"
        - "p, basic:nopolicy, *, admin:clients, get|delete"
        - "g, basic:nopolicy, security-admin, *"
        - "p, basic:wildcard, *, admin:clients, .*"
        - "p, basic:wildcard, *, admin:policy, write"
        - "g, basic:wildcard, security-admin, *"
        - "p, adminkey:bootstrap, *, admin:policy, write|activate"
        - "g, adminkey:bootstrap, `+securityAdministratorRole+`, *"
  identifiers:`, 1)
	})
	for _, subject := range []string{"basic:nomembership", "basic:nopolicy", "basic:wildcard"} {
		if consoleClientGrants(s.currentAuthorizer(), subject, "delete") {
			t.Fatalf("accepted incomplete grants for %s", subject)
		}
	}
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("login")
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	r.SetBasicAuth("other", "fixture")
	limited, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok || slices.Contains(s.assistantRegistryProposals(r, limited, reg), "deleteAdminClient") || slices.Contains(s.assistantInputOperations(r, limited, reg), "createAdminClient") {
		t.Fatal("unexpected discovery for unprivileged user")
	}
	r.SetBasicAuth("admin", "fixture")
	params := map[string]string{"client": "build-agent"}
	formValues := func(op string, values map[string]string) consoleWriteProposal {
		t.Helper()
		if !slices.Contains(s.assistantInputOperations(r, sub, reg), op) {
			t.Fatalf("%s missing from request_input", op)
		}
		in := assistantInputRequest{Operation: op, Params: params}
		for field := range values {
			in.Fields = append(in.Fields, field)
		}
		id, err := s.openAssistantInputForm(r, sub, in)
		if err != nil {
			t.Fatalf("%s form: %v", op, err)
		}
		req, _ := json.Marshal(map[string]any{"form_id": id, "values": values})
		w := mountedInputDevice(t, s, "admin", "POST", "forms/submit", string(req), true)
		var result struct{ Proposal consoleWriteProposal }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Proposal.ETag == "" {
			t.Fatalf("%s submit status %d", op, w.Code)
		}
		return result.Proposal
	}
	form := func(op, name string) consoleWriteProposal {
		values := map[string]string{"name": name}
		if op == "createAdminClient" {
			values["id"] = params["client"]
		}
		return formValues(op, values)
	}
	proposal := func(op string, params map[string]string) consoleWriteProposal {
		t.Helper()
		ids := s.assistantRegistryProposals(r, sub, reg)
		args, _ := json.Marshal(map[string]any{"operation": op, "params": params})
		p, err := s.prepareRegistryProposal(r, sub, ids, args)
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
		return p
	}
	checkedPhrase := map[string]bool{}
	apply := func(p consoleWriteProposal, status int) {
		t.Helper()
		if status != 400 && (!p.Destructive || p.Phrase != p.Method+" "+p.Path) {
			t.Fatalf("%s lacks a typed phrase", p.Operation)
		}
		if status < 300 && !checkedPhrase[p.Operation] {
			missing, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": ""})
			if w := mountedInputDevice(t, s, "admin", "POST", "apply", string(missing), true); w.Code != 400 {
				t.Fatalf("%s without typed confirmation returned %d", p.Operation, w.Code)
			}
			checkedPhrase[p.Operation] = true
		}
		req, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": p.Phrase})
		w := mountedInputDevice(t, s, "admin", "POST", "apply", string(req), true)
		if w.Code != status {
			t.Fatalf("%s apply status %d, want %d", p.Operation, w.Code, status)
		}
		if status < 300 && strings.TrimSpace(w.Body.String()) != `{"status":"applied"}` {
			t.Fatal("unexpected client receipt")
		}
	}
	if _, err := s.openAssistantInputForm(r, sub, assistantInputRequest{Operation: "createAdminClient", Params: params, Fields: []string{"id", "name"}, Suggestions: map[string]json.RawMessage{"name": json.RawMessage(`"model value"`)}}); err == nil {
		t.Fatal("accepted model-supplied client name")
	}
	if _, err := s.proposeConsoleWrite(r, sub, "createAdminClient", params, json.RawMessage(`{"id":"build-agent","name":"model value"}`)); err == nil {
		t.Fatal("created proposal without operator input")
	}
	if slices.Contains(s.assistantRegistryProposals(r, sub, reg), "registerAdminClientCredential") {
		t.Fatal("registration exposed")
	}
	first := form("createAdminClient", "Build agent")
	other := form("createAdminClient", "Other")
	snap := s.configSnapshot.Load()
	off := *snap
	off.Server.AdminReports.Assistant.AllowConsoleWrites = false
	s.configSnapshot.Store(&off)
	if len(s.assistantRegistryProposals(r, sub, reg)) != 0 || len(s.assistantInputOperations(r, sub, reg)) != 0 {
		t.Fatal("master switch exposed writes")
	}
	apply(first, 403)
	s.configSnapshot.Store(snap)
	apply(first, 201)
	// A process can die after canonical commit but before saving the approval receipt.
	if err := s.usage.db.Model(&consoleApproval{}).Where("id = ?", first.ID).Updates(map[string]any{"state": "applying", "status": 0}).Error; err != nil {
		t.Fatal(err)
	}
	apply(first, 201)
	apply(other, 412)
	rename := form("updateAdminClient", "Renamed")
	obsolete := form("updateAdminClient", "Obsolete")
	apply(rename, 200)
	apply(obsolete, 412)
	disable := proposal("disableAdminClient", params)
	registration := formValues("registerAdminClientCredential", map[string]string{"kind": "adminkey", "id": "worker", "expires_at": time.Now().UTC().Add(90 * 24 * time.Hour).Format(time.RFC3339)})
	elevated := formValues("registerAdminClientCredential", map[string]string{"kind": "adminkey", "id": "elevated", "expires_at": time.Now().UTC().Add(24 * time.Hour).Format(time.RFC3339)})
	if !s.currentAuthorizer().permits(sub.subject, AdminGlobalDomain, "admin:policy", "rollback") {
		t.Fatal("fixture must cover rollback through a regex")
	}
	candidate := &adminClientCredential{ID: "elevated", Kind: "adminkey", Identity: "elevated", Subject: "adminkey:elevated"}
	for _, actor := range []Principal{{Kind: "console", Subject: "basic:objectpattern"}, {Kind: "adminkey", Subject: "adminkey:machineoperator"}} {
		if !s.currentAuthorizer().permits(actor.Subject, AdminGlobalDomain, "admin:policy", "rollback") {
			t.Fatal("fixture requires a matching wildcard object")
		}
		err := s.adminClientActorCoversClientPermissions(WithPrincipal(r.Context(), actor), actor.Subject, params["client"], candidate)
		if actor.Kind == "console" && !errors.Is(err, ErrAdminForbidden) || actor.Kind == "adminkey" && err != nil {
			t.Fatalf("unexpected delegation decision for %s: %v", actor.Kind, err)
		}
	}
	apply(elevated, 403)
	apply(registration, 201)
	apply(disable, 412)
	revoke := formValues("revokeAdminClientCredential", map[string]string{"id": "worker"})
	wrong := revoke
	wrong.Phrase = ""
	apply(wrong, 400)
	apply(revoke, 200)
	apply(proposal("disableAdminClient", params), 200)
	apply(proposal("enableAdminClient", params), 200)
	apply(proposal("deleteAdminClient", params), 200)
	c, err := s.adminClients.get(context.Background(), params["client"])
	if err != nil || c.Status != "deleted" || c.Name != "Renamed" || len(c.Credentials) != 1 || c.Credentials[0].Status != "revoked" {
		t.Fatal("incorrect final client state")
	}
	var actions []string
	err = s.adminClients.db.Table(adminCredentialEventsTable).Where("client_id = ? AND actor = ? AND kind = ?", params["client"], "basic:admin", "console").Order("lifecycle").Pluck("lifecycle", &actions).Error
	if err != nil || !slices.Equal(actions, []string{"active", "created", "credential_registered", "credential_revoked", "deleted", "disabled", "updated"}) {
		t.Fatalf("console lifecycle events %v, error %v", actions, err)
	}
	// The same console operation must preserve the last working policy administrator.
	protected := map[string]string{"client": "bootstrap-agent"}
	if err := s.adminClients.create(context.Background(), adminClient{ID: protected["client"], Name: "Bootstrap"}); err != nil {
		t.Fatal(err)
	}
	if err := s.adminClients.registerCredential(context.Background(), protected["client"], adminClientCredential{ID: "bootstrap", Kind: "adminkey", Identity: "bootstrap", Subject: "adminkey:bootstrap", ExpiresAt: time.Now().UTC().Add(90 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	apply(proposal("disableAdminClient", protected), 409)
	kept, err := s.adminClients.get(context.Background(), protected["client"])
	if err != nil || kept.Status != "active" || len(kept.Credentials) != 1 || kept.Credentials[0].Status != "active" {
		t.Fatal("denied change affected protected client")
	}

}

func TestConsoleClientRegistrationRequiresTrustedDescriptor(t *testing.T) {
	inventory := []Principal{{Kind: "adminkey", CredentialID: "worker", Subject: "adminkey:worker"}}
	expiry := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	for _, values := range []map[string]any{
		{"id": "unknown", "kind": "adminkey", "expires_at": expiry},
		{"id": "worker", "kind": "mtls", "expires_at": expiry},
		{"id": "worker", "kind": "adminkey", "expires_at": "2000-01-01T00:00:00Z"},
	} {
		if _, ok := resolveClientRegistration(inventory, values); ok {
			t.Fatal("accepted an invalid registration")
		}
	}
	values := map[string]any{"id": "worker", "kind": "adminkey", "expires_at": expiry}
	inventory = append(inventory, Principal{Kind: "adminkey", CredentialID: "worker", Subject: "adminkey:other"})
	if _, ok := resolveClientRegistration(inventory, values); ok {
		t.Fatal("accepted ambiguous trusted descriptor")
	}
}
