// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
	"strings"
	"testing"
)

func TestDeleteCallerMounted(t *testing.T) {
	h := newAdminAuditHarness(t)
	const path = "/admin/v1/callers/alice"
	tag := h.currentETag(t)
	if w := h.do(t, "DELETE", path, nil, nil); w.Code != 428 {
		t.Fatalf("missing revision: %d", w.Code)
	}
	if w := h.do(t, "DELETE", path, nil, map[string]string{"If-Match": tag}); w.Code != 409 || h.currentETag(t) != tag {
		t.Fatalf("active caller: %d %s", w.Code, w.Body)
	}
	if w := h.do(t, "POST", path+"/revoke", nil, map[string]string{"If-Match": tag}); w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if w := h.do(t, "DELETE", path, nil, map[string]string{"If-Match": tag}); w.Code != 412 {
		t.Fatalf("stale revision: %d", w.Code)
	}
	headers := map[string]string{"If-Match": h.currentETag(t), "Idempotency-Key": "retired-alice"}
	const grant = "search/dev|admin:callers|delete"
	h.authorize.deny[grant] = true
	if w := h.do(t, "DELETE", path, nil, headers); w.Code != 403 {
		t.Fatalf("denied: %d", w.Code)
	}
	delete(h.authorize.deny, grant)
	first := h.do(t, "DELETE", path, nil, headers)
	if first.Code != 200 {
		t.Fatalf("delete: %d %s", first.Code, first.Body)
	}
	cfg, err := LoadActiveCanonicalConfig(h.db, "prod")
	if err != nil || len(cfg.Callers) != 0 {
		t.Fatalf("active directory still contains caller or failed to load: %v", err)
	}
	after := h.currentETag(t)
	h.authorize.deny[grant] = true
	if w := h.do(t, "DELETE", path, nil, headers); w.Code != 403 {
		t.Fatalf("denied replay: %d", w.Code)
	}
	delete(h.authorize.deny, grant)
	if w := h.do(t, "DELETE", path, nil, headers); w.Code != 200 || w.Body.String() != first.Body.String() || h.currentETag(t) != after {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
	if w := h.do(t, "DELETE", path, nil, map[string]string{"If-Match": after}); w.Code != 404 {
		t.Fatalf("missing caller: %d", w.Code)
	}
	for _, op := range []string{"revokeCaller", "deleteCaller"} {
		var count int64
		if err := h.db.Table("router_config_change_events").Where("operation_id = ?", op).Count(&count).Error; err != nil || count != 1 {
			t.Fatalf("%s audit count %d: %v", op, count, err)
		}
	}
}

func TestDeleteCallerScopedGrant(t *testing.T) {
	cfg := AdminAuthConfig{Authorization: AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, adminkey:other, other/prod, admin:callers, delete",
		"p, adminkey:editor, search/dev, admin:callers, update",
		"p, adminkey:retire, search/dev, admin:callers, delete",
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
	seed := strings.Replace(configAdminTestYAML, "    status: active", "    status: disabled", 1)
	h := &adminAuditHarness{db: configAdminTestDBWithYAML(t, seed), mux: http.NewServeMux()}
	h.mountWithAuthorization(t, svc.Authorize, func(p Principal) string {
		if p.Subject == "adminkey:other" {
			return "other/prod"
		}
		return "search/dev"
	})
	tag := h.currentETag(t)
	for _, tc := range []struct {
		key    string
		status int
	}{{"other", 403}, {"editor", 403}, {"retire", 200}} {
		w := h.do(t, "DELETE", "/admin/v1/callers/alice", nil, map[string]string{"X-Test-Principal": "adminkey:" + tc.key, "If-Match": tag})
		if w.Code != tc.status {
			t.Fatalf("%s: %d %s", tc.key, w.Code, w.Body)
		}
	}
}

func TestDeleteCallerPreservesContainment(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state string
	}{
		{"suspended", "status: suspended\n    containment_source: containment\n    containment_expires_at: '2030-01-01T00:00:00Z'"},
		{"disabled_with_source", "status: disabled\n    containment_source: containment"},
		{"disabled_with_expiry", "status: disabled\n    containment_expires_at: '2030-01-01T00:00:00Z'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seed := strings.Replace(configAdminTestYAML, "    status: active", "    "+tc.state, 1)
			h := &adminAuditHarness{
				db: configAdminTestDBWithYAML(t, seed), mux: http.NewServeMux(),
				authorize: &fakeAuthorizer{deny: map[string]bool{}},
			}
			h.mount(t)
			before := h.currentETag(t)
			w := h.do(t, "DELETE", "/admin/v1/callers/alice", nil, map[string]string{"If-Match": before})
			if w.Code != http.StatusConflict || h.currentETag(t) != before {
				t.Fatalf("contained caller deletion returned %d, body %s", w.Code, w.Body)
			}
		})
	}
}
