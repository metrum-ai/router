// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"net/http"
	"time"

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
	Vault        []byte
	Expires      int64 `gorm:"index:idx_input_expiry"`
}

func (assistantInputRecord) TableName() string { return "router_assistant_inputs" }

func AssistantInputMigrationRunner(cfg UsageDBConfig) (*migrationRunner, func() error, error) {
	return openUsageMigrationRunner(cfg, newInputFormRunner)
}
func newInputFormRunner(db *gorm.DB) (*migrationRunner, error) {
	return NewMigrationRunner(db, "assistant-inputs", MigrationCompatibility{MinSchema: 0, MaxSchema: 1}, []MigrationDefinition{inputFormMigration()})
}
func (s *Service) mountInputForms() error {
	runner, err := newInputFormRunner(s.usage.db)
	if err != nil {
		return err
	}
	if s.cfg.Server.UsageDB.MigrationPolicy == usageDBMigrationPolicyAutoSafe {
		if err := runner.ApplyPending("router-startup"); err != nil {
			return err
		}
	}
	status, err := runner.StatusReadOnly()
	s.consoleWrites.inputReady = err == nil && status.State == "current" && status.Compatible && verifyInputTable(s.usage.db) == nil
	return nil
}
func inputFormMigration() MigrationDefinition {
	return FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026112902, Scope: "assistant-inputs", Name: "durable console input forms", Release: "2026.11", Checksum: MigrationChecksum("assistant-inputs.v1"), SchemaVersion: 1, Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey: "input.apply.v1@createInputTable", PostconditionKey: "input.schema.v1@verifyInputTable", ExecutionMode: "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply: createInputTable, Verify: verifyInputTable,
	})
}
func createInputTable(db *gorm.DB) error { return db.Migrator().CreateTable(&assistantInputRecord{}) }
func verifyInputTable(db *gorm.DB) error {
	m := db.Migrator()
	for _, key := range []string{"ID", "Scope", "Subject", "Source", "Issuer", "Domain", "TargetDomain", "Request", "Revision", "State", "ProposalID", "Vault", "Expires"} {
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

func (s *Service) ownedInputForms(r *http.Request, owner consoleWriteBinding) *gorm.DB {
	return s.usage.db.WithContext(r.Context()).Model(&assistantInputRecord{}).Where("scope = ? AND subject = ? AND source = ? AND issuer = ? AND domain = ?", s.cfg.Server.ConfigSource.RuntimeScope, owner.subject, owner.source, owner.issuer, owner.domain)
}
func expireInputForms(q *gorm.DB, now time.Time) error {
	return q.Session(&gorm.Session{}).Where("state = ? AND expires <= ?", "pending", now.UnixMilli()).Update("state", "expired").Error
}

func (s *Service) insertInputForm(r *http.Request, row assistantInputRecord, now time.Time) error {
	return s.usage.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		if tx.Dialector.Name() == "postgres" {
			if err := tx.Exec("LOCK TABLE router_assistant_inputs IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
				return err
			}
		}
		ids := tx.Model(&assistantInputRecord{}).Select("id").Where("scope = ? AND expires <= ?", row.Scope, now.Add(-24*time.Hour).UnixMilli()).Order("expires").Limit(256)
		if err := tx.Where("id IN (?)", ids).Delete(&assistantInputRecord{}).Error; err != nil {
			return err
		}
		var count int64
		if err := tx.Model(&assistantInputRecord{}).Where("scope = ?", row.Scope).Count(&count).Error; err != nil {
			return err
		}
		if count >= 4096 {
			return unavailableTool
		}
		if err := tx.Model(&assistantInputRecord{}).Where("scope = ? AND subject = ? AND source = ? AND issuer = ? AND domain = ? AND state = ? AND expires > ?", row.Scope, row.Subject, row.Source, row.Issuer, row.Domain, "pending", now.UnixMilli()).Count(&count).Error; err != nil {
			return err
		}
		if count >= 32 {
			return unavailableTool
		}
		return tx.Create(&row).Error
	})
}

func (s *Service) pruneInputForms(now time.Time) (int64, error) {
	db := s.usage.db
	scope := s.cfg.Server.ConfigSource.RuntimeScope
	current := db.Model(&consoleApproval{}).Select("id").Where("scope = ? AND expires > ? AND state IN ?", scope, now.UnixMilli(), []string{"pending", "applying"})
	abandoned := db.Model(&assistantInputRecord{}).Select("id").Where("scope = ? AND vault IS NOT NULL AND proposal_id NOT IN (?)", scope, current).Limit(256)
	cleared := db.Model(&assistantInputRecord{}).Where("id IN (?)", abandoned).Update("vault", nil)
	if cleared.Error != nil {
		return 0, cleared.Error
	}
	stale := db.Model(&assistantInputRecord{}).Select("id").Where("scope = ? AND expires <= ?", scope, now.Add(-24*time.Hour).UnixMilli()).Order("expires").Limit(256)
	removed := db.Where("id IN (?)", stale).Delete(&assistantInputRecord{})
	return cleared.RowsAffected + removed.RowsAffected, removed.Error
}
