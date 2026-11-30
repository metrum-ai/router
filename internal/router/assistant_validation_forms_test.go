// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMountedAssistantValidationForms(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, admin:config, write"
        - "p, basic:admin, *, admin:catalog, read"
        - "p, basic:admin, *, admin:providers, write"
        - "p, basic:other, *, admin:config, write"
  identifiers:`, 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	login := func(user string) adminAuthSubject {
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		return sub
	}
	registry, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	other := login("other")
	ops := s.assistantInputOperations(r, other, registry)
	if slices.Contains(ops, "validateConfigGroupTargets") || slices.Contains(ops, "validateProvider") {
		t.Fatal("unauthorized validation form")
	}
	sub := login("admin")
	before, err := LoadActiveCanonicalYAML(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	revision, err := currentRevisionForScope(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	countSets := func() int64 {
		var n int64
		if err := s.configControlPlane.Model(&configSetRow{}).Count(&n).Error; err != nil {
			t.Fatal(err)
		}
		return n
	}
	sets := countSets()
	for _, tc := range []struct {
		op, param, id string
		fields        []string
		values        map[string]any
		valid         bool
	}{
		{"validateProvider", "provider", "new-provider", []string{"base_url", "dialect", "api_key_env"}, map[string]any{"base_url": "https://new.example/v1", "dialect": "openai", "api_key_env": "VALIDATION_PROVIDER_KEY"}, true},
		{"validateConfigGroupTargets", "group", "agent-default", []string{"targets"}, map[string]any{"targets": []string{"alpha/a-one"}}, true},
		{"validateProvider", "provider", "alpha", []string{"base_url", "dialect"}, map[string]any{"base_url": "https://new.example/v1", "dialect": "openai"}, false},
	} {
		in := assistantInputRequest{Operation: tc.op, Params: map[string]string{tc.param: tc.id}, Fields: tc.fields}
		args, _ := json.Marshal(in)
		result, err := s.assistantRequestInput(r, sub, s.assistantInputOperations(r, sub, registry), args, func(_ string, fields map[string]any) {
			id := fields["value"].(map[string]string)["form_id"]
			post := func(path string, body any, csrf bool) *httptest.ResponseRecorder {
				b, _ := json.Marshal(body)
				return mountedInputDevice(t, s, "admin", "POST", path, string(b), csrf)
			}
			submit := func(values map[string]any) *httptest.ResponseRecorder {
				return post("forms/submit", map[string]any{"form_id": id, "values": values}, true)
			}
			bad := map[string]any{"base_url": "https://new.example", "dialect": "openai", "api_key_env": "sk-invalid"}
			if tc.op == "validateConfigGroupTargets" {
				bad = map[string]any{"targets": []string{"alpha/not-in-catalog"}}
			}
			if w := submit(bad); w.Code != 422 {
				t.Fatalf("unreviewed input %d", w.Code)
			}
			w := submit(tc.values)
			var reply struct{ Proposal consoleWriteProposal }
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Proposal.ID == "" {
				t.Fatalf("submit %s %d", tc.op, w.Code)
			}
			if state, err := s.assistantInputOutcome(r, sub, id); err != nil || state != "" {
				t.Fatal("validation ran before confirmation")
			}
			payload := map[string]string{"proposal_id": reply.Proposal.ID, "confirmation": ""}
			if w := post("apply", payload, false); w.Code != 403 {
				t.Fatal("csrf")
			}
			for range 2 {
				w := post("apply", payload, true)
				var got map[string]bool
				if (tc.valid && w.Code != 200) || (!tc.valid && w.Code != 422) || json.Unmarshal(w.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, map[string]bool{"valid": tc.valid}) {
					t.Fatalf("%s validation HTTP %d", tc.op, w.Code)
				}
			}
		})
		want := "invalid"
		if tc.valid {
			want = "valid"
		}
		if err != nil || !reflect.DeepEqual(result, map[string]string{"status": want}) {
			t.Fatalf("%s model projection error %v", tc.op, err)
		}
	}
	after, err := LoadActiveCanonicalYAML(s.configControlPlane, "prod")
	if err != nil || !bytes.Equal(before, after) || countSets() != sets {
		t.Fatal("dry run changed a configuration set")
	}
	current, err := currentRevisionForScope(s.configControlPlane, "prod")
	if err != nil || current != revision {
		t.Fatal("dry run changed active revision")
	}
	var recorded int64
	if err := s.configControlPlane.Model(&adminIdempotencyRow{}).Where("operation IN ?", []string{"validateProvider", "validateConfigGroupTargets"}).Count(&recorded).Error; err != nil || recorded != 0 {
		t.Fatal("dry-run response entered admin replay store")
	}

}

func TestMountedValidationRechecksReviewedScope(t *testing.T) {
	const catalogGrant = "p, basic:admin, *, admin:catalog, read"
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, *, admin:config, write"
        - "p, basic:admin, *, admin:providers, write"
        - "`+catalogGrant+`"
  identifiers:`, 1)
	})
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	r.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
	if !ok {
		t.Fatal("login")
	}
	proposal := func(in assistantInputRequest, values map[string]any) string {
		id, err := s.openAssistantInputForm(r, sub, in)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := json.Marshal(map[string]any{"form_id": id, "values": values})
		w := mountedInputDevice(t, s, "admin", "POST", "forms/submit", string(b), true)
		var reply struct{ Proposal consoleWriteProposal }
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.Proposal.ID == "" {
			t.Fatal("missing validation proposal")
		}
		return reply.Proposal.ID
	}
	group := proposal(assistantInputRequest{Operation: "validateConfigGroupTargets", Params: map[string]string{"group": "agent-default"}, Fields: []string{"targets"}}, map[string]any{"targets": []string{"alpha/a-one"}})
	provider := proposal(assistantInputRequest{Operation: "validateProvider", Params: map[string]string{"provider": "preview"}, Fields: []string{"base_url", "dialect"}}, map[string]any{"base_url": "https://preview.example", "dialect": "openai"})
	raw, err := LoadActiveCanonicalYAML(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(raw), catalogGrant) != 1 {
		t.Fatal("missing fixture grant")
	}
	next, err := ImportCanonicalYAML(s.configControlPlane, "prod", "reviewed-scope", []byte(strings.Replace(string(raw), catalogGrant, "p, basic:other, *, admin:catalog, read", 1)), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := ActivateConfigSet(s.configControlPlane, "prod", next, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := s.reloadActiveConfigFromDB(); err != nil {
		t.Fatal(err)
	}
	for id, status := range map[string]int{group: 403, provider: 412} {
		w := mountedInputDevice(t, s, "admin", "POST", "apply", `{"proposal_id":"`+id+`","confirmation":""}`, true)
		if w.Code != status || w.Body.Len() != 0 {
			t.Fatalf("confirm status %d want %d", w.Code, status)
		}
	}
}
