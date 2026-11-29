// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMountedConfirmedBackup(t *testing.T) {
	s, cfg := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		return strings.Replace(c, "  identifiers:", `        - "p, basic:admin, *, admin:backup, write"
        - "p, basic:other, search/dev, admin:backup, write"
  identifiers:`, 1)
	})
	replica, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	prepare := func(user string) (consoleWriteProposal, error) {
		t.Helper()
		r := httptest.NewRequest("POST", "http://localhost/admin/api/assistant/run", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		r.SetBasicAuth(user, "fixture")
		sub, ok := s.authenticateAdminSubject(httptest.NewRecorder(), r)
		if !ok {
			t.Fatal("login failed")
		}
		allowed := s.assistantRegistryProposals(r, sub, reg)
		if slices.Contains(allowed, consoleStartBackup) != (user == "admin") {
			t.Fatalf("incorrect backup discovery for %s", user)
		}
		return s.prepareRegistryProposal(r, sub, allowed, json.RawMessage(`{"operation":"startControlPlaneBackup","params":{}}`))
	}
	if _, err := prepare("other"); err == nil {
		t.Fatal("scoped write grant proposed a global backup")
	}
	p, err := prepare("admin")
	if err != nil || p.ETag != "" || len(p.Body) != 0 || p.Destructive {
		t.Fatalf("backup proposal: %+v %v", p, err)
	}
	apply := func(host *Service, user string, csrf bool) *httptest.ResponseRecorder {
		return mountedInputDevice(t, host, user, "POST", "apply", `{"proposal_id":"`+p.ID+`","confirmation":""}`, csrf)
	}
	if w := apply(replica, "other", true); w.Code != 404 {
		t.Fatalf("foreign approval: %d", w.Code)
	}
	if w := apply(replica, "admin", false); w.Code != 403 {
		t.Fatalf("missing CSRF: %d", w.Code)
	}
	var count int64
	countBackups := func() int64 {
		t.Helper()
		if err := s.configControlPlane.Model(&adminOperationRow{}).Where("kind = ?", "control-plane-backup").Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		return count
	}
	if countBackups() != 0 {
		t.Fatal("backup started before confirmation")
	}

	// Pause the first successful claim at the real admin mount while a second
	// replica confirms the same proposal. Only the winning request can dispatch.
	entered, release := make(chan struct{}), make(chan struct{})
	mount := s.consoleWrites.mux
	wrapped := http.NewServeMux()
	wrapped.HandleFunc("POST /admin/v1/control-plane/backups", func(w http.ResponseWriter, r *http.Request) {
		if _, exists := r.Header["If-Match"]; exists || r.Header.Get("Idempotency-Key") == "" {
			t.Error("unexpected mounted precondition or missing replay key")
		}
		close(entered)
		select {
		case <-release:
		case <-time.After(30 * time.Second):
			t.Error("backup dispatch timed out")
		}
		mount.ServeHTTP(w, r)
	})
	s.consoleWrites.mux = wrapped
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- apply(s, "admin", true) }()
	select {
	case <-entered:
	case w := <-done:
		t.Fatalf("dispatch refused: %d %s", w.Code, w.Body)
	case <-time.After(30 * time.Second):
		t.Fatal("dispatch did not reach admin mount")
	}
	loser := apply(replica, "admin", true)
	close(release)
	winner := <-done
	if loser.Code != 503 || winner.Code != 202 {
		t.Fatalf("replica statuses: %d / %d %s", loser.Code, winner.Code, winner.Body)
	}
	var receipt consoleBackupReceipt
	var fields map[string]json.RawMessage
	if json.Unmarshal(winner.Body.Bytes(), &fields) != nil || len(fields) != 2 || json.Unmarshal(winner.Body.Bytes(), &receipt) != nil || !backupOperationID.MatchString(receipt.OperationID) || receipt.Status != "accepted" {
		t.Fatalf("invalid projected receipt: %s", winner.Body)
	}
	replay := apply(replica, "admin", true)
	if replay.Code != 202 || replay.Body.String() != winner.Body.String() || countBackups() != 1 {
		t.Fatalf("retry: %d %s", replay.Code, replay.Body)
	}
	// Recreate a crash after the mount committed its replay record but before
	// the console recorded the receipt. Recovery must not redispatch.
	original, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.usage.db.Model(&consoleApproval{}).Where("id = ?", p.ID).Updates(map[string]any{"state": "applying", "proposal": string(original), "status": 0}).Error; err != nil {
		t.Fatal(err)
	}
	recovered := apply(replica, "admin", true)
	if recovered.Code != 202 || recovered.Body.String() != winner.Body.String() || countBackups() != 1 {
		t.Fatalf("crash recovery: %d %s", recovered.Code, recovered.Body)
	}
	restored := mountedInputDevice(t, replica, "admin", "GET", "approvals", "", false)
	if restored.Code != 200 || !strings.Contains(restored.Body.String(), receipt.OperationID) || strings.Contains(restored.Body.String(), `"etag"`) {
		t.Fatal("missing revision-free restored backup receipt")
	}

	// Wait for the actual asynchronous job so completion and its console audit
	// are verified before either replica closes its database.
	deadline := time.Now().Add(30 * time.Second)
	for {
		var row adminOperationRow
		if err := s.configControlPlane.Select("id", "status", "error_code").First(&row, "id = ?", receipt.OperationID).Error; err != nil {
			t.Fatal(err)
		}
		if row.Status == adminOperationSucceeded {
			break
		}
		if row.Status == adminOperationFailed || time.Now().After(deadline) {
			t.Fatalf("backup job %s: %s", row.Status, row.ErrorCode)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := s.usage.db.Table(usageAdminAuditTable).Where("operation_id = ? AND principal_subject = ? AND principal_kind = ? AND outcome = ?", consoleStartBackup, "basic:admin", "console", "committed").Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("backup audit rows %d: %v", count, err)
	}
	// Even loss of the mount's replay evidence cannot authorize a second start.
	var entry consoleApproval
	if err := s.usage.db.First(&entry, "id = ?", p.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.configControlPlane.Where("operation = ? AND idempotency_key = ?", p.Operation, entry.ReplayKey).Delete(&adminIdempotencyRow{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.usage.db.Model(&entry).Updates(map[string]any{"state": "applying", "proposal": string(original), "status": 0}).Error; err != nil {
		t.Fatal(err)
	}
	if response := apply(replica, "admin", true); response.Code != 503 || countBackups() != 1 {
		t.Fatalf("unknown outcome: %d", response.Code)
	}

}
