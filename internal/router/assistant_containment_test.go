// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestMountedConsoleContainmentScopedCaller(t *testing.T) {
	t.Chdir(t.TempDir())
	s, _ := newMountedConsoleFixtureWithConfig(t, func(doc string) string {
		doc = strings.Replace(doc, "    status: active", "    status: suspended\n    containment_source: admin", 1)
		return strings.Replace(doc, "  identifiers:", `        - "p, basic:other, *, admin:containment, contain"
        - "p, basic:other, search/dev, admin:callers, issue|rotate|revoke"
        - "p, basic:admin, *, admin:containment, contain"
        - "p, basic:admin, search/dev, admin:containment, contain"
  identifiers:`, 1)
	})
	actor := Principal{Kind: "console", Subject: "basic:admin", Issuer: "basic", consoleDomain: "search/dev"}
	etag, _, err := s.adminV1CurrentETag(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, action, revision, reviewed string
		status                           int
	}{
		{"stale suspend", "suspend", AdminETagForRevision(0), "", http.StatusPreconditionFailed},
		{"current suspend", "suspend", etag, "", http.StatusForbidden},
		{"wrong reviewed domain", "suspend", etag, "search/prod", http.StatusForbidden},
		{"current resume", "resume", etag, "", http.StatusForbidden},
		{"admin-owned resume without caller grants", "resume", etag, "search/dev", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const path = "/admin/v1/containment"
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"caller_id":"alice","action":"`+tc.action+`","reason":"operator-reviewed"}`))
			req = req.WithContext(context.WithValue(req.Context(), consoleDispatchKey{}, consoleDispatch{s, actor, req.Method, path, AdminGlobalDomain}))
			if tc.reviewed != "" {
				req = req.WithContext(context.WithValue(req.Context(), reviewedContainmentDomainKey{}, tc.reviewed))
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("If-Match", tc.revision)
			req.Header.Set("Idempotency-Key", "console-containment-"+strings.ReplaceAll(tc.name, " ", "-"))
			w := httptest.NewRecorder()
			s.consoleWrites.mux.ServeHTTP(w, req)
			if w.Code != tc.status || (tc.status == http.StatusForbidden && !strings.Contains(w.Body.String(), "containment-forbidden")) {
				t.Fatalf("containment status %d: %s", w.Code, w.Body.String())
			}
			if after, _, err := s.adminV1CurrentETag(nil); err != nil || after != etag {
				t.Fatalf("revision after refusal = %q, want %q, err=%v", after, etag, err)
			}
		})
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"admin", "other"} {
		r := httptest.NewRequest(http.MethodPost, "http://localhost/admin/api/assistant/run", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("fixture login")
		}
		p, err := s.prepareRegistryProposal(r, sub, s.assistantRegistryProposals(r, sub, reg), json.RawMessage(`{"operation":"containCaller","params":{"id":"alice","action":"resume"}}`))
		if user == "admin" {
			if err == nil {
				t.Fatal("prepared admin-owned resume without full caller grants")
			}
			continue
		}
		if err != nil || !p.ResumeRequiresCallerWrite || p.Phrase != "RESUME alice" {
			t.Fatal("admin-owned resume proposal", err)
		}
		body, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": p.Phrase})
		w := mountedInputDevice(t, s, user, "POST", "apply", string(body), true)
		if w.Code != http.StatusOK {
			t.Fatalf("mounted admin-owned resume status %d: %s", w.Code, w.Body.String())
		}
		cfg, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
		if err != nil || len(cfg.Callers) != 1 || cfg.Callers[0].Status != accountStatusActive || cfg.Callers[0].ContainmentSource != "" {
			t.Fatal("versioned resume did not clear suspension", err)
		}
	}
}

func TestMountedAssistantSuspendCaller(t *testing.T) {
	t.Chdir(t.TempDir())
	s, _ := newMountedConsoleFixtureWithConfig(t, func(doc string) string {
		return strings.Replace(doc, "  identifiers:", `        - "p, basic:admin, *, admin:containment, contain"
        - "p, basic:elsewhere, *, admin:containment, contain"
        - "p, basic:other, search/dev, admin:containment, contain"
  identifiers:`, 1)
	})
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	propose := func(user, id string, actions ...string) (consoleWriteProposal, error) {
		r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("fixture login failed")
		}
		ops := s.assistantRegistryProposals(r, sub, reg)
		if user == "admin" && !slices.Contains(ops, "containCaller") {
			t.Fatal("missing containment proposal tool")
		}
		params := map[string]string{"id": id}
		if len(actions) > 0 {
			params["action"] = actions[0]
		}
		raw, err := json.Marshal(map[string]any{"operation": "containCaller", "params": params})
		if err != nil {
			t.Fatal(err)
		}
		return s.prepareRegistryProposal(r, sub, ops, raw)
	}
	for _, tc := range []struct{ user, id string }{{"other", "alice"}, {"elsewhere", "alice"}, {"admin", "missing"}, {"admin", "../alice"}} {
		if _, err := propose(tc.user, tc.id); err == nil {
			t.Fatalf("unexpected proposal for %s %s", tc.user, tc.id)
		}
	}
	proposal, err := propose("admin", "alice")
	if err != nil || !proposal.Destructive || proposal.Phrase != "SUSPEND alice" {
		t.Fatalf("proposal confirmation, err=%v", err)
	}
	reviewRequest := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/apply", nil)
	reviewRequest.RemoteAddr = "127.0.0.1:1234"
	reviewRequest.SetBasicAuth("admin", "fixture")
	sub, authenticated := s.authenticateAdminSubject(httptest.NewRecorder(), reviewRequest)
	if !authenticated {
		t.Fatal("review login")
	}
	for _, raw := range []string{
		`{"caller_id":"alice","action":"resume","reason":"operator-reviewed"}`,
		`{"caller_id":"alice","action":"suspend","reason":"operator-reviewed","force":true}`,
		string(containmentBody("missing", "suspend")),
	} {
		changed := proposal
		changed.Body = json.RawMessage(raw)
		encoded, err := json.Marshal(changed)
		if err != nil {
			t.Fatal(err)
		}
		row := consoleApproval{ID: changed.ID, Proposal: string(encoded), TargetDomain: "search/dev"}
		if _, ok := s.reviewApproval(reviewRequest, sub, row, reg); ok {
			t.Fatal("review accepted altered suspension")
		}
	}
	stale, err := propose("admin", "alice")
	if err != nil {
		t.Fatal(err)
	}
	loadCaller := func() CallerConfig {
		cfg, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
		if err != nil || len(cfg.Callers) != 1 {
			t.Fatal("load fixture caller", err)
		}
		return cfg.Callers[0]
	}
	before := loadCaller()
	apply := func(p consoleWriteProposal, phrase string, want int) {
		body, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": phrase})
		w := mountedInputDevice(t, s, "admin", "POST", "apply", string(body), true)
		if w.Code != want {
			t.Fatalf("apply status %d, want %d: %s", w.Code, want, w.Body.String())
		}
	}
	apply(proposal, "", 400)
	if !reflect.DeepEqual(before, loadCaller()) {
		t.Fatal("caller changed before operator confirmation")
	}
	apply(proposal, proposal.Phrase, 200)
	before.Status = accountStatusSuspended
	before.ContainmentSource = "containment"
	if !reflect.DeepEqual(before, loadCaller()) {
		t.Fatal("suspension did not preserve caller fields")
	}
	apply(stale, stale.Phrase, 412)
	release, err := propose("admin", "alice", "resume")
	if err != nil || release.Phrase != "RESUME alice" || release.ResumeRequiresCallerWrite {
		t.Fatal("containment-owned resume proposal", err)
	}
	staleRelease, err := propose("admin", "alice", "resume")
	if err != nil {
		t.Fatal(err)
	}
	apply(release, proposal.Phrase, 400)
	apply(release, release.Phrase, 200)
	apply(release, release.Phrase, 200)
	apply(staleRelease, staleRelease.Phrase, 412)
	before.Status = accountStatusActive
	before.ContainmentSource = ""
	if !reflect.DeepEqual(before, loadCaller()) {
		t.Fatal("resume did not restore caller")
	}
	if _, err := propose("admin", "alice", "resume"); err == nil {
		t.Fatal("resume proposed for active caller")
	}
}
