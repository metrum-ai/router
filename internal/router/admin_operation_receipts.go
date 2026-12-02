// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"time"

	"gorm.io/gorm"
)

type adminOperationReceipt struct {
	RequestID   string    `gorm:"primaryKey"`
	At          time.Time `gorm:"not null;index"`
	Subject     string    `gorm:"not null"`
	Domain      string    `gorm:"not null"`
	OperationID string    `gorm:"not null"`
	ResourceID  string    `gorm:"not null"`
	Outcome     string    `gorm:"not null"`
}

func (adminOperationReceipt) TableName() string { return "router_admin_operation_receipts" }

func adminReceiptMigration(scope string, version int) MigrationDefinition {
	return FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026111630, Scope: scope, Name: "scoped admin operation receipts", Release: "2026.12",
		Checksum: MigrationChecksum(scope + ".admin-operation-receipts.v1"), SchemaVersion: version,
		Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey: scope + ".operation-receipts.apply.v1@applyAdminReceipts", PostconditionKey: scope + ".operation-receipts.verify.v1@verifyAdminReceipts",
		Dependencies: []int{adminCredentialAuditCounterMigrationID}, ExecutionMode: "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply: applyAdminReceipts, Verify: verifyAdminReceipts,
	})
}
func applyAdminReceipts(db *gorm.DB) error { return db.AutoMigrate(&adminOperationReceipt{}) }
func verifyAdminReceipts(db *gorm.DB) error {
	if !db.Migrator().HasTable(&adminOperationReceipt{}) {
		return errors.New("operation receipt table missing")
	}
	return nil
}
func (s *Service) recordAdminReceipt(ctx context.Context, event AdminAuditEvent, r *http.Request) error {
	db := s.adminCredentialAuditCounterDB()
	if db == nil {
		return errors.New("operation receipt store unavailable")
	}
	// Select only declared identifiers. Never persist raw path parameters, arbitrary
	// query strings, headers, response data or submitted request bodies.
	resource := event.Path
	for _, name := range adminPathParameterNames(event.Path) {
		resource += "\x00" + r.PathValue(name)
	}
	for _, name := range []string{"caller_id", "request_id"} {
		if value := r.URL.Query().Get(name); value != "" {
			resource += "\x00" + name + "=" + value
		}
	}
	row := adminOperationReceipt{RequestID: event.RequestID, At: s.adminNow().UTC(), Subject: event.Principal.Subject, Domain: event.Domain,
		OperationID: event.OperationID, ResourceID: fmt.Sprintf("%x", sha256.Sum256([]byte(resource))), Outcome: "success"}
	return retryAuditedTxConflict(db, func() error { return db.WithContext(ctx).Create(&row).Error })
}

// Gate the first successful response byte, including streamed responses and idempotent replays.
type adminReceiptWriter struct {
	http.ResponseWriter
	record          func() error
	request         *http.Request
	started, failed bool
}

func (w *adminReceiptWriter) WriteHeader(status int) {
	if w.started {
		return
	}
	w.started = true
	if status >= 200 && status < 300 && w.record() != nil {
		w.failed = true
		for name := range w.Header() {
			w.Header().Del(name)
		}
		w.Header().Set("Cache-Control", "no-store")
		writeAdminProblemCode(w.ResponseWriter, w.request, http.StatusServiceUnavailable, "unavailable", "operation receipt unavailable")
		return
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *adminReceiptWriter) Write(data []byte) (int, error) {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	if w.failed {
		return len(data), nil
	}
	return w.ResponseWriter.Write(data)
}

func (w *adminReceiptWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *adminReceiptWriter) FlushError() error {
	if !w.started {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w *adminReceiptWriter) Flush() { _ = w.FlushError() }
