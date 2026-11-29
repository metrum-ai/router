// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"reflect"
	"testing"
)

func TestGroupMutationMounted(t *testing.T) {
	h := newAdminAuditHarness(t)
	const path = "/admin/v1/config/groups/rollout"
	create := map[string]any{"strategy": "static", "targets": []any{map[string]any{"provider": "alpha", "model_ref": "a-one"}}}
	headers := map[string]string{"If-Match": h.currentETag(t), "Idempotency-Key": "group-create"}
	before, err := LoadActiveCanonicalConfig(h.db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	for _, verb := range []string{"PUT", "DELETE"} {
		h.authorize.deny["*|admin:config|write"] = true
		if w := h.do(t, verb, path, create, headers); w.Code != 403 {
			t.Fatalf("denied %s: %d", verb, w.Code)
		}
		delete(h.authorize.deny, "*|admin:config|write")
	}
	if w := h.do(t, "DELETE", "/admin/v1/config/groups/contract-group", nil, map[string]string{"If-Match": headers["If-Match"]}); w.Code != 409 {
		t.Fatalf("referenced group: %d %s", w.Code, w.Body)
	}
	w := h.do(t, "PUT", path, create, headers)
	if w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	if replay := h.do(t, "PUT", path, create, headers); replay.Code != 200 || replay.Body.String() != w.Body.String() {
		t.Fatalf("create replay: %d %s", replay.Code, replay.Body)
	}
	if w := h.do(t, "DELETE", path, nil, map[string]string{"If-Match": headers["If-Match"]}); w.Code != 412 {
		t.Fatalf("stale delete: %d", w.Code)
	}
	update := map[string]any{"attempt_timeout_ms": 700}
	tag := h.currentETag(t)
	if w := h.do(t, "PUT", path, create, map[string]string{"If-Match": tag}); w.Code != 422 {
		t.Fatalf("target replacement: %d", w.Code)
	}
	if w := h.do(t, "PUT", path, update, map[string]string{"If-Match": tag}); w.Code != 200 {
		t.Fatalf("update: %d %s", w.Code, w.Body)
	}
	cfg, err := LoadActiveCanonicalConfig(h.db, "prod")
	if err != nil {
		t.Fatal(err)
	}
	group := cfg.Models["rollout"]
	if group.AttemptTimeoutMS != 700 || len(group.Targets) != 1 || !reflect.DeepEqual(before.Callers, cfg.Callers) || !reflect.DeepEqual(before.Models["contract-group"], cfg.Models["contract-group"]) {
		t.Fatal("canonical config differs outside group attributes")
	}
	shadow := map[string]any{"provider": "alpha", "model_ref": "a-two", "sample_rate": 0.01, "max_requests": 5}
	w = h.do(t, "POST", path+"/shadow", shadow, map[string]string{"If-Match": h.currentETag(t)})
	if w.Code != 201 && w.Code != 200 {
		t.Fatalf("shadow start: %d %s", w.Code, w.Body)
	}
	if w = h.do(t, "DELETE", path, nil, map[string]string{"If-Match": h.currentETag(t)}); w.Code != 409 {
		t.Fatalf("active shadow delete: %d %s", w.Code, w.Body)
	}
	w = h.do(t, "DELETE", path+"/shadow", map[string]string{"reason": "finished"}, map[string]string{"If-Match": h.currentETag(t)})
	if w.Code != 200 {
		t.Fatalf("shadow stop: %d %s", w.Code, w.Body)
	}
	headers = map[string]string{"If-Match": h.currentETag(t), "Idempotency-Key": "group-delete"}
	w = h.do(t, "DELETE", path, nil, headers)
	if w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body)
	}
	if replay := h.do(t, "DELETE", path, nil, headers); replay.Code != 200 || replay.Body.String() != w.Body.String() {
		t.Fatalf("delete replay: %d", replay.Code)
	}
	if w := h.do(t, "GET", path, nil, nil); w.Code != 404 {
		t.Fatalf("deleted group read: %d", w.Code)
	}
	counts := map[string]int{}
	for _, event := range h.changeEvents(t) {
		if event.OperationID != "putConfigGroup" && event.OperationID != "deleteConfigGroup" {
			continue
		}
		counts[event.OperationID]++
		if event.Actor != "adminkey:audit" || event.AuthzDomain != AdminGlobalDomain || event.Outcome != "committed" || event.BeforeHash == event.AfterHash {
			t.Fatal("incomplete group write audit row")
		}
	}
	if counts["putConfigGroup"] != 2 || counts["deleteConfigGroup"] != 1 {
		t.Fatalf("group audit counts: %v", counts)
	}
}

func TestGroupMutationCompetingWriters(t *testing.T) {
	h := newAdminAuditHarness(t)
	headers := map[string]string{"If-Match": h.currentETag(t)}
	start := make(chan struct{})
	results := make(chan int, 2)
	for _, timeout := range []int{400, 600} {
		go func(ms int) {
			<-start
			results <- h.do(t, "PUT", "/admin/v1/config/groups/agent-default", map[string]int{"attempt_timeout_ms": ms}, headers).Code
		}(timeout)
	}
	close(start)
	codes := map[int]int{}
	for range 2 {
		codes[<-results]++
	}
	if codes[200] != 1 || codes[412] != 1 {
		t.Fatalf("concurrent responses: %v", codes)
	}
}
