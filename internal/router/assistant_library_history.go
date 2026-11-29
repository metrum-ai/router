// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type embeddedHistoryContextKey struct{}
type embeddedHistoryScope struct{ Subject, Domain, RunID string }
type embeddedHistoryRow struct {
	Owner       string `gorm:"primaryKey"`
	Domain      string `gorm:"primaryKey"`
	Revision    int64  `gorm:"not null"`
	Lease       string `gorm:"not null"`
	LeaseUntil  int64  `gorm:"not null"`
	Generation  string `gorm:"not null"`
	Permissions string `gorm:"not null"`
	LastRun     string `gorm:"not null"`
	ExpiresAt   int64  `gorm:"not null;index"`
	Payload     []byte `gorm:"not null"`
}

func (embeddedHistoryRow) TableName() string { return "assistant_embedded_histories" }
func embeddedHistoryMigration() MigrationDefinition {
	return FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026112901, Scope: usageMigrationScope, Name: "embedded assistant conversation checkpoints", Release: "2026.11",
		Checksum: MigrationChecksum("usage.assistant-embedded-history.v1"), SchemaVersion: 26,
		Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey: "usage.assistant-embedded-history.apply.v1@applyEmbeddedHistory", PostconditionKey: "usage.assistant-embedded-history.verify.v1@verifyEmbeddedHistory",
		Dependencies: []int{adminCredentialAuditCounterMigrationID}, ExecutionMode: "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply: applyEmbeddedHistory, Verify: verifyEmbeddedHistory,
	})
}
func applyEmbeddedHistory(db *gorm.DB) error { return db.Migrator().CreateTable(&embeddedHistoryRow{}) }
func verifyEmbeddedHistory(db *gorm.DB) error {
	for _, field := range []string{"Owner", "Domain", "Revision", "Generation", "Permissions", "LastRun", "ExpiresAt", "Payload", "Lease", "LeaseUntil"} {
		if !db.Migrator().HasColumn(&embeddedHistoryRow{}, field) {
			return fmt.Errorf("missing embedded assistant history field %s", field)
		}
	}
	return nil
}

const summaryContext = "Earlier conversation summary:"

type embeddedTurn struct{ Question, Answer string }
type embeddedCheckpoint struct {
	Summary string         `json:",omitempty"`
	Turns   []embeddedTurn `json:",omitempty"`
}

var errEmbeddedHistory = assistantFailure{class: "assistant-history", reason: "The assistant could not save or restore this conversation."}
var errHistoryChanged = assistantFailure{class: "conversation-changed", reason: "The conversation changed during this request. Please retry."}

// A UTF-8 byte per token is a conservative upper bound for byte-fallback
// tokenizers. Charge role and framing overhead as well. This budget covers the
// remembered context; the current question and system/tools have separate limits.
func (c embeddedCheckpoint) cost() int {
	n := 0
	if c.Summary != "" {
		n = len(summaryContext) + len(c.Summary) + 32
	}
	for _, t := range c.Turns {
		n += len(t.Question) + len(t.Answer) + 32
	}
	return n
}
func (c embeddedCheckpoint) messages(current assistantMessage) []assistantMessage {
	msgs := make([]assistantMessage, 0, len(c.Turns)*2+2)
	if c.Summary != "" {
		msgs = append(msgs, assistantMessage{Role: "user", Content: summaryContext}, assistantMessage{Role: "assistant", Content: c.Summary})
	}
	for _, t := range c.Turns {
		msgs = append(msgs, assistantMessage{Role: "user", Content: t.Question}, assistantMessage{Role: "assistant", Content: t.Answer})
	}
	return append(msgs, current)
}

func expireEmbeddedHistory(ctx context.Context, db *gorm.DB, now time.Time) error {
	return db.WithContext(ctx).Where("expires_at <= ? AND lease_until <= ?", now.Unix(), now.Unix()).Delete(&embeddedHistoryRow{}).Error
}

func startEmbeddedHistoryExpiry(db *gorm.DB) func() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Minute)
		defer ticker.Stop()
		for {
			sweep, stop := context.WithTimeout(ctx, 5*time.Second)
			err := expireEmbeddedHistory(sweep, db, time.Now())
			stop()
			if err != nil && ctx.Err() == nil {
				slog.Warn("assistant_history_expiry_failed")
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}

func embeddedRunDigest(id string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(id))) }

func loadEmbeddedHistory(ctx context.Context, db *gorm.DB, scope embeddedHistoryScope, defs []map[string]any) (embeddedHistoryRow, embeddedCheckpoint, error) {
	var c embeddedCheckpoint
	var names []string
	for _, def := range defs {
		fn, _ := def["function"].(map[string]any)
		name, _ := fn["name"].(string)
		names = append(names, name)
	}
	slices.Sort(names)
	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(names, "\x00"))))
	db = db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard})
	now := time.Now()
	if err := expireEmbeddedHistory(ctx, db.Where("owner = ? AND domain = ?", scope.Subject, scope.Domain), now); err != nil {
		return embeddedHistoryRow{}, c, errEmbeddedHistory
	}
	var row embeddedHistoryRow
	q := db.Where("owner = ? AND domain = ?", scope.Subject, scope.Domain).Limit(1).Find(&row)
	if q.Error != nil {
		return row, c, errEmbeddedHistory
	}
	if q.RowsAffected == 0 {
		row = embeddedHistoryRow{Owner: scope.Subject, Domain: scope.Domain, Generation: requestID()}
	} else {
		if row.LastRun == embeddedRunDigest(scope.RunID) {
			return row, c, errHistoryChanged
		}
		// A smaller grant set must not inherit answers authored under old grants.
		if row.Permissions == fingerprint && (len(row.Payload) > assistantModelBytes || json.Unmarshal(row.Payload, &c) != nil) {
			return row, c, errEmbeddedHistory
		}
	}
	row.Permissions = fingerprint
	row.LastRun = embeddedRunDigest(scope.RunID)
	return row, c, nil
}

