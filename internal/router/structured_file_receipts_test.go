// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func TestStructuredFileReceiptReplicas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.sqlite")
	open := func() *Service {
		t.Helper()
		db, err := gorm.Open(sqlite.Open(path), &gorm.Config{})
		if err != nil {
			t.Fatal(err)
		}
		conn, err := db.DB()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		cfg := &Config{}
		cfg.Server.ConfigSource.Mode = "database"
		return &Service{cfg: cfg, configControlPlane: db}
	}
	first, second := open(), open()
	if _, err := NewSQLAdminIdempotencyStore(first.configControlPlane, AdminIdempotencyConfig{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now().UTC()
	raw := "sensitive-upload-canary"
	fields := fileReceiptBinding{"test-subject", "test-domain", "test-source", "test-issuer", "test-credential", "test-format", fmt.Sprintf("%x", sha256.Sum256([]byte(raw))), "test-revision", "test-batch"}
	for _, ttl := range []time.Duration{time.Minute, time.Hour} {
		first.cfg.Server.AdminAPI.Idempotency.TTL = ttl.String()
		proof, err := first.issueFileReceipt(ctx, fields, now)
		if err != nil {
			t.Fatal(err)
		}
		check := func(f fileReceiptBinding, p string, at time.Time, want bool) {
			t.Helper()
			valid, err := second.verifyFileReceipt(ctx, f, p, at)
			if err != nil || valid != want {
				t.Fatalf("verification = %v, %v; want %v", valid, err, want)
			}
		}
		deadline := now.Add(min(5*time.Minute, ttl))
		check(fields, proof, deadline.Add(-time.Microsecond), true)
		check(fields, proof, deadline, false)
		for i := range fields {
			changed := fields
			changed[i] += "x"
			check(changed, proof, now, false)
		}
		check(fields, strings.Repeat("a", 64), now, false)
		var rows []adminIdempotencyRow
		if err := second.configControlPlane.Find(&rows).Error; err != nil || len(rows) != 1 {
			t.Fatalf("expected only preview row, got %d, %v", len(rows), err)
		}
		row := rows[0]
		if row.ExpiresAt != adminIdempotencyTime(deadline) || row.RequestHash != "" || row.ResponseBody != "" || len(row.IdempotencyKey) != 64 {
			t.Fatal("unexpected preview row metadata")
		}
		stored := fmt.Sprint(row)
		for _, private := range append(append([]string{}, fields[:]...), raw, proof) {
			if strings.Contains(stored, private) {
				t.Fatal("stored private receipt material")
			}
		}
		if err := second.configControlPlane.Where("operation = ?", fileReceiptOperation).Delete(&adminIdempotencyRow{}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := first.configControlPlane.Migrator().DropTable(&adminIdempotencyRow{}); err != nil {
		t.Fatal(err)
	}
	for _, svc := range []*Service{first, {cfg: first.cfg}} {
		if _, err := svc.issueFileReceipt(ctx, fields, now); err == nil {
			t.Fatal("issued preview without database store")
		}
		if valid, err := svc.verifyFileReceipt(ctx, fields, strings.Repeat("a", 64), now); valid || err == nil {
			t.Fatal("verification failed to report unavailable database")
		}
	}
}

func TestStructuredFileReceiptPrunesOnIssue(t *testing.T) {
	db := configAdminTestDB(t)
	s := &Service{cfg: &Config{}, configControlPlane: db}
	now := time.Now().UTC()
	stale := adminIdempotencyRow{PrincipalKind: "file-preview", Operation: fileReceiptOperation, State: "completed", CreatedAt: adminIdempotencyTime(now.Add(-time.Minute)), ExpiresAt: adminIdempotencyTime(now)}
	rows := make([]adminIdempotencyRow, adminIdempotencyPruneBatch+1)
	for i := range rows {
		rows[i] = stale
		rows[i].IdempotencyKey = fmt.Sprintf("expired-%d", i)
	}
	other := rows[0]
	other.Operation = "unrelated"
	rows = append(rows, other)
	live := stale
	live.IdempotencyKey = "live"
	live.ExpiresAt = adminIdempotencyTime(now.Add(time.Minute))
	rows = append(rows, live)
	if err := db.CreateInBatches(rows, 40).Error; err != nil {
		t.Fatal(err)
	}
	for _, wantExpired := range []int{1, 0} {
		if _, err := s.issueFileReceipt(context.Background(), fileReceiptBinding{}, now); err != nil {
			t.Fatal(err)
		}
		var remaining []adminIdempotencyRow
		if err := db.Where("principal_kind = ?", stale.PrincipalKind).Find(&remaining).Error; err != nil {
			t.Fatal(err)
		}
		var expired int
		var foundLive, foundOther bool
		for _, row := range remaining {
			switch {
			case row.Operation == other.Operation:
				foundOther = true
			case row.IdempotencyKey == live.IdempotencyKey:
				foundLive = true
			case row.ExpiresAt == stale.ExpiresAt:
				expired++
			}
		}
		if expired != wantExpired || !foundLive || !foundOther {
			t.Fatalf("expired=%d want=%d live=%v unrelated=%v", expired, wantExpired, foundLive, foundOther)
		}
	}
}
