// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"

	"gorm.io/gorm"
)

// Persist only the canonical, reviewed operation. Browser credentials, model
// output and mutation responses never enter this record.
type consoleApproval struct {
	ID           string `gorm:"primaryKey"`
	Scope        string `gorm:"index:idx_approval_owner"`
	Subject      string `gorm:"index:idx_approval_owner"`
	Source       string `gorm:"index:idx_approval_owner"`
	Issuer       string `gorm:"index:idx_approval_owner"`
	Domain       string `gorm:"index:idx_approval_owner"`
	TargetDomain string
	Proposal     string
	ReplayKey    string
	State        string
	Status       int
	Expires      int64 `gorm:"index:idx_approval_expiry;index:idx_approval_owner"`
}

func (consoleApproval) TableName() string { return "router_assistant_approvals" }

func AssistantApprovalMigrationRunner(cfg UsageDBConfig) (*migrationRunner, func() error, error) {
	return openUsageMigrationRunner(cfg, newApprovalRunner)
}
func newApprovalRunner(db *gorm.DB) (*migrationRunner, error) {
	const scope = "assistant-approvals"
	d := FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026112901, Scope: scope, Name: "exact console approvals", Release: "2026.11",
		Checksum: MigrationChecksum("assistant-approvals.v1"), SchemaVersion: 1, Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey:       "approval.apply.v1@createApprovalTable",
		PostconditionKey: "approval.schema.v1@verifyApprovalTable",
		ExecutionMode:    "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply: createApprovalTable, Verify: verifyApprovalTable,
	})
	return NewMigrationRunner(db, scope, MigrationCompatibility{MinSchema: 0, MaxSchema: 1}, []MigrationDefinition{d})
}
func createApprovalTable(db *gorm.DB) error { return db.Migrator().CreateTable(&consoleApproval{}) }
func verifyApprovalTable(db *gorm.DB) error {
	for _, field := range []string{"ID", "Scope", "Subject", "Source", "Issuer", "Domain", "TargetDomain", "Proposal", "ReplayKey", "State", "Status", "Expires"} {
		if !db.Migrator().HasColumn(&consoleApproval{}, field) {
			return errors.New("incomplete assistant approvals schema")
		}
	}
	for _, idx := range []string{"idx_approval_owner", "idx_approval_expiry"} {
		if !db.Migrator().HasIndex(&consoleApproval{}, idx) {
			return errors.New("incomplete assistant approval indexes")
		}
	}
	return nil
}
