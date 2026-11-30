// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

type fileReceiptBinding [9]string

func fileReceiptFields(sub adminAuthSubject, format, digest, etag, batch string) fileReceiptBinding {
	return fileReceiptBinding{sub.subject, sub.domain, sub.source, sub.issuer, sub.credentialID, format, digest, etag, batch}
}

// Frame each field by byte length so even embedded separators remain unambiguous.
func (fields fileReceiptBinding) blinded(key []byte) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("structured-file-receipt/v1"))
	for _, field := range fields {
		fmt.Fprintf(mac, "%d:%s", len(field), field)
	}
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *Service) fileReceiptUsesSQL() bool {
	return s.configControlPlane != nil || strings.EqualFold(strings.TrimSpace(s.cfg.Server.ConfigSource.Mode), "database")
}

func (s *Service) fileReceiptTTL() time.Duration {
	return min(5*time.Minute, s.adminAPISettings().idempotency.TTL)
}

const fileReceiptOperation = "structured-file-preview/v1"

func (s *Service) issueFileReceipt(ctx context.Context, fields fileReceiptBinding, now time.Time) (string, error) {
	if !s.fileReceiptUsesSQL() {
		return fields.blinded(s.reportCursor[:]), nil
	}
	if s.configControlPlane == nil {
		return "", errors.New("missing preview database")
	}
	// Only the browser holds the random HMAC key. The row alone cannot
	// reconstruct a receipt or verify guesses about the uploaded file.
	var proof [32]byte
	if _, err := rand.Read(proof[:]); err != nil {
		return "", err
	}
	row := adminIdempotencyRow{
		PrincipalKind: "file-preview", Operation: fileReceiptOperation, IdempotencyKey: fields.blinded(proof[:]),
		State: "completed", CreatedAt: adminIdempotencyTime(now), ExpiresAt: adminIdempotencyTime(now.Add(s.fileReceiptTTL())),
	}
	db := s.configControlPlane.WithContext(ctx)
	// Console-only deployments may never start the machine admin janitor.
	// Restrict both sides of the delete to the receipt primary-key namespace.
	expired := db.Model(&adminIdempotencyRow{}).
		Where("principal_kind = ? AND principal_subject = '' AND domain = '' AND operation = ? AND expires_at <= ?",
			row.PrincipalKind, row.Operation, row.CreatedAt)
	keys := expired.Session(&gorm.Session{}).Select("idempotency_key").Order("expires_at").Limit(adminIdempotencyPruneBatch)
	if err := expired.Where("idempotency_key IN (?)", keys).Delete(&adminIdempotencyRow{}).Error; err != nil {
		return "", err
	}
	if err := db.Create(&row).Error; err != nil {
		return "", err
	}
	return hex.EncodeToString(proof[:]), nil
}

func (s *Service) verifyFileReceipt(ctx context.Context, fields fileReceiptBinding, proof string, now time.Time) (bool, error) {
	if !s.fileReceiptUsesSQL() {
		return hmac.Equal([]byte(proof), []byte(fields.blinded(s.reportCursor[:]))), nil
	}
	if s.configControlPlane == nil {
		return false, errors.New("missing preview database")
	}
	if len(proof) != 64 || proof != strings.ToLower(proof) {
		return false, nil
	}
	key, err := hex.DecodeString(proof)
	if err != nil {
		return false, nil
	}
	var count int64
	err = s.configControlPlane.WithContext(ctx).Model(&adminIdempotencyRow{}).
		Where("principal_kind = ? AND principal_subject = '' AND domain = '' AND operation = ? AND idempotency_key = ? AND state = 'completed' AND expires_at > ?",
			"file-preview", fileReceiptOperation, fields.blinded(key), adminIdempotencyTime(now)).Count(&count).Error
	return count == 1 && err == nil, err
}
