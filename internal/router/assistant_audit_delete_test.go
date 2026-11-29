// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMountedConfirmedAuditDeletion(t *testing.T) {
	s, cfg := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		return strings.Replace(c, "  identifiers:", `        - "p, basic:admin, search/dev, admin:audit, delete"
        - "p, basic:other, search/dev, admin:audit, read"
        - "p, basic:elsewhere, search/prod, admin:audit, delete"
  identifiers:`, 1)
	})
	replica, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	db := s.usage.db
	const canary = "private-audit-subject"
	const domain = "search/dev"
	for i, row := range []AdminAuditRecord{
		{EventID: "first-event", Domain: domain, PrincipalSubject: canary},
		{EventID: "second-event", Domain: domain, PrincipalSubject: canary},
		{EventID: "protected-marker", Domain: "search/prod", Detail: "deleted_event=previous"},
	} {
		row.At = time.Now().Add(time.Duration(i-10) * time.Hour)
		if err := insertAdminAuditUsageTx(db, row); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(user, id string) (consoleWriteProposal, error) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		allowed := s.assistantRegistryProposals(r, sub, reg)
		if slices.Contains(allowed, consoleDeleteAuditEvent) != (user != "other") {
			t.Fatalf("discovery for %s", user)
		}
		return s.prepareRegistryProposal(r, sub, allowed, json.RawMessage(`{"operation":"deleteAdminAuditEvent","params":{"event_id":"`+id+`"}}`))
	}
	for _, tc := range []struct{ user, id string }{{"other", "first-event"}, {"elsewhere", "first-event"}, {"elsewhere", "protected-marker"}, {"admin", "protected-marker"}, {"admin", "second-event"}, {"admin", "absent"}} {
		if _, err := prepare(tc.user, tc.id); err == nil {
			t.Fatalf("proposed %s as %s", tc.id, tc.user)
		}
	}
	proposal := func(id string) consoleWriteProposal {
		t.Helper()
		p, err := prepare("admin", id)
		if err != nil || !p.Destructive || p.Phrase != "DELETE /admin/v1/audit-events/"+id || len(p.Body) != 0 || !strings.HasPrefix(p.ETag, `"audit-`) {
			t.Fatalf("incorrect typed proposal for %s: %v", id, err)
		}
		return p
	}
	p := proposal("first-event")
	stale := proposal("first-event")
	apply := func(host *Service, user string, p consoleWriteProposal, phrase string, csrf bool) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": phrase})
		return mountedInputDevice(t, host, user, "POST", "apply", string(raw), csrf)
	}
	if w := apply(replica, "elsewhere", p, p.Phrase, true); w.Code != 404 {
		t.Fatalf("foreign session: %d", w.Code)
	}
	if w := apply(replica, "admin", p, "", true); w.Code != 400 {
		t.Fatalf("missing phrase: %d", w.Code)
	}
	if w := apply(replica, "admin", p, p.Phrase, false); w.Code != 403 {
		t.Fatalf("missing CSRF: %d", w.Code)
	}
	list := mountedInputDevice(t, replica, "admin", "GET", "approvals", "", false)
	if list.Code != 200 || !strings.Contains(list.Body.String(), p.ID) || strings.Contains(list.Body.String(), canary) {
		t.Fatal("proposal restore missing or exposed audit data")
	}
	var first adminAuditExportRecord
	if err := db.Where("event_id = ?", "first-event").Take(&first).Error; err != nil {
		t.Fatal(err)
	}
	success := apply(replica, "admin", p, p.Phrase, true)
	if success.Code != 200 || success.Body.Len() != 0 {
		t.Fatalf("mounted deletion: status %d, body bytes %d", success.Code, success.Body.Len())
	}
	if w := apply(s, "admin", stale, stale.Phrase, true); w.Code != 412 {
		t.Fatalf("competing proposal: %d", w.Code)
	}
	if w := apply(replica, "admin", stale, stale.Phrase, true); w.Code != 412 {
		t.Fatalf("stale retry: %d", w.Code)
	}
	var start string
	if err := db.Table(adminAuditChainAnchorsTable).Select("start_hash").Where("source='usage' AND domain=?", domain).Row().Scan(&start); err != nil || start != first.RowHash {
		t.Fatalf("checkpoint failed to advance: %v", err)
	}

	// Restore the interrupted state after the canonical mount committed, so
	// the next replica must replay its receipt before checking the removed row.
	var entry consoleApproval
	if err := db.First(&entry, "id = ?", p.ID).Error; err != nil {
		t.Fatal(err)
	}
	var replay adminIdempotencyRow
	if err := s.configControlPlane.Where("operation = ? AND idempotency_key = ?", p.Operation, entry.ReplayKey).Take(&replay).Error; err != nil || replay.ResponseBody != "" || replay.ResponseStatus != 200 {
		t.Fatalf("canonical replay contains more than deletion status: %v", err)
	}
	if err := db.Model(&entry).Update("state", "applying").Error; err != nil {
		t.Fatal(err)
	}
	for _, host := range []*Service{s, replica} {
		if w := apply(host, "admin", p, p.Phrase, true); w.Code != 200 || w.Body.Len() != 0 {
			t.Fatalf("retry: %d (%d bytes)", w.Code, w.Body.Len())
		}
	}
	var count int64
	if err := db.Model(&adminAuditExportRecord{}).Where("operation_id=? AND principal_kind='console' AND principal_subject='basic:admin' AND detail=? AND domain=?", p.Operation, "deleted_event=first-event", AdminGlobalDomain).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("deletion markers %d: %v", count, err)
	}

	// The target still exists and is first, but its predecessor can no longer
	// be verified against the checkpoint. Refuse even a previously issued card.
	changed := proposal("second-event")
	if err := db.Model(&adminAuditExportRecord{}).Where("event_id=?", "second-event").Update("principal_subject", "changed-after-review").Error; err != nil {
		t.Fatal(err)
	}
	if w := apply(replica, "admin", changed, changed.Phrase, true); w.Code != 412 {
		t.Fatalf("changed event payload: %d", w.Code)
	}
	if err := db.Model(&adminAuditExportRecord{}).Where("event_id=?", "second-event").Update("principal_subject", canary).Error; err != nil {
		t.Fatal(err)
	}
	next := proposal("second-event")
	if err := db.Table(adminAuditChainAnchorsTable).Where("source='usage' AND domain=?", domain).Update("start_hash", strings.Repeat("f", 64)).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := prepare("admin", "second-event"); err == nil {
		t.Fatal("proposed an unanchored event")
	}
	if w := apply(s, "admin", next, next.Phrase, true); w.Code != 412 {
		t.Fatalf("changed boundary: %d", w.Code)
	}
	if err := db.Model(&adminAuditExportRecord{}).Where("event_id=?", "second-event").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("stale proposal removed event: %v", err)
	}
}
