// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"path/filepath"
	"testing"
	"time"
)

func TestConversationMigrationRequiresExplicitEnablement(t *testing.T) {
	db, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, model := range []any{&assistantConversation{}, &assistantTranscript{}, &assistantAgentState{}} {
		if db.db.Migrator().HasTable(model) {
			t.Fatal("ordinary usage migrations created assistant tables")
		}
	}
	if err := prepareConversationStore(db.db, usageDBMigrationPolicyValidate); err == nil {
		t.Fatal("validation created missing schema")
	}
	if err := prepareConversationStore(db.db, usageDBMigrationPolicyAutoSafe); err != nil {
		t.Fatal(err)
	}
	if err := prepareConversationStore(db.db, usageDBMigrationPolicyValidate); err != nil {
		t.Fatal(err)
	}
}
func TestAssistantIdleSweepWithoutBrowser(t *testing.T) {
	db, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := applyUsageAdminAuditMigration(db.db); err != nil {
		t.Fatal(err)
	}
	if err := prepareConversationStore(db.db, usageDBMigrationPolicyAutoSafe); err != nil {
		t.Fatal(err)
	}
	expired := assistantConversation{ID: "ct_expired", Subject: "operator", Domain: "tenant", ExpiresAt: time.Now().Add(-time.Hour)}
	if err := db.db.Create(&expired).Error; err != nil {
		t.Fatal(err)
	}
	stop := startConversationRetention(db.db, 10*time.Millisecond)
	defer stop()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	for {
		var count int64
		if err := db.db.Model(&assistantConversation{}).Where("id = ?", expired.ID).Count(&count).Error; err != nil {
			t.Fatal(err)
		}
		if count == 0 {
			return
		}
		select {
		case <-timer.C:
			t.Fatal("idle sweep did not purge the conversation")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
