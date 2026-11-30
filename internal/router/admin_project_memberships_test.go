// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMountedProjectMemberships(t *testing.T) {
	h := newAdminAuditHarness(t)
	op := Operation{ID: "putProjectMembership"}
	prepareAdminAuditFixture(t, h, op)
	const project = "/admin/v1/projects/search/memberships"
	const env = "/admin/v1/projects/search/environments/dev/memberships"
	user := map[string]string{"user_id": "alice", "role": "viewer", "status": "active"}
	headers := func(key string) map[string]string {
		return map[string]string{"If-Match": h.currentETag(t), "Idempotency-Key": key}
	}
	check := func(rr *httptest.ResponseRecorder, code int) {
		t.Helper()
		if rr.Code != code {
			t.Fatalf("status %d, want %d: %s", rr.Code, code, rr.Body.String())
		}
	}
	list := func(path string) []ProjectMembershipConfig {
		t.Helper()
		rr := h.do(t, "GET", path, nil, nil)
		check(rr, 200)
		var body struct{ Memberships []ProjectMembershipConfig }
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body.Memberships
	}
	callers := func() []CallerConfig {
		t.Helper()
		cfg, err := LoadActiveCanonicalConfig(h.db, "prod")
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Callers
	}
	check(h.do(t, "POST", env, user, headers("environment")), 201)
	before := callers()
	envRows := list(env)
	if len(envRows) == 0 || len(list(project)) != 0 {
		t.Fatal("incorrect initial membership scopes")
	}
	auditStart := len(h.changeEvents(t))
	initial := headers("create")
	for _, action := range []string{"read", "write"} {
		h.authorize.deny["search|admin:memberships|"+action] = true
	}
	check(h.do(t, "GET", project, nil, nil), 403)
	check(h.do(t, "POST", project, user, initial), 403)
	check(h.do(t, "DELETE", project+"/alice", nil, headers("denied-delete")), 403)
	if len(list(env)) != len(envRows) || h.currentETag(t) != initial["If-Match"] {
		t.Fatal("denied request changed state")
	}
	clear(h.authorize.deny)
	check(h.do(t, "POST", project, user, initial), 201)
	revision := h.currentETag(t)
	check(h.do(t, "POST", project, user, initial), 201)
	if h.currentETag(t) != revision {
		t.Fatal("replay created another revision")
	}
	stale := map[string]string{"If-Match": initial["If-Match"], "Idempotency-Key": "stale"}
	check(h.do(t, "DELETE", project+"/alice", nil, stale), 412)
	rows := list(project)
	if len(rows) != 1 || rows[0].Environment != "" || rows[0].UserID != "alice" || rows[0].Role != "viewer" {
		t.Fatal("incorrect persisted project membership")
	}
	user["role"] = "developer"
	check(h.do(t, "POST", project, user, headers("update")), 201)
	rows = list(project)
	if len(rows) != 1 || rows[0].Role != "developer" {
		t.Fatal("project update failed")
	}
	deletion := headers("delete")
	check(h.do(t, "DELETE", project+"/alice", nil, deletion), 200)
	check(h.do(t, "DELETE", project+"/alice", nil, deletion), 200)
	events := h.changeEvents(t)[auditStart:]
	if len(events) != 3 {
		t.Fatalf("expected three committed membership edits, got %d audit rows", len(events))
	}
	for i, id := range []string{"putProjectMembership", "putProjectMembership", "deleteProjectMembership"} {
		row := events[i]
		if row.OperationID != id || row.AuthzDomain != "search" || row.Actor == "" {
			t.Fatalf("incorrect membership audit identity or domain for %s", id)
		}
	}
	if len(list(project)) != 0 || !reflect.DeepEqual(envRows, list(env)) || !reflect.DeepEqual(before, callers()) {
		t.Fatal("deletion changed unrelated state")
	}
}

func TestMembershipRevisionPreservesCallerDocument(t *testing.T) {
	raw := []byte("callers:\n  - id: alice\n    token_hash: test-placeholder\n")
	patched, err := encodeMembershipRevision(raw, &Config{})
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	if err := yaml.Unmarshal(raw, &before); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(patched, &after); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before["callers"], after["callers"]) {
		t.Fatal("changed caller document")
	}
}

func TestMountedProjectMembershipConcurrentWriters(t *testing.T) {
	h := newAdminAuditHarness(t)
	prepareAdminAuditFixture(t, h, Operation{ID: "putProjectMembership"})
	rev := h.currentETag(t)
	start := make(chan struct{})
	results := make(chan *httptest.ResponseRecorder, 2)
	for _, role := range []string{"viewer", "operator"} {
		go func() {
			<-start
			results <- h.do(t, "POST", "/admin/v1/projects/search/memberships", map[string]string{"user_id": "alice", "role": role}, map[string]string{"If-Match": rev, "Idempotency-Key": role})
		}()
	}
	close(start)
	successes := 0
	for range 2 {
		rr := <-results
		switch rr.Code {
		case 201:
			successes++
		case 409, 412: // The transaction or the mount rejected the competing revision.
		default:
			t.Fatalf("unexpected writer status %d: %s", rr.Code, rr.Body.String())
		}
	}
	if successes != 1 {
		t.Fatalf("%d successful writes with the same revision", successes)
	}
}
