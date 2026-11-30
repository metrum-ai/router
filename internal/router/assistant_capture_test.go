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

func TestMountedCaptureMaintenance(t *testing.T) {
	s, _ := newMountedConsoleFixtureWithConfig(t, func(cfg string) string {
		return strings.Replace(cfg, "  identifiers:", `        - "p, basic:admin, search/dev, content:capture, delete"
        - "p, basic:admin, *, content:capture, purge"
        - "p, basic:other, search/dev, content:capture, delete|purge"
  identifiers:`, 1)
	})
	db := s.usage.db
	const secret = "CAPTURE-CONTENT-MUST-STAY-PRIVATE"
	seed := func(id, env string, expired bool) uint {
		t.Helper()
		u := usageRecord{RequestID: id, CallerProject: "search", CallerEnvironment: env, CallerID: "alice"}
		if err := db.FirstOrCreate(&u, "request_id = ?", id).Error; err != nil {
			t.Fatal(err)
		}
		expires := time.Now().Add(time.Hour)
		if expired {
			expires = time.Now().Add(-time.Hour)
		}
		c := contentCaptureRecord{RequestID: id, CallerID: "alice", ContentText: secret, RetentionUntil: formatUsageTime(expires)}
		if err := db.Create(&c).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&contentCaptureHeaderRecord{RequestID: id, CaptureID: c.ID, Name: "test", Value: secret}).Error; err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
	r.RemoteAddr = "127.0.0.1:1234"
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(user, op, id string, want bool) consoleWriteProposal {
		t.Helper()
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login")
		}
		params := map[string]string{}
		if id != "" {
			params["request_id"] = id
		}
		raw, _ := json.Marshal(map[string]any{"operation": op, "params": params})
		ops := s.assistantRegistryProposals(r, sub, reg)
		if user == "other" && slices.Contains(ops, "purgeExpiredContentCaptures") {
			t.Fatal("scoped purge advertised")
		}
		p, err := s.prepareRegistryProposal(r, sub, ops, raw)
		if (err == nil) != want {
			t.Fatalf("%s %s: %v", op, id, err)
		}
		return p
	}
	apply := func(p consoleWriteProposal, phrase string, status int) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"proposal_id": p.ID, "confirmation": phrase})
		w := mountedInputDevice(t, s, "admin", "POST", "apply", string(body), true)
		if w.Code != status || strings.Contains(w.Body.String(), secret) {
			t.Fatalf("%s expected %d, got %d", p.Operation, status, w.Code)
		}
	}
	const del = "deleteContentCapture"
	const purge = "purgeExpiredContentCaptures"
	seed("keep", "prod", false)
	prepare("admin", del, "keep", false)
	prepare("admin", del, "missing", false)
	prepare("other", purge, "", false)
	seed("one", "dev", true)
	old := prepare("admin", del, "one", true)
	seed("one", "dev", true)
	apply(old, old.Phrase, 412)
	p := prepare("admin", del, "one", true)
	if p.CaptureCount != 2 || !p.Destructive || len(p.Body) != 0 {
		t.Fatal("unbounded or untyped proposal")
	}
	var stored consoleApproval
	if err := db.First(&stored, "id = ?", p.ID).Error; err != nil || strings.Contains(stored.Proposal, secret) {
		t.Fatal("approval storage")
	}
	apply(p, "", 400)
	apply(p, p.Phrase, 200)
	seed("one", "dev", true)
	// Retry after losing the browser's response and the local outcome checkpoint.
	if err := db.Model(&consoleApproval{}).Where("id = ?", p.ID).Update("state", "applying").Error; err != nil {
		t.Fatal(err)
	}
	apply(p, p.Phrase, 200)
	pp := prepare("admin", purge, "", true)
	seed("expired", "prod", true)
	apply(pp, pp.Phrase, 412)
	pp = prepare("admin", purge, "", true)
	if pp.CaptureCount != 2 {
		t.Fatal("replay changed the selection")
	}
	apply(pp, "", 400)
	apply(pp, pp.Phrase, 200)
	apply(pp, pp.Phrase, 200)
	var rows []contentCaptureRecord
	if err := db.Select("request_id").Find(&rows).Error; err != nil || len(rows) != 1 || rows[0].RequestID != "keep" {
		t.Fatal("unexpired captures changed")
	}
	var headers int64
	if err := db.Model(&contentCaptureHeaderRecord{}).Count(&headers).Error; err != nil || headers != 1 {
		t.Fatal("headers diverged")
	}
	var auditCount int64
	for op, domain := range map[string]string{del: "search/dev", purge: AdminGlobalDomain} {
		if err := db.Table(usageAdminAuditTable).Where("operation_id = ? AND domain = ? AND principal_subject = ?", op, domain, "basic:admin").Count(&auditCount).Error; err != nil || auditCount != 1 {
			t.Fatalf("audit count for %s: %d %v", op, auditCount, err)
		}
	}
	mismatch := seed("mismatch", "dev", false)
	if err := db.Model(&contentCaptureRecord{}).Where("id = ?", mismatch).Update("caller_id", "other-caller").Error; err != nil {
		t.Fatal(err)
	}
	prepare("admin", del, "mismatch", false)
	seed("moved", "dev", true)
	p = prepare("admin", del, "moved", true)
	if err := db.Model(&usageRecord{}).Where("request_id = ?", "moved").Update("caller_environment", "prod").Error; err != nil {
		t.Fatal(err)
	}
	apply(p, p.Phrase, 412)
	rows = make([]contentCaptureRecord, maxConsoleCaptures+1)
	for i := range rows {
		rows[i] = contentCaptureRecord{RequestID: "many", CallerID: "alice", RetentionUntil: formatUsageTime(time.Now().Add(-time.Hour))}
	}
	if err := db.CreateInBatches(rows, 20).Error; err != nil {
		t.Fatal(err)
	}
	prepare("admin", purge, "", false)
	seed("rollback", "dev", false)
	p = prepare("admin", del, "rollback", true)
	if err := db.Exec("CREATE TRIGGER reject_capture_audit BEFORE INSERT ON " + usageAdminAuditTable + " BEGIN SELECT RAISE(ABORT, 'audit offline'); END").Error; err != nil {
		t.Fatal(err)
	}
	apply(p, p.Phrase, 503)
	var remaining int64
	for _, model := range []any{&contentCaptureRecord{}, &contentCaptureHeaderRecord{}} {
		if err := db.Model(model).Where("request_id = ?", "rollback").Count(&remaining).Error; err != nil || remaining != 1 {
			t.Fatal("failed audit did not roll back", err)
		}
	}
}
