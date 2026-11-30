// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fergusstrange/embedded-postgres/v2/eptest"
	"gorm.io/gorm"
)

func TestAssistantConversationStateAcrossReplicas(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			cfg := UsageDBConfig{Driver: driver}
			if driver == "sqlite" {
				cfg.Path = filepath.Join(t.TempDir(), "usage.sqlite")
			} else {
				cfg.DSN = eptest.Start(t).ConnectionURL()
			}
			verifyConversationReplicas(t, cfg)
		})
	}
}

func verifyConversationReplicas(t *testing.T, cfg UsageDBConfig) {
	t.Helper()
	open := func() *Service {
		runner, closeDB, err := ConversationMigrationRunner(cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = closeDB() })
		if err := runner.ApplyPending("test"); err != nil {
			t.Fatal(err)
		}
		return &Service{usage: &usageStore{db: runner.db}}
	}
	first := open()
	owner := adminAuthSubject{domain: "one", subject: "operator"}
	const id = "ct_fixture"
	if err := first.usage.db.Create(&assistantConversation{ID: id, Subject: owner.subject, Domain: owner.domain, ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	turn, err := first.claimAssistantTurn(t.Context(), owner, id, "Remember label blue", time.Minute, "embedded")
	if err != nil {
		t.Fatal(err)
	}
	second := open()
	_, err = second.claimAssistantTurn(t.Context(), owner, id, "overlap", time.Minute, "embedded")
	if !errors.Is(err, errAssistantThreadBusy) {
		t.Fatalf("overlapping claim: %v", err)
	}
	foreign := owner
	foreign.domain = "two"
	_, err = second.claimAssistantTurn(t.Context(), foreign, id, "private", time.Minute, "embedded")
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("foreign domain: %v", err)
	}
	secret := "synthetic one-time output"
	if err := turn.Set(t.Context(), id, []byte("checkpoint fixture")); err != nil {
		t.Fatal(err)
	}
	saved, found, err := turn.Get(t.Context(), id)
	if err != nil || !found || string(saved) != "checkpoint fixture" {
		t.Fatal("native checkpoint unavailable", err)
	}
	turn.providerKeyEnv = "ROUTER_TEST_CONVERSATION_PROVIDER_KEY"
	t.Setenv(turn.providerKeyEnv, "fixture-private-value")
	for _, pair := range [][2]string{{"checkpoint", "fixture-private-value"}, {"fixture-private-value", "checkpoint"}} {
		if err := turn.Set(t.Context(), pair[0], []byte(pair[1])); !errors.Is(err, errAssistantCheckpoint) {
			t.Fatal("accepted provider credential in native checkpoint")
		}
	}
	turn.result("rotateCaller", map[string]string{"token": secret}, "")
	if err := turn.Set(t.Context(), id, []byte(secret)); !errors.Is(err, errAssistantCheckpoint) {
		t.Fatal("accepted opaque native checkpoint after a private tool result")
	}
	providerKey := "synthetic provider credential"
	answer, err := conversationText("The label is blue. "+providerKey, providerKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := turn.settle(answer, time.Hour); err != nil {
		t.Fatal(err)
	}
	var row assistantTranscript
	if err := second.usage.db.Where("thread_id = ?", id).Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	var state assistantAgentState
	if err := second.usage.db.Where("thread_id = ?", id).Take(&state).Error; err != nil {
		t.Fatal(err)
	}
	for _, raw := range [][]byte{row.Event, state.Checkpoint} {
		if bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte(providerKey)) {
			t.Fatal("credential reached storage")
		}
	}
	if !bytes.Contains(row.Event, []byte("[redacted]")) {
		t.Fatal("redaction marker missing")
	}
	next, err := second.claimAssistantTurn(t.Context(), owner, id, "Which label?", time.Minute, "embedded")
	if err != nil || len(next.History) != 3 || !strings.Contains(next.History[1].Content, "blue") {
		t.Fatal("follow-up lost settled history", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go next.watch(ctx, cancel, func() bool { return true })
	next.release()
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("run did not observe stop")
	}
	if err := next.settle("stale", time.Hour); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("stale completion: %v", err)
	}
}

