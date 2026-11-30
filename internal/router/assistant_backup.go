// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"regexp"
	"time"
)

// A backup starts asynchronous work and has no config-revision precondition.
const consoleStartBackup = "startControlPlaneBackup"

var backupOperationID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func consoleProposalConcurrency(op Operation) bool {
	return op.Concurrency == AdminConcurrencyRevision || (op.ID == consoleStartBackup && op.Concurrency == AdminConcurrencyNone)
}

type consoleBackupReceipt struct {
	OperationID string `json:"operation_id"`
	Status      string `json:"status"`
}

func (s *Service) finishBackupApproval(w http.ResponseWriter, r *http.Request, owner consoleWriteBinding, p consoleWriteProposal, id string) {
	if !backupOperationID.MatchString(id) {
		w.WriteHeader(503)
		return
	}
	p.Backup = &consoleBackupReceipt{OperationID: id, Status: "accepted"}
	stored, err := json.Marshal(p)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	err = s.ownedApprovals(r, owner).Where("id = ? AND state = ?", p.ID, "applying").Updates(map[string]any{"state": "confirmed", "status": http.StatusAccepted, "proposal": string(stored)}).Error
	if err != nil {
		w.WriteHeader(503)
		return
	}
	writeJSON(w, http.StatusAccepted, p.Backup)
}

// A replica can stop after the mount recorded acceptance but before the console
// saved the handle. Read the same principal's replay record without acquiring
// another claim. Missing or expired evidence must never start another job.
func (s *Service) recoverBackupApproval(w http.ResponseWriter, r *http.Request, owner consoleWriteBinding, entry consoleApproval, p consoleWriteProposal) {
	store, _ := s.adminIdempotencyStore()
	durable, ok := store.(*sqlAdminIdempotencyStore)
	if !ok {
		w.WriteHeader(503)
		return
	}
	scope := adminIdempotencyScope{
		PrincipalKind: "console", PrincipalSubject: owner.subject, Domain: entry.TargetDomain,
		Operation: p.Operation, Key: entry.ReplayKey, RequestHash: adminRequestHashFor(p.Method, p.Path, p.Body),
	}
	records, err := durable.loadWithDB(durable.db.WithContext(r.Context()), scope)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if len(records) == 1 {
		record := records[0]
		var receipt struct {
			Operation struct{ ID, Kind, Status string }
		}
		accepted := record.State == "completed" && record.ResponseStatus == http.StatusAccepted &&
			record.RequestHash == scope.RequestHash && time.Now().Before(record.ExpiresAt)
		if accepted && len(record.ResponseBody) <= 4096 && json.Unmarshal([]byte(record.ResponseBody), &receipt) == nil &&
			receipt.Operation.Kind == "control-plane-backup" && receipt.Operation.Status == adminOperationPending {
			s.finishBackupApproval(w, r, owner, p, receipt.Operation.ID)
			return
		}
	}
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusServiceUnavailable)
}
