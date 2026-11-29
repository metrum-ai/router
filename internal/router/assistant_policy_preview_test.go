// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestMountedConsolePolicyPreview(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		return strings.Replace(cfg, "  identifiers:", "        - \"p, basic:admin, *, admin:policy, read\"\n  identifiers:", 1)
	})
	login := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	login.RemoteAddr = "127.0.0.1:1234"
	login.SetBasicAuth("admin", "fixture")
	sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), login)
	if !ok {
		t.Fatal("console sign-in failed")
	}
	owner, ok := s.consoleBinding(login, sub)
	if !ok {
		t.Fatal("console binding failed")
	}
	actor := Principal{Kind: "console", Subject: owner.subject, Issuer: owner.source, CredentialID: owner.credential, consoleDomain: owner.domain}
	db := s.usage.db
	if err := db.FirstOrCreate(&policyMutationRevision{ID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&authzPolicySetRecord{ID: "candidate", Name: "candidate", Version: 1, Status: "draft"}).Error; err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		op, body string
		status   int
	}{{"simulate", `{"object":"admin:reports","action":"read"}`, 403}, {"validate", "{}", 200}} {
		path := "/admin/v1/policy-sets/candidate/" + tc.op
		ctx := context.WithValue(login.Context(), consoleDispatchKey{}, consoleDispatch{s, actor, "POST", path, AdminGlobalDomain})
		if err := s.Authorize(WithPrincipal(ctx, actor), actor, AdminGlobalDomain, "admin:policy", "read"); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", path, strings.NewReader(tc.body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.consoleWrites.mux.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("%s status %d: %s", tc.op, w.Code, w.Body.String())
		}
		if tc.op == "validate" {
			var v policyValidationDocument
			if json.Unmarshal(w.Body.Bytes(), &v) != nil || !v.Valid || v.CanActivate {
				t.Fatalf("unexpected validation: %s", w.Body.String())
			}
		}
	}

	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	ids := s.assistantRegistryProposals(login, sub, reg)
	if !slices.Contains(ids, "validatePolicySet") || slices.Contains(ids, "simulatePolicySet") {
		t.Fatal("unexpected preview eligibility")
	}
	otherLogin := login.Clone(login.Context())
	otherLogin.SetBasicAuth("other", "fixture")
	other, ok := s.authenticateAdminSubject(httptest.NewRecorder(), otherLogin)
	if !ok {
		t.Fatal("second console sign-in failed")
	}
	if slices.Contains(s.assistantRegistryProposals(otherLogin, other, reg), "validatePolicySet") {
		t.Fatal("validation advertised without policy read")
	}
	if _, err := s.prepareRegistryProposal(otherLogin, other, ids, json.RawMessage(`{"operation":"validatePolicySet","params":{"set_id":"candidate"}}`)); err == nil {
		t.Fatal("validation proposed without policy read")
	}
	propose := func() consoleWriteProposal {
		t.Helper()
		p, err := s.prepareRegistryProposal(login, sub, ids, json.RawMessage(`{"operation":"validatePolicySet","params":{"set_id":"candidate"}}`))
		if err != nil {
			t.Fatal(err)
		}
		tag, _, err := s.policyCurrentETag(login)
		if err != nil || p.ETag != tag || string(p.Body) != "{}" || p.Destructive {
			t.Fatal("incorrect review")
		}
		return p
	}
	apply := func(p consoleWriteProposal, user string, csrf bool) *httptest.ResponseRecorder {
		t.Helper()
		data, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": ""})
		return mountedInputDevice(t, s, user, "POST", "apply", string(data), csrf)
	}
	p := propose()
	if w := apply(p, "admin", false); w.Code != 403 {
		t.Fatalf("missing CSRF: %d", w.Code)
	}
	if w := apply(p, "other", true); w.Code != 404 {
		t.Fatalf("other session: %d", w.Code)
	}
	for range 2 {
		w := apply(p, "admin", true)
		if w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"valid":true}` {
			t.Fatalf("validation projection: %d", w.Code)
		}
	}
	tag, _, err := s.policyCurrentETag(login)
	if err != nil || p.ETag != tag {
		t.Fatal("validation changed policy revision")
	}
	stale := propose()
	if err := db.Model(&policyMutationRevision{}).Where("id = 1").UpdateColumn("revision", 9).Error; err != nil {
		t.Fatal(err)
	}
	if w := apply(stale, "admin", true); w.Code != 412 {
		t.Fatalf("stale policy revision: %d", w.Code)
	}

	// This stored rule fails canonical candidate validation with HTTP 200 and valid=false.
	if err := db.Create(&authzPolicyRuleRecord{PolicySetID: "candidate", PType: "p", SubjectOrRole: "reader", Domain: "partial/*", Object: "admin:reports", Action: "read"}).Error; err != nil {
		t.Fatal(err)
	}
	invalid := propose()
	w := apply(invalid, "admin", true)
	if w.Code != 422 || strings.TrimSpace(w.Body.String()) != `{"valid":false}` {
		t.Fatalf("invalid candidate projection: %d", w.Code)
	}
}
