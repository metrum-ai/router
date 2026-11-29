// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMountedMatrixConversation(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		cfg += "\nusers: [{id: alice}]\nprojects: [{id: search, environments: [{id: dev}]}]\nproject_memberships: [{user_id: alice, project: search, environment: dev, role: developer}]\n"
		cfg = strings.ReplaceAll(cfg, "basic:admin, search/dev", "basic:admin, search")
		cfg = strings.Replace(cfg, "basic:admin\", domain: search/dev", "basic:admin\", domain: search", 1)
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, search, admin:memberships, read|write"
        - "p, basic:admin, *, admin:config, read|write"
        - "p, basic:admin, *, admin:catalog, read"
        - "p, basic:other, search/dev, admin:memberships, read|write"
  identifiers:`, 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login", user)
		}
		return sub
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	member := assistantInputRequest{Operation: "putProjectMembership", Params: map[string]string{"project": "search"}, Fields: []string{"user_id", "role"}}
	env := login("other")
	if slices.Contains(s.assistantInputOperations(r, env, reg), member.Operation) || slices.Contains(s.assistantRegistryProposals(r, env, reg), "deleteProjectMembership") {
		t.Fatal("environment write advertised")
	}
	if _, err := s.openAssistantInputForm(r, env, member); err == nil {
		t.Fatal("environment form")
	}
	if _, err := s.proposeConsoleWrite(r, env, "deleteProjectMembership", map[string]string{"project": "search", "user_id": "alice"}, nil); err == nil {
		t.Fatal("environment delete")
	}
	if _, err := s.assistantRegistryRead(r, env, "listProjectMemberships", json.RawMessage(`{"project":"search"}`)); err == nil {
		t.Fatal("environment list")
	}
	sub := login("admin")
	for _, tc := range []struct {
		form                                         assistantInputRequest
		bad, values, list, args, marker, del, params string
		status                                       int
	}{
		{member, `{"user_id":"alice","role":"bogus"}`, `{"user_id":"alice","role":"viewer"}`, "listProjectMemberships", `{"project":"search"}`, "alice", "deleteProjectMembership", `{"project":"search","user_id":"alice"}`, 201},
		{assistantInputRequest{Operation: "putConfigGroup", Params: map[string]string{"group": "rollout"}, Fields: []string{"strategy", "targets", "attempt_timeout_ms"}}, `{"strategy":"static","targets":["invented/model"],"attempt_timeout_ms":-1}`, `{"strategy":"static","targets":["alpha/a-one"],"attempt_timeout_ms":700}`, "listConfigGroups", `{}`, "rollout", "deleteConfigGroup", `{"group":"rollout"}`, 200},
	} {
		if !slices.Contains(s.assistantInputOperations(r, sub, reg), tc.form.Operation) {
			t.Fatal("missing form", tc.form.Operation)
		}
		var id string
		post := func(path, body string, status int) []byte {
			t.Helper()
			w := mountedInputDevice(t, s, "admin", "POST", path, body, true)
			if w.Code != status {
				t.Fatalf("%s %s: %d %s", tc.form.Operation, path, w.Code, w.Body)
			}
			return w.Body.Bytes()
		}
		submit := func(values string, status int) []byte {
			return post("forms/submit", `{"form_id":"`+id+`","values":`+values+`}`, status)
		}
		var out struct{ Proposal consoleWriteProposal }
		args, err := json.Marshal(tc.form)
		if err != nil {
			t.Fatal(err)
		}
		result, err := s.assistantRequestInput(r, sub, s.assistantInputOperations(r, sub, reg), args, func(_ string, event map[string]any) {
			id = event["value"].(map[string]string)["form_id"]
			submit(tc.bad, 422)
			if err := json.Unmarshal(submit(tc.values, 200), &out); err != nil || out.Proposal.ETag == "" {
				t.Fatal("proposal", err)
			}
		})
		if err != nil || !reflect.DeepEqual(result, map[string]string{"status": "submitted"}) {
			t.Fatalf("%s continuation: %v %v", tc.form.Operation, result, err)
		}
		apply := func(p consoleWriteProposal, phrase string, status int) {
			post("apply", `{"proposal_id":"`+p.ID+`","confirmation":"`+phrase+`"}`, status)
		}
		list := func(want bool) {
			t.Helper()
			rows, err := s.assistantRegistryRead(r, sub, tc.list, json.RawMessage(tc.args))
			data, _ := json.Marshal(rows)
			if err != nil || strings.Contains(string(data), tc.marker) != want {
				t.Fatalf("%s: %s %v", tc.list, data, err)
			}
		}
		list(false)
		apply(out.Proposal, "", tc.status)
		list(true)
		p, err := s.prepareRegistryProposal(r, sub, s.assistantRegistryProposals(r, sub, reg), json.RawMessage(`{"operation":"`+tc.del+`","params":`+tc.params+`}`))
		if err != nil || p.Phrase == "" {
			t.Fatal("delete", err)
		}
		// A subsequent confirmed edit advances the config revision. The old
		// destructive proposal must fail even with its exact phrase.
		edit := tc.form
		values := `{"user_id":"alice","role":"developer","status":"active"}`
		edit.Fields = []string{"user_id", "role", "status"}
		if edit.Operation == "putConfigGroup" {
			edit.Fields = []string{"attempt_timeout_ms"}
			values = `{"attempt_timeout_ms":900}`
			schema, err := s.assistantInputSchema(r, sub, edit.Operation, edit.Params, edit.Fields, nil)
			if err != nil || schema.Fields[0].Prefill != 700 {
				t.Fatal("group edit prefill", err)
			}
		}
		id, err = s.openAssistantInputForm(r, sub, edit)
		if err != nil {
			t.Fatal(err)
		}
		if err = json.Unmarshal(submit(values, 200), &out); err != nil {
			t.Fatal(err)
		}
		apply(out.Proposal, "", tc.status)
		apply(p, p.Phrase, 412)
		p, err = s.prepareRegistryProposal(r, sub, s.assistantRegistryProposals(r, sub, reg), json.RawMessage(`{"operation":"`+tc.del+`","params":`+tc.params+`}`))
		if err != nil {
			t.Fatal(err)
		}
		apply(p, "", 400)
		apply(p, p.Phrase, 200)
		list(false)
	}
}
