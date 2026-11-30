// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"

	"gorm.io/gorm"
)

// Only reviewed descriptors and identifiers persist. Browser submissions and
// secret values must never be serialized into the request descriptor.
type assistantInputRecord struct {
	ID           string `gorm:"primaryKey"`
	Scope        string `gorm:"index:idx_input_owner"`
	Subject      string `gorm:"index:idx_input_owner"`
	Source       string `gorm:"index:idx_input_owner"`
	Issuer       string `gorm:"index:idx_input_owner"`
	Domain       string `gorm:"index:idx_input_owner"`
	TargetDomain string
	Request      string
	Revision     string
	State        string
	ProposalID   string
	Expires      int64 `gorm:"index:idx_input_expiry"`
}

func (assistantInputRecord) TableName() string { return "router_assistant_inputs" }

func AssistantInputMigrationRunner(cfg UsageDBConfig) (*migrationRunner, func() error, error) {
	return openUsageMigrationRunner(cfg, newInputFormRunner)
}
func newInputFormRunner(db *gorm.DB) (*migrationRunner, error) {
	return NewMigrationRunner(db, "assistant-inputs", MigrationCompatibility{MinSchema: 0, MaxSchema: 2}, []MigrationDefinition{inputFormMigration(), inputReferenceMigration()})
}
func inputFormMigration() MigrationDefinition {
	return FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026112902, Scope: "assistant-inputs", Name: "durable console input forms", Release: "2026.11", Checksum: MigrationChecksum("assistant-inputs.v1"), SchemaVersion: 1, Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey: "input.apply.v1@createInputTable", PostconditionKey: "input.schema.v1@verifyInputTable", ExecutionMode: "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply: createInputTable, Verify: verifyInputTable,
	})
}

// Remove credential custody from databases initialized by an earlier preview.
func inputReferenceMigration() MigrationDefinition {
	return FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026112903, Scope: "assistant-inputs", Name: "reference-only console inputs", Release: "2026.11",
		Checksum: MigrationChecksum("assistant-inputs.refs.v2"), SchemaVersion: 2, Transactional: true,
		MaintenanceMode: "online", RollbackClass: "restore-required", Dependencies: []int{2026112902},
		HandlerKey: "input.refs.v2@removeInputVault", PostconditionKey: "input.refs.v2@verifyReferenceOnlyInputs",
		ExecutionMode: "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply:  removeInputVault,
		Verify: verifyReferenceOnlyInputs,
	})
}

func removeInputVault(db *gorm.DB) error {
	if db.Migrator().HasColumn(&assistantInputRecord{}, "vault") {
		return db.Exec("ALTER TABLE router_assistant_inputs DROP COLUMN vault").Error
	}
	return nil
}

func verifyReferenceOnlyInputs(db *gorm.DB) error {
	if err := verifyInputTable(db); err != nil {
		return err
	}
	if db.Migrator().HasColumn(&assistantInputRecord{}, "vault") {
		return errors.New("obsolete assistant input credential column remains")
	}
	return nil
}

func createInputTable(db *gorm.DB) error { return db.Migrator().CreateTable(&assistantInputRecord{}) }
func verifyInputTable(db *gorm.DB) error {
	m := db.Migrator()
	for _, key := range []string{"ID", "Scope", "Subject", "Source", "Issuer", "Domain", "TargetDomain", "Request", "Revision", "State", "ProposalID", "Expires"} {
		if !m.HasColumn(&assistantInputRecord{}, key) {
			return errors.New("incomplete assistant input table")
		}
	}
	for _, key := range []string{"idx_input_owner", "idx_input_expiry"} {
		if !m.HasIndex(&assistantInputRecord{}, key) {
			return errors.New("incomplete assistant input indexes")
		}
	}
	return nil
}
