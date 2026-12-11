// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"gopkg.in/yaml.v3"
	"net/http"
	"reflect"
	"strings"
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
	for _, bad := range []any{map[string]any{}, map[string]any{"allow": []string{}}, map[string]any{"allow": []string{"unknown"}}, map[string]any{"rate": map[string]int{"rpm": -1}}, map[string]any{"rate": map[string]int{"rpm": 0}}, map[string]any{"rate": map[string]any{"rpm": 1, "remove": []string{"rpm"}}}, map[string]any{"rate": map[string]any{"remove": []string{"bad"}}}, map[string]any{"rate": map[string]any{"remove": []string{"tpm", "tpm"}}}, map[string]any{"labels": map[string]string{"bad key": "x"}}} {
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

func TestCallerUpdateGlobalGrantMounted(t *testing.T) {
	cfg := AdminAuthConfig{Authorization: AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, adminkey:global, *, admin:callers, update",
		"p, adminkey:scoped, other/prod, admin:callers, update",
	}}}
	auth, err := newAuthorizer(cfg.Authorization, nil, nil, cfg)
	if err != nil {
		t.Fatal(err)
	}
	snap := NewConfigSnapshot()
	serverConfig := &Config{}
	serverConfig.Server.AdminAuth = cfg
	snap.Store(serverConfig)
	svc := &Service{authorizer: auth, configSnapshot: snap}
	seed := strings.Replace(configAdminTestYAML, "    status: active", "    rate: {rpm: 10, tpm: 200, concurrent: 3}\n    status: active", 1)
	h := &adminAuditHarness{db: configAdminTestDBWithYAML(t, seed), mux: http.NewServeMux()}
	h.mountWithAuthorization(t, svc.Authorize, func(p Principal) string {
		if p.Subject == "adminkey:scoped" {
			return "other/prod"
		}
		return AdminGlobalDomain
	})
	tag := h.currentETag(t)
	for _, tc := range []struct {
		subject string
		status  int
	}{{"scoped", 403}, {"ungranted", 403}, {"global", 200}} {
		w := h.do(t, "PATCH", "/admin/v1/callers/alice", map[string]any{"rate": map[string]any{"remove": []string{"rpm", "tpm", "concurrent"}}}, map[string]string{"If-Match": tag, "X-Test-Principal": "adminkey:" + tc.subject})
		if w.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.subject, w.Code, w.Body)
		}
		if tc.status == 200 {
			var receipt struct {
				Removed []string `json:"removed_rate_limits"`
			}
			if json.Unmarshal(w.Body.Bytes(), &receipt) != nil || !reflect.DeepEqual(receipt.Removed, []string{"rpm", "tpm", "concurrent"}) {
				t.Fatal("receipt omitted removed limits")
			}
		} else if h.currentETag(t) != tag {
			t.Fatal("denied edit advanced revision")
		}
	}
	cfgAfter, err := LoadActiveCanonicalConfig(h.db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	if cfgAfter.Callers[0].Rate != (RateConfig{}) {
		t.Fatal("removed rates persisted")
	}
}

func TestCallerUpdateHoneytokenGuards(t *testing.T) {
	seed := strings.Replace(configAdminTestYAML, "    allow:\n      - agent-default\n      - contract-group", "    honeytoken: {label: planted}\n    allow: []", 1)
	h := &adminAuditHarness{db: configAdminTestDBWithYAML(t, seed), mux: http.NewServeMux(), authorize: &fakeAuthorizer{}}
	h.mount(t)
	tag := h.currentETag(t)
	headers := map[string]string{"If-Match": tag}
	for _, patch := range []any{map[string]any{"allow": []string{"agent-default"}}, map[string]any{"rate": map[string]int{"rpm": 10}}, map[string]any{"rate": map[string]any{"remove": []string{"tpm"}}, "labels": map[string]string{"team": "ops"}}} {
		w := h.do(t, "PATCH", "/admin/v1/callers/alice", patch, headers)
		if w.Code != 422 || !strings.Contains(w.Body.String(), "honeytoken-protected") || h.currentETag(t) != tag {
			t.Fatalf("protected edit: %d %s", w.Code, w.Body)
		}
	}
	w := h.do(t, "PATCH", "/admin/v1/callers/alice", map[string]any{"labels": map[string]string{"team": "ops"}}, headers)
	if w.Code != 200 {
		t.Fatalf("label edit: %d %s", w.Code, w.Body)
	}
}

func TestCallerPatchPreservesCanonicalDefaults(t *testing.T) {
	h := newAdminAuditHarness(t)
	raw, err := LoadActiveCanonicalYAML(h.db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	var before map[string]any
	if err := yaml.Unmarshal(raw, &before); err != nil {
		t.Fatal(err)
	}
	before["admin"] = map[string]any{"enabled": true, "listen": "127.0.0.1:19999", "tls": map[string]any{"mode": "off"}}
	minimal, err := yaml.Marshal(before)
	if err != nil {
		t.Fatal(err)
	}
	id, err := ImportCanonicalYAML(h.db, "prod", "minimal", minimal, "test")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := ExportCanonicalYAML(h.db, id)
	if err != nil || !bytes.Equal(stored, minimal) {
		t.Fatal("import changed stored bytes", err)
	}
	if w := h.do(t, "POST", "/admin/v1/config/sets/"+id+"/activate", map[string]any{}, map[string]string{"If-Match": h.currentETag(t)}); w.Code != 200 {
		t.Fatalf("activation status %d", w.Code)
	}
	if w := h.do(t, "PATCH", "/admin/v1/callers/alice", map[string]any{"labels": map[string]string{"team": "edited"}}, map[string]string{"If-Match": h.currentETag(t)}); w.Code != 200 {
		t.Fatalf("patch status %d", w.Code)
	}
	for _, value := range before["callers"].([]any) {
		row := value.(map[string]any)
		if row["id"] == "alice" {
			row["labels"] = map[string]any{"team": "edited"}
		}
	}
	raw, err = LoadActiveCanonicalYAML(h.db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	var after map[string]any
	if err := yaml.Unmarshal(raw, &after); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("canonical document changed outside edited caller labels")
	}
}
