// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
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

const assistantHistoryCap = 48 << 10

// A lease fences concurrent turns and late completions after clear, stop or restart.
type conversationRunKey struct{}

type assistantSessionTurn struct {
	journal           assistantTurnJournal
	providerKeyEnv    string
	privateToolResult atomic.Bool
	Backend           string
	PiState           []byte
	DB                *gorm.DB
	ID                string
	Lease             string
	Stored            assistantStoredTurn
	Sequence          int64
	History           []assistantMessage
}

func (s *Service) claimAssistantTurn(ctx context.Context, owner adminAuthSubject, id string, question string, timeout time.Duration, backend string) (*assistantSessionTurn, error) {
	if s.usage == nil || s.usage.db == nil {
		return nil, errors.New("conversation storage unavailable")
	}
	db := s.usage.db.Session(&gorm.Session{Logger: logger.Discard})
	if backend == "" {
		backend = "embedded"
	}
	turn := &assistantSessionTurn{Backend: backend, DB: db, ID: id, Lease: rand.Text()}
	if s.cfg != nil {
		turn.providerKeyEnv = s.cfg.Server.AdminReports.Assistant.APIKeyEnv
	}
	now := time.Now().UTC()
	err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		query := tx.Model(&assistantConversation{}).Where("id = ? AND subject = ? AND domain = ? AND expires_at > ?", id, owner.subject, owner.domain, now)
		claimed := query.Session(&gorm.Session{}).Where("read_only = ? AND (lease = '' OR lease_until < ?)", false, now).Updates(map[string]any{"lease": turn.Lease, "lease_until": now.Add(timeout)})
		if claimed.Error != nil {
			return claimed.Error
		}
		if claimed.RowsAffected != 1 {
			var record assistantConversation
			if err := query.Take(&record).Error; err != nil {
				return err
			}
			if record.ReadOnly {
				return errAssistantCheckpoint
			}
			return errAssistantThreadBusy
		}
		var state assistantAgentState
		found := tx.Where("thread_id = ?", id).Limit(1).Find(&state)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected != 0 {
			if state.Backend != backend {
				return errAssistantCheckpoint
			}
			if backend == "external_process" {
				if len(state.Checkpoint) == 0 || len(state.Checkpoint) > assistantModelBytes {
					return errAssistantCheckpoint
				}
				turn.PiState = state.Checkpoint
			} else if len(state.Checkpoint) > assistantHistoryCap || json.Unmarshal(state.Checkpoint, &turn.History) != nil {
				return errAssistantCheckpoint
			}
		}
		if err := tx.Model(&assistantTranscript{}).Where("thread_id = ?", id).Select("COALESCE(MAX(sequence), 0) + 1").Scan(&turn.Sequence).Error; err != nil {
			return err
		}
		turn.Stored.Question = question
		turn.History = append(turn.History, assistantMessage{Role: "user", Content: question})
		return nil
	})
	return turn, err
}

var errAssistantThreadBusy = errors.New("conversation already has an active run")
var errAssistantCheckpoint = errors.New("conversation checkpoint is incompatible")

func (turn *assistantSessionTurn) settle(answer string, lifetime time.Duration) error {
	if last := len(turn.History) - 1; last >= 0 && len(turn.History[last].Content) > assistantHistoryCap/2 {
		turn.History[last].Content = "[Message exceeded the saved history limit.]"
	}
	if len(answer) > assistantHistoryCap/2 {
		answer = "[Answer exceeded the saved history limit.]"
	}
	history := append(turn.History, assistantMessage{Role: "assistant", Content: answer})
	raw, err := json.Marshal(history)
	for err == nil && (len(raw) > assistantHistoryCap || len(history) > 62) && len(history) > 2 {
		history = history[2:]
		raw, err = json.Marshal(history)
	}
	if err != nil || len(raw) > assistantHistoryCap {
		return errAssistantCheckpoint
	}
	return turn.DB.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		done := tx.Model(&assistantConversation{}).Where("id = ? AND lease = ?", turn.ID, turn.Lease).Updates(map[string]any{"lease": "", "last_active": now, "expires_at": now.Add(lifetime)})
		if done.Error != nil {
			return done.Error
		}
		if done.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		turn.Stored.Answer = answer
		if err := turn.saveTranscript(tx, true); err != nil {
			return err
		}
		if turn.Backend == "external_process" {
			if len(turn.PiState) == 0 {
				return errAssistantCheckpoint
			}
			raw = turn.PiState
		}
		state := assistantAgentState{ThreadID: turn.ID, Backend: turn.Backend, Checkpoint: raw}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "thread_id"}}, DoUpdates: clause.AssignmentColumns([]string{"backend", "checkpoint"})}).Create(&state).Error
	})
}

