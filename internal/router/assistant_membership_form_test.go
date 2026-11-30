// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMountedEnvironmentMembershipForm(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg += "\nusers: [{id: alice}, {id: bob}]\nprojects: [{id: search, environments: [{id: dev}, {id: prod}]}]\nproject_memberships: [{user_id: alice, project: search, environment: dev, role: developer}]\n"
		return strings.Replace(cfg, "  identifiers:", "        - \"p, basic:admin, search/dev, admin:memberships, write\"\n  identifiers:", 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		t.Helper()
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login", user)
		}
		return sub
	}
	params := map[string]string{"project": "search", "environment": "dev"}
	form := assistantInputRequest{Operation: "putProjectEnvironmentMembership", Params: params, Fields: []string{"user_id", "role"}}
	if _, err := s.openAssistantInputForm(r, login("other"), form); err == nil {
		t.Fatal("missing grant accepted")
	}
	admin := login("admin")
	params["environment"] = "prod"
	if _, err := s.openAssistantInputForm(r, admin, form); err == nil {
		t.Fatal("foreign environment accepted")
	}
	params["environment"] = "dev"
	id, err := s.openAssistantInputForm(r, admin, form)
	if err != nil {
		t.Fatal("open form", err)
	}
	post := func(endpoint, body string, want int) []byte {
		t.Helper()
		w := mountedInputDevice(t, s, "admin", "POST", endpoint, body, true)
		if w.Code != want {
			t.Fatalf("%s: received %d, expected %d: %s", endpoint, w.Code, want, w.Body)
		}
		return w.Body.Bytes()
	}
	submit := func(role string, want int) []byte {
		t.Helper()
		return post("forms/submit", `{"form_id":"`+id+`","values":{"user_id":"bob","role":"`+role+`"}}`, want)
	}
	hasBob := func() bool {
		t.Helper()
		cfg, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
		if err != nil {
			t.Fatal(err)
		}
		for _, member := range cfg.ProjectMemberships {
			if member.UserID == "bob" {
				if member.Role != "viewer" || member.Project != "search" || member.Environment != "dev" {
					t.Fatal("unexpected membership scope or role")
				}
				return true
			}
		}
		return false
	}
	submit("unknown", 422)
	var response struct{ Proposal consoleWriteProposal }
	if err := json.Unmarshal(submit("viewer", 200), &response); err != nil || response.Proposal.ID == "" || hasBob() {
		t.Fatal("invalid proposal or premature write", err)
	}
	post("apply", `{"proposal_id":"`+response.Proposal.ID+`","confirmation":""}`, 201)
	if !hasBob() {
		t.Fatal("confirmed membership missing")
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	operations := s.assistantRegistryProposals(r, admin, reg)
	del, err := s.prepareRegistryProposal(r, admin, operations, json.RawMessage(`{"operation":"deleteProjectEnvironmentMembership","params":{"project":"search","environment":"dev","user_id":"bob"}}`))
	if err != nil || del.Phrase == "" {
		t.Fatal("typed delete proposal", err)
	}
	post("apply", `{"proposal_id":"`+del.ID+`","confirmation":""}`, 400)
	if !hasBob() {
		t.Fatal("unconfirmed deletion changed membership")
	}
	payload, _ := json.Marshal(map[string]string{"proposal_id": del.ID, "confirmation": del.Phrase})
	post("apply", string(payload), 200)
	if hasBob() {
		t.Fatal("confirmed deletion left membership active")
	}
}
