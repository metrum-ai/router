// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestAssistantInputReferenceMigration(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "preview.sqlite")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	first, err := NewMigrationRunner(db, "assistant-inputs", MigrationCompatibility{MinSchema: 0, MaxSchema: 1}, []MigrationDefinition{inputFormMigration()})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.ApplyPending("test"); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("ALTER TABLE router_assistant_inputs ADD COLUMN vault BLOB").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO router_assistant_inputs (id,state,vault) VALUES ('preview','expired',?)", []byte{1, 2, 3}).Error; err != nil {
		t.Fatal(err)
	}
	current, err := newInputFormRunner(db)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := current.ApplyPending("test"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := current.Verify(); err != nil {
		t.Fatal(err)
	}
	if db.Migrator().HasColumn(&assistantInputRecord{}, "vault") {
		t.Fatal("obsolete credential column survived migration")
	}
	var row assistantInputRecord
	if err := db.Where("id = ?", "preview").Take(&row).Error; err != nil || row.State != "expired" {
		t.Fatal("form metadata was lost", err)
	}
}

func TestAssistantSecretControlCannotCreateDurableProposal(t *testing.T) {
	field := assistantFormField{Name: "credential", Type: "secret"}
	raw := json.RawMessage(`"private-input-canary"`)
	if _, code := field.value(raw); code != "" {
		t.Fatal("private control rejected transient input")
	}
	schema := assistantFormSchema{Fields: []assistantFormField{field}}
	body, problems := schema.validate(map[string]json.RawMessage{field.Name: raw})
	if body != nil || problems["form"] != "private-input-required" {
		t.Fatal("private input entered a persistable proposal")
	}
}