func (turn *assistantSessionTurn) release() {
	turn.DB.Model(&assistantConversation{}).Where("id = ? AND lease = ?", turn.ID, turn.Lease).Update("lease", "")
}

func conversationText(value, providerKey string) (string, error) {
	if providerKey != "" {
		value = strings.ReplaceAll(value, providerKey, "[redacted]")
	}
	return assistantFilterText(value)
}

// Connect follows the same database lease on every replica. Each read checks
// ownership and the current grant before releasing any conversation content.
func (s *Service) connectAssistantThread(w http.ResponseWriter, r *http.Request, owner adminAuthSubject, id string, stop bool) {
	if s.usage == nil || s.usage.db == nil {
		http.Error(w, "Conversation storage unavailable", 503)
		return
	}
	db := s.usage.db.WithContext(r.Context()).Session(&gorm.Session{Logger: logger.Discard})
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	first := true
	replayID := rand.Text()
	var revision int64
	for {
		if _, _, denied := s.reportsAuthorize(r, owner, "admin:assistant", "use", false); denied {
			if first {
				http.Error(w, "Assistant forbidden", 403)
			}
			return
		}
		var record assistantConversation
		result := db.Where("id = ? AND subject = ? AND domain = ? AND expires_at > ?", id, owner.subject, owner.domain, time.Now().UTC()).Find(&record)
		if result.Error != nil {
			if first {
				http.Error(w, "Conversation unavailable", 503)
			}
			return
		}
		if result.RowsAffected == 0 {
			if first {
				http.NotFound(w, r)
			}
			return
		}
		if stop {
			if err := db.Model(&record).Where("lease = ?", record.Lease).Update("lease", "").Error; err != nil {
				http.Error(w, "Stop failed", 503)
				return
			}
			w.WriteHeader(204)
			return
		}
		if first || record.Revision != revision || record.Lease == "" || time.Now().After(record.LeaseUntil) {
			revision = record.Revision
			var rows []assistantTranscript
			if err := db.Where("thread_id = ?", id).Order("sequence").Limit(16).Find(&rows).Error; err != nil {
				if first {
					http.Error(w, "Conversation unavailable", 503)
				}
				return
			}
			messages := make([]map[string]any, 0, len(rows)*2)
			results := []map[string]any{}
			for _, row := range rows {
				stored, err := decodeAssistantTranscript(row.Event)
				if err != nil {
					if first {
						http.Error(w, "Conversation unavailable", 503)
					}
					return
				}
				userID := fmt.Sprintf("%s-%d", id, row.Sequence)
				messages = append(messages, map[string]any{"id": userID, "role": "user", "content": stored.Question})
				if stored.Answer != "" {
					messages = append(messages, map[string]any{"id": userID + "-answer", "role": "assistant", "content": stored.Answer})
				}
				for idx, layout := range stored.Visuals {
					validated, err := assistantVisualHTML(layout, func(source string) bool {
						_, status := s.sandboxSourceAccess(r, owner, source)
						return status == http.StatusOK
					})
					if err != nil {
						continue
					}
					messages = append(messages, map[string]any{"id": fmt.Sprintf("%s-visual-%d", userID, idx), "role": "activity", "activityType": visualActivityType, "content": map[string]any{"initialHeight": 240, "generating": false, "htmlComplete": true, "html": []string{validated}}})
				}
				for _, result := range stored.Results {
					results = append(results, map[string]any{"turn": userID, "name": result.Name, "value": result.Value})
				}
			}
			raw, _ := json.Marshal(map[string]any{"type": "MESSAGES_SNAPSHOT", "messages": messages})
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Accel-Buffering", "no")
			if first {
				started, _ := json.Marshal(map[string]string{"type": "RUN_STARTED", "threadId": id, "runId": replayID})
				if _, err := fmt.Fprintf(w, "data: %s\n\n", started); err != nil {
					return
				}
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
				return
			}
			cards, _ := json.Marshal(map[string]any{"type": "CUSTOM", "name": "conversation_results", "value": results})
			if _, err := fmt.Fprintf(w, "data: %s\n\n", cards); err != nil {
				return
			}
			if http.NewResponseController(w).Flush() != nil {
				return
			}
		}
		if record.Lease == "" || time.Now().After(record.LeaseUntil) {
			finished, _ := json.Marshal(map[string]string{"type": "RUN_FINISHED", "threadId": id, "runId": replayID})
			fmt.Fprintf(w, "data: %s\n\n", finished)
			return
		}
		first = false
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}

func (turn *assistantSessionTurn) watch(ctx context.Context, cancel context.CancelFunc, allowed func() bool) {
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			var count int64
			err := turn.DB.WithContext(ctx).Model(&assistantConversation{}).Where("id = ? AND lease = ?", turn.ID, turn.Lease).Count(&count).Error
			if err != nil || count == 0 || !allowed() {
				cancel()
				return
			}
		}
	}
}

