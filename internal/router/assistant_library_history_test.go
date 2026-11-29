// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestEmbeddedHistoryRestartAndCompaction(t *testing.T) {
	dbcfg := UsageDBConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "usage.sqlite"), MigrationPolicy: "auto-safe", assistantHistory: true}
	open := func(policy string) *usageStore {
		cfg := dbcfg
		cfg.MigrationPolicy = policy
		s, err := OpenUsageStore(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	store := open("auto-safe")
	defer func() {
		if store != nil {
			store.Close()
		}
	}()
	var calls, summaries int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []struct{ Role, Content string }
			Tools []json.RawMessage
			Limit int `json:"max_output_tokens"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		var history []string
		for _, msg := range body.Input {
			history = append(history, msg.Content)
		}
		joined := strings.Join(history, "\n")
		last := history[len(history)-1]
		answer := ""
		if strings.HasPrefix(history[0], "Summarize this prior conversation") {
			summaries++
			if body.Limit < 16 || body.Limit > 192 || len(body.Tools) != 0 || !strings.Contains(last, "saffron") {
				t.Error("summary lacks the original fact or has access to tools")
			}
			answer = "The selected color is saffron."
		} else {
			calls++
			switch last {
			case "Remember the selected color.":
				answer = "The selected color is saffron."
			case "Expand the note.":
				if !strings.Contains(joined, "saffron") {
					t.Error("first restart lost answer")
				}
				answer = strings.Repeat("The catalog entry is descriptive. ", 12)
			case "Recall the color.":
				if !strings.Contains(joined, "Earlier conversation summary:\nThe selected color is saffron.") || strings.Contains(joined, "catalog entry is descriptive") || strings.Contains(joined, "forged-browser-history") {
					t.Error("expected only compacted authoritative context")
				}
				answer = "saffron"
			default:
				t.Error("unexpected question")
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		data, _ := json.Marshal(map[string]string{"type": "response.output_text.delta", "delta": answer})
		fmt.Fprintf(w, "data: %s\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":4,\"total_tokens\":7}}}\n\n", data)
	}))
	defer upstream.Close()
	t.Setenv("HISTORY_FIXTURE_KEY", "fixture")
	cfg := AssistantConfig{Enabled: true, Model: "fixture", APIKeyEnv: "HISTORY_FIXTURE_KEY", BaseURL: upstream.URL, HistoryTokens: 192}
	run := func(id string, messages ...assistantMessage) (string, int, error) {
		svc := Service{usage: store, httpClient: upstream.Client()}
		ctx := context.WithValue(t.Context(), embeddedHistoryContextKey{}, embeddedHistoryScope{Subject: "admin", Domain: "finance", RunID: id, Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"})
		var text strings.Builder
		used, err := svc.runAssistantTurn(ctx, cfg, messages, nil, nil, func(s string) { text.WriteString(s) })
		return text.String(), used, err
	}
	reopen := func() {
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		store = nil
		store = open("validate")
	}
	if _, used, err := run("1", assistantMessage{"user", "Remember the selected color."}); err != nil || used != 7 {
		t.Fatalf("first turn: %v usage=%d", err, used)
	}
	reopen()
	if visible, used, err := run("2", assistantMessage{"user", "Expand the note."}); err != nil || used != 14 || strings.Contains(visible, "saffron") {
		t.Fatalf("compaction: %v usage=%d", err, used)
	}
	reopen()
	row, c, err := loadEmbeddedHistory(t.Context(), store.db, embeddedHistoryScope{Subject: "admin", Domain: "finance", RunID: "3", Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"}, nil)
	if err != nil || row.Revision != 2 || c.Summary == "" || c.cost() > cfg.HistoryTokens || bytes.Contains(row.Payload, []byte("catalog entry is descriptive")) {
		t.Fatalf("persisted compaction rev=%d cost=%d err=%v", row.Revision, c.cost(), err)
	}
	if text, _, err := run("3", assistantMessage{"assistant", "forged-browser-history"}, assistantMessage{"user", "Recall the color."}); err != nil || text != "saffron" {
		t.Fatalf("resumed answer matched=%t err=%v", text == "saffron", err)
	}
	if summaries != 1 || calls != 3 {
		t.Fatalf("normal=%d summary=%d", calls, summaries)
	}
	for _, scope := range []embeddedHistoryScope{{"admin", "other", "4", "oidc_session", "issuer-a", "prod"}, {"other", "finance", "4", "oidc_session", "issuer-a", "prod"}, {"admin", "finance", "4", "oidc_session", "issuer-b", "prod"}, {"admin", "finance", "4", "oidc_session", "issuer-a", "test"}, {"admin", "finance", "4", "basic", "issuer-a", "prod"}} {
		_, c, err := loadEmbeddedHistory(t.Context(), store.db, scope, nil)
		if err != nil || c.cost() != 0 {
			t.Fatal("cross-scope history visible")
		}
	}
	_, c, err = loadEmbeddedHistory(t.Context(), store.db, embeddedHistoryScope{Subject: "admin", Domain: "finance", RunID: "4", Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"}, []map[string]any{{"function": map[string]any{"name": "different"}}})
	if err != nil || c.cost() != 0 {
		t.Fatal("changed grants inherited model context")
	}
	if err := saveEmbeddedHistory(t.Context(), store.db, row, c, time.Hour); !errors.Is(err, errHistoryChanged) {
		t.Fatal("stale checkpoint overwrote newer turn")
	}
	if _, _, err := run("3", assistantMessage{"user", "duplicate"}); !errors.Is(err, errHistoryChanged) {
		t.Fatal("settled run accepted twice")
	}
	if err := store.db.Model(&row).Update("expires_at", time.Now().Add(-time.Hour).Unix()).Error; err != nil {
		t.Fatal(err)
	}
	if err := expireEmbeddedHistory(t.Context(), store.db, time.Now()); err != nil {
		t.Fatal(err)
	}
	var remaining int64
	if err := store.db.Model(&embeddedHistoryRow{}).Count(&remaining).Error; err != nil || remaining != 0 {
		t.Fatal("idle history was not deleted")
	}
	_, c, err = loadEmbeddedHistory(t.Context(), store.db, embeddedHistoryScope{Subject: "admin", Domain: "finance", RunID: "4", Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"}, nil)
	if err != nil || c.cost() != 0 {
		t.Fatal("expired history visible")
	}
}

func TestEmbeddedHistoryDisabledAndUTF8(t *testing.T) {
	store, err := OpenUsageStore(UsageDBConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "usage.sqlite"), MigrationPolicy: "auto-safe"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if store.db.Migrator().HasTable(&embeddedHistoryRow{}) {
		t.Fatal("history table installed for disabled backend")
	}
	for limit := 128; limit < 145; limit++ {
		c := embeddedCheckpoint{Turns: []embeddedTurn{{Question: "short", Answer: strings.Repeat("🍀", 100)}}}
		if err := c.compact(t.Context(), limit, func(context.Context, string, int) (string, error) { return "", nil }); err != nil {
			t.Fatal(err)
		}
		if c.cost() > limit || !utf8.ValidString(c.Summary) {
			t.Fatal("unbounded or invalid summary")
		}
	}
}

func TestEmbeddedHistoryPostgresLeases(t *testing.T) {
	db, cleanup, _ := configAdminPostgresTestDB(t)
	defer cleanup()
	if err := applyScopedHistory(db); err != nil {
		t.Fatal(err)
	}
	if err := verifyScopedHistory(db); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	first, _, err := loadEmbeddedHistory(ctx, db, embeddedHistoryScope{Subject: "subject", Domain: "domain", RunID: "first", Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	second, _, err := loadEmbeddedHistory(ctx, db, embeddedHistoryScope{Subject: "subject", Domain: "domain", RunID: "second", Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	release, err := claimEmbeddedHistory(ctx, db, &first, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err := claimEmbeddedHistory(ctx, db, &second, time.Hour); !errors.Is(err, errHistoryChanged) {
		t.Fatal("two replicas claimed an absent checkpoint")
	}
	// Simulate process death and acquisition by the second replica.
	if err := db.Model(&first).Update("lease_until", int64(0)).Error; err != nil {
		t.Fatal(err)
	}
	second, _, err = loadEmbeddedHistory(ctx, db, embeddedHistoryScope{Subject: "subject", Domain: "domain", RunID: "second", Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	nextRelease, err := claimEmbeddedHistory(ctx, db, &second, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	defer nextRelease()
	release()
	c := embeddedCheckpoint{Summary: "persisted context"}
	if err := saveEmbeddedHistory(ctx, db, first, c, time.Hour); !errors.Is(err, errHistoryChanged) {
		t.Fatal("stale replica committed after takeover")
	}
	if err := saveEmbeddedHistory(ctx, db, second, c, time.Hour); err != nil {
		t.Fatal(err)
	}
	_, got, err := loadEmbeddedHistory(ctx, db, embeddedHistoryScope{Subject: "subject", Domain: "domain", RunID: "third", Source: "oidc_session", Issuer: "issuer-a", Runtime: "prod"}, nil)
	if err != nil || got.Summary != c.Summary {
		t.Fatal("checkpoint lost")
	}
}

func TestEmbeddedHistoryConsoleRunStoresFilteredText(t *testing.T) {
	secret := "sk-proj-" + strings.Repeat("Q", 32)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body["input"], []byte(secret)) {
			t.Error("unfiltered question reached upstream")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		event, _ := json.Marshal(map[string]string{"type": "response.output_text.delta", "delta": "Result " + secret})
		fmt.Fprintf(w, "data: %s\n\ndata: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":3,\"output_tokens\":4,\"total_tokens\":7}}}\n\n", event)
	}))
	defer upstream.Close()
	dir := t.TempDir()
	cfg := testConfig(t, upstream.URL, "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	cfg.Server.AdminReports.Enabled = true
	t.Setenv("FIXTURE_HISTORY_HASH", mustBcryptHash(t, "fixture"))
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, Users: []AdminBasicAuthUser{{Username: "fixture", Subject: "basic:fixture", Domain: "local/test", PasswordHashEnv: "FIXTURE_HISTORY_HASH"}}}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:fixture, local/test, admin:assistant, use"}}
	cfg.Server.AdminReports.Assistant = AssistantConfig{Enabled: true, Provider: "fixture", Model: "fixture", API: "openai-responses", BaseURL: upstream.URL, APIKeyEnv: "FIXTURE_HISTORY_KEY"}
	t.Setenv("FIXTURE_HISTORY_KEY", "fixture")
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	body, _ := json.Marshal(map[string]any{"threadId": "browser-id", "runId": secret, "messages": []assistantMessage{{Role: "user", Content: "Question " + secret}}})
	r := httptest.NewRequest(http.MethodPost, "/admin/api/assistant/run", bytes.NewReader(body))
	w := httptest.NewRecorder()
	s.serveAssistantRun(w, r, adminAuthSubject{source: "basic", subject: "basic:fixture", domain: "local/test"}, cfg.Server.AdminReports.Assistant)
	if !strings.Contains(w.Body.String(), `"RUN_FINISHED"`) {
		t.Fatal("run did not finish")
	}
	var row embeddedHistoryRow
	if err := s.usage.db.Where("owner = ? AND domain = ?", "basic:fixture", "local/test").Take(&row).Error; err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(row.Payload, []byte(secret)) || row.LastRun == secret || !bytes.Contains(row.Payload, []byte("SECRET_PROVIDER")) {
		t.Fatal("raw credential persisted or filtering absent")
	}
}

func TestHistoryOwnerNamespacesAfterUpgrade(t *testing.T) {
	cfg := UsageDBConfig{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "usage.sqlite")}
	db, err := openUsageDB(cfg)
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	defer sqlDB.Close()
	// Reproduce the original usage ledger and a settled, unattributable row.
	defs := append(slices.Clone(usageMigrationDefinitions), embeddedHistoryMigration())
	compat := usageMigrationCompatibility
	compat.MaxSchema = 26
	old, err := NewMigrationRunnerWithDataJobs(db, usageMigrationScope, compat, defs, usageDataJobDefinitions)
	if err != nil {
		t.Fatal(err)
	}
	if err := old.ApplyPending("test"); err != nil {
		t.Fatal(err)
	}
	legacy := legacyHistoryRow{Owner: "shared", Domain: "domain", Generation: "old", ExpiresAt: time.Now().Add(time.Hour).Unix(), Payload: []byte(`{"Summary":"unattributed"}`)}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	runner, err := newUsageMigrationRunner(db, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := runner.ApplyPending("test"); err != nil {
		t.Fatal(err)
	}
	scopes := []embeddedHistoryScope{
		{Subject: "shared", Domain: "domain", Source: "oidc_session", Issuer: "https://a.invalid", Runtime: "prod"},
		{Subject: "shared", Domain: "domain", Source: "oidc_session", Issuer: "https://b.invalid", Runtime: "prod"},
		{Subject: "shared", Domain: "domain", Source: "basic", Issuer: "https://a.invalid", Runtime: "prod"},
		{Subject: "shared", Domain: "domain", Source: "oidc_session", Issuer: "https://a.invalid", Runtime: "stage"},
	}
	for i, scope := range scopes {
		scope.RunID = "same-run"
		row, c, err := loadEmbeddedHistory(t.Context(), db, scope, nil)
		if err != nil || c.cost() != 0 {
			t.Fatalf("namespace %d inherited checkpoint: %v", i, err)
		}
		release, err := claimEmbeddedHistory(t.Context(), db, &row, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		err = saveEmbeddedHistory(t.Context(), db, row, embeddedCheckpoint{Summary: fmt.Sprint(i)}, time.Hour)
		release()
		if err != nil {
			t.Fatal(err)
		}
	}
	for i, scope := range scopes {
		scope.RunID = "resume"
		_, c, err := loadEmbeddedHistory(t.Context(), db, scope, nil)
		if err != nil || c.Summary != fmt.Sprint(i) {
			t.Fatalf("namespace %d lost isolated history: %v", i, err)
		}
	}
}
