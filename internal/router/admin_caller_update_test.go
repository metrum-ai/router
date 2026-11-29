// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestUpdateCallerMounted(t *testing.T) {
	h := newAdminAuditHarness(t)
	const path = "/admin/v1/callers/alice"
	tag := h.currentETag(t)
	headers := map[string]string{"If-Match": tag, "Idempotency-Key": "caller-edit-first"}
	patch := map[string]any{"allow": []string{"contract-group"}, "rate": map[string]int{"rpm": 32}, "labels": map[string]string{"team": "example"}}
	cfg, err := LoadActiveCanonicalConfig(h.db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	want := cfg.Callers[0]
	h.authorize.deny["search/dev|admin:callers|update"] = true
	if w := h.do(t, "PATCH", path, patch, headers); w.Code != 403 {
		t.Fatalf("denied: %d", w.Code)
	}
	delete(h.authorize.deny, "search/dev|admin:callers|update")
	if w := h.do(t, "PATCH", path, patch, nil); w.Code != 428 {
		t.Fatalf("missing revision: %d", w.Code)
	}
	first := h.do(t, "PATCH", path, patch, headers)
	if first.Code != 200 {
		t.Fatalf("update: %d %s", first.Code, first.Body)
	}
	if replay := h.do(t, "PATCH", path, patch, headers); replay.Code != 200 || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay: %d %s", replay.Code, replay.Body)
	}
	if w := h.do(t, "PATCH", path, map[string]any{"allow": []string{"agent-default"}}, headers); w.Code != 409 {
		t.Fatalf("key reused: %d", w.Code)
	}
	if w := h.do(t, "PATCH", path, patch, map[string]string{"If-Match": tag}); w.Code != 412 {
		t.Fatalf("stale: %d", w.Code)
	}
	cfg, err = LoadActiveCanonicalConfig(h.db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	want.Allow = []string{"contract-group"}
	want.Labels = map[string]string{"team": "example"}
	want.Rate.RPM = 32
	if !reflect.DeepEqual(want, cfg.Callers[0]) {
		a, b := reflect.ValueOf(want), reflect.ValueOf(cfg.Callers[0])
		for i := 0; i < a.NumField(); i++ {
			if !reflect.DeepEqual(a.Field(i).Interface(), b.Field(i).Interface()) {
				t.Errorf("canonical caller field %s differs from requested patch", a.Type().Field(i).Name)
			}
		}
	}
	var receipt map[string]json.RawMessage
	if json.Unmarshal(first.Body.Bytes(), &receipt) != nil || len(receipt) != 3 || receipt["caller_id"] == nil || receipt["revision"] == nil || receipt["set_id"] == nil {
		t.Fatal("unexpected update receipt")
	}
	before := h.currentETag(t)
	for _, key := range []string{"metrics_admin", "content_admin", "quota", "token_hash", "owner_user", "project", "environment", "status", "honeytoken", "trust_traceparent"} {
		w := h.do(t, "PATCH", path, map[string]any{key: "x"}, map[string]string{"If-Match": before})
		if w.Code != 400 {
			t.Errorf("field %s: %d", key, w.Code)
		}
	}
	for _, bad := range []any{map[string]any{}, map[string]any{"allow": []string{}}, map[string]any{"allow": []string{"unknown"}}, map[string]any{"rate": map[string]int{"rpm": -1}}, map[string]any{"labels": map[string]string{"bad key": "x"}}} {
		if w := h.do(t, "PATCH", path, bad, map[string]string{"If-Match": before}); w.Code != 422 {
			t.Errorf("invalid patch: %d %s", w.Code, w.Body)
		}
	}
	if h.currentETag(t) != before {
		t.Fatal("invalid patch advanced the revision")
	}
}

func TestUpdateCallerCasbinSubjectAndDomain(t *testing.T) {
	cfg := AdminAuthConfig{APIKeys: []AdminAPIKeyConfig{{KeyID: "editor", Domain: "search/dev", Permissions: []string{adminPermissionCallersUpdate}}, {KeyID: "reader", Domain: "search/dev", Permissions: []string{"admin:callers:list"}}}, Authorization: AdminAuthorizationConfig{Enabled: true}}
	auth, err := newAuthorizer(cfg.Authorization, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	svc := &Service{authorizer: auth}
	for _, tc := range []struct {
		key, domain, action string
		allowed             bool
	}{
		{"editor", "search/dev", "update", true}, {"editor", "other/dev", "update", false}, {"reader", "search/dev", "update", false}, {"editor", "search/dev", "rotate", false},
	} {
		p := Principal{Subject: "adminkey:" + tc.key, Kind: "adminkey", CredentialID: tc.key}
		err := svc.Authorize(WithPrincipal(context.Background(), p), p, tc.domain, authzObjectAdminCallers, tc.action)
		if (err == nil) != tc.allowed {
			t.Errorf("%s %s %s: %v", tc.key, tc.domain, tc.action, err)
		}
	}
}
