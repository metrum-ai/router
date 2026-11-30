// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"path/filepath"
	"testing"
)

func TestAssistantInputMigrationSQLite(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "fresh"
		if legacy {
			name = "legacy"
		}
		t.Run(name, func(t *testing.T) {
			runner, closeDB, err := AssistantInputMigrationRunner(UsageDBConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "forms.sqlite")})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = closeDB() })
			testAssistantInputMigration(t, runner, legacy)
		})
	}
}

func TestAssistantInputMigrationPostgres(t *testing.T) {
	for _, name := range []string{"fresh", "legacy"} {
		t.Run(name, func(t *testing.T) {
			db, closeDB, _ := configAdminPostgresTestDB(t)
			t.Cleanup(closeDB)
			runner, err := newInputFormRunner(db)
			if err != nil {
				t.Fatal(err)
			}
			testAssistantInputMigration(t, runner, name == "legacy")
		})
	}
}

func testAssistantInputMigration(t *testing.T, runner *migrationRunner, legacy bool) {
	t.Helper()
	db := runner.db
	status, err := runner.Status()
	if err != nil || len(status.Pending) != 2 || db.Migrator().HasTable(&assistantInputRecord{}) {
		t.Fatalf("initial migration status: %v, pending %d", err, len(status.Pending))
	}
	row := assistantInputRecord{ID: "preview", State: "expired", Request: `{"operation":"putProvider"}`, Revision: "rev-2"}
	if legacy {
		first, err := NewMigrationRunner(db, "assistant-inputs", MigrationCompatibility{MinSchema: 0, MaxSchema: 1}, []MigrationDefinition{inputFormMigration()})
		if err != nil {
			t.Fatal(err)
		}
		if err := first.ApplyPending("test"); err != nil {
			t.Fatal(err)
		}
		columnType := "BLOB"
		if db.Dialector.Name() == "postgres" {
			columnType = "BYTEA"
		}
		if err := db.Exec("ALTER TABLE router_assistant_inputs ADD COLUMN vault " + columnType).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		if err := db.Model(&row).UpdateColumn("vault", []byte{1, 2, 3}).Error; err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := runner.ApplyPending("test"); err != nil {
			t.Fatal(err)
		}
	}
	status, err = runner.Verify()
	if err != nil || !status.Compatible || status.State != "current" || status.SchemaVersion != 2 || len(status.Entries) != 2 {
		t.Fatalf("verify: %v, state %s schema %d entries %d", err, status.State, status.SchemaVersion, len(status.Entries))
	}
	if err := verifyReferenceOnlyInputs(db); err != nil {
		t.Fatal(err)
	}
	if legacy {
		var got assistantInputRecord
		if err := db.Where("id = ?", row.ID).Take(&got).Error; err != nil || got != row {
			t.Fatal("form metadata was lost", err)
		}
	}
}
