// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"crypto/rand"
	"net/http"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type assistantConversation struct {
	ID         string `gorm:"primaryKey"`
	Subject    string `gorm:"not null;uniqueIndex:assistant_owner"`
	Domain     string `gorm:"not null;uniqueIndex:assistant_owner"`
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
		candidate := assistantConversation{ID: rand.Text(), Subject: sub.subject, Domain: sub.domain, LastActive: now, ExpiresAt: now.Add(retention)}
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
	writeJSON(w, http.StatusOK, map[string]string{"threadId": thread.ID})
}