type assistantStoredTurn struct {
	Visuals  []string                `json:"visuals,omitempty"`
	Question string                  `json:"question"`
	Answer   string                  `json:"answer"`
	Results  []assistantStoredResult `json:"results,omitempty"`
}

type assistantStoredResult struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

func (turn *assistantSessionTurn) result(name string, value any, key string) {
	if !assistantSafeStoredResult(name) {
		turn.privateToolResult.Store(true)
	}
	if len(turn.Stored.Results) >= 16 {
		return
	}
	raw := json.RawMessage(`"[redacted]"`)
	if assistantSafeStoredResult(name) {
		data, err := json.Marshal(value)
		if err == nil && len(data) <= 16<<10 {
			safe, err := conversationText(string(data), key)
			if err == nil && json.Valid([]byte(safe)) {
				raw = json.RawMessage(safe)
			}
		}
	}
	turn.Stored.Results = append(turn.Stored.Results, assistantStoredResult{Name: name, Value: raw})
}

func (turn *assistantSessionTurn) saveTranscript(tx *gorm.DB, final bool) error {
	turn.journalProgress(final)
	data, err := json.Marshal(turn.journal.frames)
	if err != nil {
		return err
	}
	row := assistantTranscript{ThreadID: turn.ID, Sequence: turn.Sequence, Event: data}
	return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "thread_id"}, {Name: "sequence"}}, DoUpdates: clause.AssignmentColumns([]string{"event"})}).Create(&row).Error
}

