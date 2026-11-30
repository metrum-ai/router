// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"path/filepath"
	"testing"
)

func TestAssistantApprovalMigration(t *testing.T) {
	cfg := UsageDBConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "usage.db")}
	openRunner := func() *migrationRunner {
		t.Helper()
		r, closeDB, err := AssistantApprovalMigrationRunner(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = closeDB() })
		return r
	}
	r := openRunner()
	status, err := r.Status()
	if err != nil || status.State != "pending" || status.Scope != "assistant-approvals" || len(status.Pending) != 1 || status.Pending[0].ID != 2026112901 {
		t.Fatalf("initial approval migration status %v, error %v", status, err)
	}
	if r.db.Migrator().HasTable(&consoleApproval{}) {
		t.Fatal("checking status created the application table")
	}
	if err := r.ApplyPending("operator"); err != nil {
		t.Fatal(err)
	}
	approval := consoleApproval{ID: "reviewed", Scope: "first", Subject: "basic:operator", Domain: "*", State: "pending", ReplayKey: "request-id"}
	if err := r.db.Create(&approval).Error; err != nil {
		t.Fatal(err)
	}
	r = openRunner()
	if err := r.ApplyPending("second-operator"); err != nil {
		t.Fatal(err)
	}
	status, err = r.Verify()
	if err != nil || status.State != "current" || status.SchemaVersion != 1 || len(status.Entries) != 1 {
		t.Fatalf("approval migration verification %v, error %v", status, err)
	}
	var stored consoleApproval
	if err := r.db.First(&stored, "id = ?", approval.ID).Error; err != nil || stored != approval {
		t.Fatalf("reapplying migration changed an existing approval (%v)", err)
	}
	if err := r.db.Migrator().DropIndex(&consoleApproval{}, "idx_approval_owner"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Verify(); err == nil {
		t.Fatal("verified an approval store missing its owner index")
	}
}