func TestPiCheckpointSecretToolResult(t *testing.T) {
	const raw = "{\"type\":\"session\",\"version\":3,\"id\":\"one\"}\n" +
		"{\"type\":\"message\",\"message\":{\"role\":\"toolResult\",\"toolName\":\"rotateCaller\",\"content\":[{\"type\":\"text\",\"text\":\"secret result fixture\"}],\"details\":{\"token\":\"private fixture\"}}}\n"
	safe, err := safePiCheckpoint([]byte(raw), nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(safe, []byte("secret result fixture")) || bytes.Contains(safe, []byte("private fixture")) || !bytes.Contains(safe, []byte("[redacted]")) {
		t.Fatal("secret tool result persisted")
	}
	if _, err := safePiCheckpoint([]byte(`{"type":"session","version":1}`), nil); !errors.Is(err, errAssistantCheckpoint) {
		t.Fatal("accepted unknown session version")
	}
}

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

func TestRestoredCardsKeepOnlyAuthoritativeRecordID(t *testing.T) {
	for _, tc := range []struct{ name, field string }{{"request_input", "form_id"}, {"proposal", "proposal_id"}} {
		var turn assistantSessionTurn
		id := strings.Repeat("a", 64)
		value := map[string]string{tc.field: id, "state": "pending", "answer": "fixture secret", "token": "one-time"}
		if !turn.reference(tc.name, value) {
			t.Fatal("missing card reference")
		}
		raw := turn.Stored.Results[0].Value
		if string(raw) != `{"`+tc.field+`":"`+id+`"}` {
			t.Fatal("persisted additional card data")
		}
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

func TestConversationCompactionKeepsRecentTurns(t *testing.T) {
	db, err := openTestUsageStorePath(filepath.Join(t.TempDir(), "usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := prepareConversationStore(db.db, usageDBMigrationPolicyAutoSafe); err != nil {
		t.Fatal(err)
	}
	s := &Service{usage: db}
	owner := adminAuthSubject{subject: "operator", domain: "tenant"}
	const id = "ct_compaction"
	if err := db.db.Create(&assistantConversation{ID: id, Subject: owner.subject, Domain: owner.domain, ExpiresAt: time.Now().Add(time.Hour)}).Error; err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 20; i++ {
		question := fmt.Sprintf("question %d", i)
		turn, err := s.claimAssistantTurn(t.Context(), owner, id, question, time.Minute, "embedded")
		if err != nil {
			t.Fatal(err)
		}
		if err := turn.progress(); err != nil {
			t.Fatal(err)
		}
		if err := turn.settle(strings.Repeat("a", 4000), time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	var rows []assistantTranscript
	if err := db.db.Where("thread_id = ?", id).Order("sequence").Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 16 || rows[0].Sequence != 5 || rows[15].Sequence != 20 {
		t.Fatalf("unexpected transcript retention after 20 turns: %d rows", len(rows))
	}
	var state assistantAgentState
	if err := db.db.Where("thread_id = ?", id).Take(&state).Error; err != nil {
		t.Fatal(err)
	}
	if len(state.Checkpoint) > assistantHistoryCap || bytes.Contains(state.Checkpoint, []byte(`"question 1"`)) || !bytes.Contains(state.Checkpoint, []byte(`"question 20"`)) {
		t.Fatal("checkpoint compaction failed to preserve the newest context within the cap")
	}
}

func TestConversationEventJournal(t *testing.T) {
	turn := assistantSessionTurn{ID: "ct_fixture", Sequence: 2, Stored: assistantStoredTurn{Question: "remember blue"}}
	turn.journalProgress(false)
	turn.Stored.Answer = "Blue.\n"
	turn.journalProgress(false)
	prefix, err := json.Marshal(turn.journal.frames)
	if err != nil {
		t.Fatal(err)
	}
	turn.journalProtocol("TOOL_CALL_ARGS", map[string]any{"toolCallId": "fixture-private-tool-1", "delta": "private argument"})
	turn.journalProtocol("TOOL_CALL_RESULT", map[string]any{"toolCallId": "fixture-private-tool-1", "content": "private result"})
	turn.result("dangerousFixture", map[string]string{"value": "private result"}, "")
	turn.Stored.Answer += "Remembered."
	turn.journalProgress(true)
	raw, err := json.Marshal(turn.journal.frames)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(raw, prefix[:len(prefix)-1]) || bytes.Contains(raw, []byte("private")) || !bytes.Contains(raw, []byte("[redacted]")) {
		t.Fatal("journal rewrote previous frames or retained private fields")
	}
	got, err := decodeAssistantTranscript(raw)
	if err != nil || got.Question != turn.Stored.Question || got.Answer != turn.Stored.Answer || len(got.Results) != 1 {
		t.Fatal("event replay lost content", err)
	}
	prior, err := decodeAssistantTranscript([]byte(`{"question":"older","answer":"snapshot"}`))
	if err != nil || prior.Question != "older" || prior.Answer != "snapshot" {
		t.Fatal("previously stored turn unreadable", err)
	}
}

func TestConversationJournalReservesFinalAnswer(t *testing.T) {
	turn := assistantSessionTurn{ID: "ct_large", Sequence: 1, Stored: assistantStoredTurn{Question: "status?"}}
	turn.journalProgress(false)
	for turn.journal.append("CUSTOM", map[string]any{"name": "fixture", "value": strings.Repeat("x", 4096)}, assistantTranscriptBytes/2) {
	}
	turn.Stored.Answer = strings.Repeat("a", assistantHistoryCap/2)
	turn.journalProgress(true)
	raw, err := json.Marshal(turn.journal.frames)
	if err != nil || len(raw) > assistantTranscriptBytes || !turn.journal.finished {
		t.Fatal("journal exhausted terminal capacity", err)
	}
	stored, err := decodeAssistantTranscript(raw)
	if err != nil || stored.Answer != turn.Stored.Answer {
		t.Fatal("final answer lost at cap", err)
	}
}
