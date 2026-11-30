// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const maxConsoleCaptures = 128

func captureMaintenance(id string) bool {
	return id == "deleteContentCapture" || id == "purgeExpiredContentCaptures"
}

func (p consoleWriteProposal) confirmationPhrase() string {
	phrase := p.Method + " " + p.Path
	if captureMaintenance(p.Operation) {
		return fmt.Sprintf("%s (%d captures)", phrase, p.CaptureCount)
	}
	return phrase
}

type captureMetadata struct {
	ID                                  uint
	RequestID, CallerID, RetentionUntil string
}
type captureSelection struct {
	Domain string
	Rows   []captureMetadata
}

func (set captureSelection) tag() string {
	data, _ := json.Marshal(set)
	return fmt.Sprintf("\"capture-%x\"", sha256.Sum256(data))
}

// Read only row identities, retention and ownership. An overflow is never a
// partial authorization to delete the first page of a larger result.
func readCaptureSelection(db *gorm.DB, request string, lock bool) (captureSelection, error) {
	set := captureSelection{Domain: AdminGlobalDomain}
	q := db.Model(&contentCaptureRecord{}).Select("id", "request_id", "caller_id", "retention_until")
	if request != "" {
		q = q.Where("request_id = ?", request)
	} else {
		q = q.Where("retention_until <= ?", formatUsageTime(time.Now().UTC())).Order("retention_until")
	}
	if lock {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.Order("id").Limit(maxConsoleCaptures + 1).Find(&set.Rows).Error; err != nil {
		return set, err
	}
	if len(set.Rows) == 0 || len(set.Rows) > maxConsoleCaptures {
		return set, forbiddenTool
	}
	if request != "" {
		var owner usageRecord
		q = db.Select("caller_project", "caller_environment", "caller_id").Where("request_id = ?", request)
		if lock {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		result := q.Limit(1).Find(&owner)
		if result.Error != nil {
			return set, result.Error
		}
		if result.RowsAffected != 1 || strings.TrimSpace(owner.CallerProject) == "" || owner.CallerID == "" {
			return set, forbiddenTool
		}
		set.Domain = authzDomainForProjectEnvironment(owner.CallerProject, owner.CallerEnvironment)
		if strings.Contains(set.Domain, "*") || set.Domain == contentCaptureUnknownDomain {
			return set, forbiddenTool
		}
		for _, row := range set.Rows {
			if row.CallerID != owner.CallerID {
				return set, forbiddenTool
			}
		}
	}
	return set, nil
}

func (s *usageStore) flushCaptureSelection(ctx context.Context) error {
	if s.writer == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, s.writer.drainTimeout)
	defer cancel()
	return s.writer.flush(ctx)
}

// The mounted handler receives If-Match from the persisted approval. Compare
// and delete the reviewed IDs inside the same transaction as both audit logs.
func (s *Service) confirmedCaptureMaintenance(w http.ResponseWriter, r *http.Request, rc *requestContext, request string) bool {
	d, ok := r.Context().Value(consoleDispatchKey{}).(consoleDispatch)
	if !ok {
		return false
	}
	meta, ok := AdminAuditMetaFrom(r.Context())
	if !ok || s.usage == nil || d.svc != s {
		s.writeError(w, rc, 503, "capture-store-unavailable")
		return true
	}
	reason, action := "admin-delete", "request_delete"
	if request == "" {
		reason, action = "admin-retention-purge", "retention_purge"
	}
	if err := s.usage.flushCaptureSelection(r.Context()); err != nil {
		s.writeError(w, rc, 503, "capture-store-unavailable")
		return true
	}
	count := 0
	err := auditTransaction(s.usage.db.WithContext(r.Context()), func(tx *gorm.DB) error {
		set, err := readCaptureSelection(tx, request, true)
		if err != nil {
			return err
		}
		if set.Domain != d.targetDomain || set.tag() != r.Header.Get("If-Match") {
			return forbiddenTool
		}
		ids := make([]uint, 0, len(set.Rows))
		requests := map[string]int64{}
		for _, row := range set.Rows {
			ids = append(ids, row.ID)
			requests[row.RequestID]++
		}
		if err := tx.Where("capture_id IN ?", ids).Delete(&contentCaptureHeaderRecord{}).Error; err != nil {
			return err
		}
		result := tx.Where("id IN ?", ids).Delete(&contentCaptureRecord{})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != int64(len(ids)) {
			return forbiddenTool
		}
		for id, n := range requests {
			if err := s.usage.emitContentCaptureAuditTx(tx, action, id, rc.rec.CallerID, rc.rec.TokenID, "", n, reason); err != nil {
				return err
			}
		}
		count = len(ids)
		record := auditRecordFromMeta(meta, action)
		record.Detail = fmt.Sprintf("deleted %d captures", count)
		return insertAdminAuditUsageTx(tx, record)
	})
	if errors.Is(err, forbiddenTool) {
		s.writeError(w, rc, 412, "capture-selection-stale")
		return true
	}
	if err != nil {
		s.writeError(w, rc, 503, "capture-maintenance-unavailable")
		return true
	}
	defer s.finish(rc, http.StatusOK, nil)
	writeJSON(w, 200, map[string]any{"deleted": count})
	return true
}