func (turn *assistantSessionTurn) progress() error {
	return turn.DB.Transaction(func(tx *gorm.DB) error {
		updated := tx.Model(&assistantConversation{}).Where("id = ? AND lease = ?", turn.ID, turn.Lease).UpdateColumn("revision", gorm.Expr("revision + 1"))
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if err := tx.Where("thread_id = ? AND sequence <= ?", turn.ID, turn.Sequence-16).Delete(&assistantTranscript{}).Error; err != nil {
			return err
		}
		return turn.saveTranscript(tx, false)
	})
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

func assistantSafeStoredResult(name string) bool {
	return name == "render_chart" || name == "chart_metrics" || name == "getAdminReportSummary" || name == "getUsageBreakdown" || name == "getCallerQuotaPivot" || assistantKeyOperation(name) || assistantIncidentOperation(name) || assistantRegistryReadOperation(name)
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

// Get and Set implement the Eino runner checkpoint store. Its binary format
// belongs to Eino. Reject unsafe or oversized payloads without rewriting them.
func (turn *assistantSessionTurn) Get(ctx context.Context, key string) ([]byte, bool, error) {
	var state assistantAgentState
	res := turn.DB.WithContext(ctx).Where("thread_id = ? AND backend = ?", turn.ID, "embedded").Limit(1).Find(&state)
	if res.Error != nil {
		return nil, false, res.Error
	}
	if len(state.Native) == 0 {
		return nil, false, nil
	}
	var blobs map[string][]byte
	if len(state.Native) > assistantModelBytes || json.Unmarshal(state.Native, &blobs) != nil {
		return nil, false, errAssistantCheckpoint
	}
	data, ok := blobs[key]
	return data, ok, nil
}

func (turn *assistantSessionTurn) Set(ctx context.Context, key string, data []byte) error {
	if len(data) > assistantHistoryCap || len(key) > 256 || key == "" {
		return errAssistantCheckpoint
	}
	if turn.privateToolResult.Load() {
		return errAssistantCheckpoint
	}
	for _, value := range []string{key, string(data)} {
		if filtered, err := conversationText(value, os.Getenv(turn.providerKeyEnv)); err != nil || filtered != value {
			return errAssistantCheckpoint
		}
	}

	return turn.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		fence := tx.Model(&assistantConversation{}).Where("id = ? AND lease = ?", turn.ID, turn.Lease).UpdateColumn("revision", gorm.Expr("revision + 1"))
		if fence.Error != nil {
			return fence.Error
		}
		if fence.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		var state assistantAgentState
		if err := tx.Where("thread_id = ?", turn.ID).Limit(1).Find(&state).Error; err != nil {
			return err
		}
		blobs := map[string][]byte{}
		if len(state.Native) > 0 && json.Unmarshal(state.Native, &blobs) != nil {
			return errAssistantCheckpoint
		}
		blobs[key] = data
		raw, err := json.Marshal(blobs)
		if err != nil || len(blobs) > 16 || len(raw) > assistantModelBytes {
			return errAssistantCheckpoint
		}
		row := assistantAgentState{ThreadID: turn.ID, Backend: "embedded", Checkpoint: []byte("[]"), Native: raw}
		return tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "thread_id"}}, DoUpdates: clause.AssignmentColumns([]string{"native"})}).Create(&row).Error
	})
}

func (turn *assistantSessionTurn) markReadOnly() {
	turn.DB.Model(&assistantConversation{}).Where("id = ? AND lease = ?", turn.ID, turn.Lease).Updates(map[string]any{"lease": "", "read_only": true})
}

// Store only the server-generated record ID. The write handler owns values,
// current authorization, expiry and the authoritative form or proposal state.
func (turn *assistantSessionTurn) reference(name string, value any) bool {
	field := "form_id"
	switch name {
	case "request_input":
	case "proposal":
		field = "proposal_id"
	default:
		return false
	}
	if !assistantSafeStoredResult(name) {
		turn.privateToolResult.Store(true)
	}
	if len(turn.Stored.Results) >= 16 {
		return false
	}
	data, err := json.Marshal(value)
	if err != nil {
		return false
	}
	var fields map[string]json.RawMessage
	var id string
	if json.Unmarshal(data, &fields) != nil || json.Unmarshal(fields[field], &id) != nil || len(id) != 64 {
		return false
	}
	if _, err := hex.DecodeString(id); err != nil {
		return false
	}
	safe, _ := json.Marshal(map[string]string{field: id})
	turn.Stored.Results = append(turn.Stored.Results, assistantStoredResult{Name: name, Value: safe})
	return true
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
