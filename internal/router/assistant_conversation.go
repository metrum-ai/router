// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/rand"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"net/http"
	"time"
)

type assistantConversation struct {
	ID         string `gorm:"primaryKey"`
	Subject    string `gorm:"not null;uniqueIndex:assistant_owner"`
	Domain     string `gorm:"not null;uniqueIndex:assistant_owner"`
	Lease      string `gorm:"not null;default:''"`
	ReadOnly   bool
	Revision   int64
	LeaseUntil time.Time
	CreatedAt  time.Time
	LastActive time.Time `gorm:"not null"`
	ExpiresAt  time.Time `gorm:"not null;index"`
}

type assistantTranscript struct {
	ThreadID     string                `gorm:"primaryKey"`
	Sequence     int64                 `gorm:"primaryKey;autoIncrement:false"`
	Event        []byte                `gorm:"not null"`
	Conversation assistantConversation `gorm:"foreignKey:ThreadID;constraint:OnDelete:CASCADE"`
}

type assistantAgentState struct {
	ThreadID     string `gorm:"primaryKey"`
	Backend      string `gorm:"not null"`
	Checkpoint   []byte
	Native       []byte
	Conversation assistantConversation `gorm:"foreignKey:ThreadID;constraint:OnDelete:CASCADE"`
}

func deleteAssistantConversations(tx, selection *gorm.DB) error {
	var removed []assistantConversation
	if err := selection.Clauses(clause.Returning{}).Delete(&removed).Error; err != nil {
		return err
	}
	for _, old := range removed {
		if err := insertAdminAuditUsageTx(tx, AdminAuditRecord{PrincipalSubject: old.Subject, Domain: old.Domain, Object: old.ID, Action: "delete"}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) handleAssistantThread(w http.ResponseWriter, r *http.Request, sub adminAuthSubject) {
	if s.usage == nil || s.usage.db == nil {
		http.Error(w, "Conversation storage unavailable", http.StatusServiceUnavailable)
		return
	}
	db := s.usage.db.WithContext(r.Context()).Session(&gorm.Session{Logger: logger.Discard})
	var thread assistantConversation
	err := db.Transaction(func(tx *gorm.DB) error {
		owner := func() *gorm.DB { return tx.Where("subject = ? AND domain = ?", sub.subject, sub.domain) }
		now := time.Now().UTC()
		remove := owner()
		if r.Method != http.MethodDelete {
			remove = remove.Where("expires_at <= ?", now)
		}
		if err := deleteAssistantConversations(tx, remove); err != nil {
			return err
		}
		if r.Method == http.MethodDelete {
			return nil
		}
		retention, err := time.ParseDuration(s.cfg.Server.AdminReports.Assistant.IdleRetention)
		if err != nil {
			return err
		}
		candidate := assistantConversation{ID: "ct_" + rand.Text(), Subject: sub.subject, Domain: sub.domain, LastActive: now, ExpiresAt: now.Add(retention)}
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "subject"}, {Name: "domain"}}, DoUpdates: clause.AssignmentColumns([]string{"last_active", "expires_at"})}).Create(&candidate).Error; err != nil {
			return err
		}
		return owner().Take(&thread).Error
	})
	if err != nil {
		http.Error(w, "Conversation storage unavailable", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"threadId": thread.ID, "readOnly": thread.ReadOnly})
}

const conversationMigrationScope = "assistant-conversations"

func ConversationMigrationRunner(cfg UsageDBConfig) (*migrationRunner, func() error, error) {
	return openUsageMigrationRunner(cfg, newConversationMigrationRunner)
}

func newConversationMigrationRunner(db *gorm.DB) (*migrationRunner, error) {
	migration := FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026111630, Scope: conversationMigrationScope, Name: "isolated assistant conversations", Release: "5.1.0", SchemaVersion: 1,
		Checksum: MigrationChecksum("assistant-conversations.v1"), Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey: "assistant-conversations.create.v1@createAssistantConversationTables", PostconditionKey: "assistant-conversations.verify.v1@verifyAssistantConversationTables",
		ExecutionMode: "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply: createAssistantConversationTables, Verify: verifyAssistantConversationTables,
	})
	return NewMigrationRunner(db, conversationMigrationScope, MigrationCompatibility{MinSchema: 0, MaxSchema: 1}, []MigrationDefinition{migration})
}

func prepareConversationStore(db *gorm.DB, policy string) error {
	runner, err := newConversationMigrationRunner(db)
	if err != nil {
		return err
	}
	if policy == usageDBMigrationPolicyAutoSafe {
		return runner.ApplyPending("router-startup")
	}
	status, err := runner.StatusReadOnly()
	if err != nil {
		return err
	}
	if status.State != "current" || !status.Compatible {
		return errors.New("apply the assistant-conversations migration before enabling the assistant")
	}
	return nil
}

func createAssistantConversationTables(tx *gorm.DB) error {
	return tx.AutoMigrate(&assistantConversation{}, &assistantTranscript{}, &assistantAgentState{})
}

func verifyAssistantConversationTables(tx *gorm.DB) error {
	for _, model := range []any{&assistantConversation{}, &assistantTranscript{}, &assistantAgentState{}} {
		if !tx.Migrator().HasTable(model) {
			return errors.New("assistant conversation schema is incomplete")
		}
	}
	if !tx.Migrator().HasIndex(&assistantConversation{}, "assistant_owner") {
		return errors.New("assistant owner index is missing")
	}
	return nil
}

func purgeIdleConversations(db *gorm.DB, now time.Time) error {
	return db.Transaction(func(tx *gorm.DB) error {
		expired := tx.Model(&assistantConversation{}).Select("id").Where("expires_at <= ?", now).Order("expires_at").Limit(256)
		return deleteAssistantConversations(tx, tx.Where("expires_at <= ? AND id IN (?)", now, expired))
	})
}

func startConversationRetention(db *gorm.DB, interval time.Duration) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				sweepCtx, stop := context.WithTimeout(ctx, 5*time.Second)
				_ = purgeIdleConversations(db.WithContext(sweepCtx), now.UTC())
				stop()
			}
		}
	}()
	return func() { cancel(); <-done }
}