// Claim before tool execution. A lease survives replica loss only until the
// run deadline. The nonce fences a late or canceled writer after takeover.
func claimEmbeddedHistory(ctx context.Context, db *gorm.DB, row *embeddedHistoryRow, retention time.Duration) (func(), error) {
	db = db.Session(&gorm.Session{Logger: logger.Discard})
	row.Lease = requestID()
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(5 * time.Minute)
	}
	row.LeaseUntil = deadline.Add(time.Second).Unix()
	active := db.WithContext(ctx)
	var q *gorm.DB
	if row.Payload == nil {
		fresh := *row
		fresh.LastRun = ""
		fresh.Payload = []byte("{}")
		fresh.ExpiresAt = time.Now().Add(retention).Unix()
		q = active.Clauses(clause.OnConflict{DoNothing: true}).Create(&fresh)
	} else {
		q = active.Model(&embeddedHistoryRow{}).Where("owner = ? AND domain = ?", row.Owner, row.Domain).Where("generation = ? AND revision = ? AND lease_until <= ?", row.Generation, row.Revision, time.Now().Unix()).Select("Lease", "LeaseUntil").Updates(row)
	}
	if q.Error != nil {
		return nil, errEmbeddedHistory
	}
	if q.RowsAffected != 1 {
		return nil, errHistoryChanged
	}
	return func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		db.WithContext(cleanup).Model(&embeddedHistoryRow{}).Where("owner = ? AND domain = ?", row.Owner, row.Domain).Where("generation = ? AND lease = ?", row.Generation, row.Lease).Updates(map[string]any{"lease": "", "lease_until": 0})
	}, nil
}

func saveEmbeddedHistory(ctx context.Context, db *gorm.DB, row embeddedHistoryRow, c embeddedCheckpoint, retention time.Duration) error {
	raw, err := json.Marshal(c)
	if err != nil || len(raw) > assistantModelBytes {
		return errEmbeddedHistory
	}
	db = db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard})
	row.Payload = raw
	row.ExpiresAt = time.Now().Add(retention).Unix()
	previous := row.Revision
	row.Revision++
	lease := row.Lease
	if lease == "" {
		return errHistoryChanged
	}
	row.Lease = ""
	row.LeaseUntil = 0
	q := db.Model(&embeddedHistoryRow{}).Where("owner = ? AND domain = ?", row.Owner, row.Domain).Where("generation = ? AND revision = ? AND lease = ?", row.Generation, previous, lease).Select("Permissions", "LastRun", "Revision", "ExpiresAt", "Payload", "Lease", "LeaseUntil").Updates(&row)
	if q.Error != nil {
		return errEmbeddedHistory
	}
	if q.RowsAffected != 1 {
		return errHistoryChanged
	}
	return nil
}

func historyExcerpt(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	// Keep both the topic and the conclusion when a single answer is oversized.
	cut := func(n int) int {
		for n > 0 && !utf8.RuneStart(text[n]) {
			n--
		}
		return n
	}
	if limit < 9 {
		return text[:cut(limit)]
	}
	head := cut((limit - 5) / 2)
	tail := len(text) - (limit - 5 - head)
	for tail < len(text) && !utf8.RuneStart(text[tail]) {
		tail++
	}
	return text[:head] + " ... " + text[tail:]
}

func (c *embeddedCheckpoint) compact(ctx context.Context, limit int, summarize func(context.Context, string, int) (string, error)) error {
	if c.cost() <= limit {
		return nil
	}
	// Keep the newest complete turns verbatim. Reserve half the budget for
	// summary continuity and summarize the older prefix, including prior memory.
	keep := len(c.Turns)
	recentCost := 0
	for keep > 0 {
		turn := c.Turns[keep-1]
		cost := len(turn.Question) + len(turn.Answer) + 32
		if recentCost+cost > limit/2 {
			break
		}
		recentCost += cost
		keep--
	}
	older := embeddedCheckpoint{Summary: c.Summary, Turns: c.Turns[:keep]}
	raw, err := json.Marshal(older)
	if err != nil {
		return errEmbeddedHistory
	}
	budget := limit - recentCost - 32 - len(summaryContext)
	// Bound the summarizer input independently from its output. Never send raw
	// callback arguments/results, credentials, provider reasoning, or tool IDs.
	data := historyExcerpt(string(raw), limit)
	summary, err := summarize(ctx, data, budget)
	if err != nil {
		return err
	}
	summary, err = assistantFilterText(summary)
	if err != nil {
		return err
	}
	if strings.TrimSpace(summary) == "" {
		// The foreground answer may already have consumed the run's provider budget.
		// Produce bounded local excerpts of settled dialogue in that case.
		var excerpts []string
		if older.Summary != "" {
			excerpts = append(excerpts, older.Summary)
		}
		for _, turn := range older.Turns {
			excerpts = append(excerpts, "User: "+turn.Question+" Answer: "+turn.Answer)
		}
		summary = strings.Join(excerpts, "\n")
	}
	c.Summary = historyExcerpt(summary, budget)
	c.Turns = slices.Clone(c.Turns[keep:])
	return nil
}
