// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestConsoleApprovalStore(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		t.Run(driver, func(t *testing.T) {
			cfg := UsageDBConfig{Driver: driver, Path: filepath.Join(t.TempDir(), "usage.sqlite")}
			if driver == "postgres" {
				cfg.DSN = os.Getenv("ASSISTANT_APPROVAL_TEST_POSTGRES_DSN")
				if cfg.DSN == "" {
					t.Skip("requires disposable ASSISTANT_APPROVAL_TEST_POSTGRES_DSN")
				}
				base, err := openUsageDB(cfg)
				if err != nil {
					t.Fatal(err)
				}
				pool, err := base.DB()
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				schema := "approval_test_" + consoleRandomID()[:24]
				if err := base.Exec("CREATE SCHEMA " + schema).Error; err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := base.Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
						t.Error(err)
					}
				}()
				if strings.Contains(cfg.DSN, "://") {
					u, err := url.Parse(cfg.DSN)
					if err != nil {
						t.Fatal(err)
					}
					q := u.Query()
					q.Set("search_path", schema)
					u.RawQuery = q.Encode()
					cfg.DSN = u.String()
				} else {
					cfg.DSN += " search_path=" + schema
				}

			}
			db, err := openUsageDB(cfg)
			if err != nil {
				t.Fatal(err)
			}
			sqlDB, err := db.DB()
			if err != nil {
				t.Fatal(err)
			}
			defer sqlDB.Close()
			if db.Migrator().HasTable(&consoleApproval{}) {
				t.Fatal("expected an empty test database")
			}
			runner, err := newApprovalRunner(db)
			if err != nil {
				t.Fatal(err)
			}
			previous, err := NewMigrationRunner(db, runner.scope, MigrationCompatibility{MinSchema: 0, MaxSchema: 1}, runner.definitions[:1])
			if err != nil {
				t.Fatal(err)
			}
			if err := previous.ApplyPending("v1"); err != nil {
				t.Fatal(err)
			}
			if err := db.Create(&consoleApproval{ID: "legacy", State: "confirmed", Scope: "legacy", Expires: time.Now().Add(48 * time.Hour).UnixMilli()}).Error; err != nil {
				t.Fatal(err)
			}
			if err = runner.ApplyPending("test"); err != nil {
				t.Fatal(err)
			}
			if err = runner.ApplyPending("test-retry"); err != nil {
				t.Fatal(err)
			}
			if _, err = runner.Verify(); err != nil {
				t.Fatal(err)
			}
			svc := Service{cfg: &Config{}, usage: &usageStore{db: db}}
			owner := consoleWriteBinding{source: "basic", subject: "operator", domain: "project/test"}
			var prior consoleApproval
			if err := db.Where("id = ?", "legacy").Take(&prior).Error; err != nil || prior.State != "confirmed" {
				t.Fatal("existing approval lost on upgrade", err)
			}
			observed := time.Now()
			record := assistantInputRecord{ID: consoleRandomID(), Subject: owner.subject, Source: owner.source, Domain: owner.domain, State: "pending", Expires: observed.Add(-time.Second).UnixMilli()}
			if err := db.Create(&record).Error; err != nil {
				t.Fatal(err)
			}
			probe := httptest.NewRequest("GET", "/", nil)
			for _, wrong := range []consoleWriteBinding{{subject: "other", source: owner.source, domain: owner.domain}, {subject: owner.subject, source: "oidc_session", domain: owner.domain}, {subject: owner.subject, source: owner.source, domain: "other"}, {subject: owner.subject, source: owner.source, domain: owner.domain, issuer: "other"}} {
				var n int64
				if err := svc.ownedInputForms(probe, wrong).Count(&n).Error; err != nil || n != 0 {
					t.Fatal("cross-owner form access", err)
				}
			}
			svc.cfg.Server.ConfigSource.RuntimeScope = "other"
			var n int64
			if err := svc.ownedInputForms(probe, owner).Count(&n).Error; err != nil || n != 0 {
				t.Fatal("cross-instance form access", err)
			}
			svc.cfg.Server.ConfigSource.RuntimeScope = ""
			if err := expireInputForms(svc.ownedInputForms(probe, owner), observed); err != nil {
				t.Fatal(err)
			}
			if err := db.Where("id = ?", record.ID).Take(&record).Error; err != nil || record.State != "expired" {
				t.Fatal("durable expiration", err)
			}
			p := consoleWriteProposal{ID: consoleRandomID(), Operation: "updateCaller", Method: "PATCH", Path: "/admin/v1/callers/alpha", ETag: "revision"}
			r := httptest.NewRequest("GET", "/", nil)
			if err := svc.saveApproval(r, owner, owner.domain, p); err != nil {
				t.Fatal(err)
			}
			var row consoleApproval
			if err := svc.ownedApprovals(r, owner).Take(&row).Error; err != nil {
				t.Fatal(err)
			}
			if row.ID != p.ID || row.ReplayKey == "" || row.State != "pending" {
				t.Fatal("missing durable proposal")
			}
			foreign := owner
			foreign.issuer = "different-idp"
			var count int64
			if err := svc.ownedApprovals(r, foreign).Count(&count).Error; err != nil || count != 0 {
				t.Fatal("issuer boundary", err)
			}
			// Two devices can race a cancellation and a confirmation. Only the
			// winning transition may leave pending.
			race := p
			race.ID = consoleRandomID()
			if err := svc.saveApproval(r, owner, owner.domain, race); err != nil {
				t.Fatal(err)
			}
			cancelResult := make(chan bool, 1)
			go func() {
				q := svc.ownedApprovals(r, owner).Where("id = ? AND state = ?", race.ID, "pending").Update("state", "canceled")
				if q.Error != nil {
					t.Error(q.Error)
				}
				cancelResult <- q.RowsAffected == 1
			}()
			claimed, err := svc.claimApproval(r, owner, race.ID)
			if err != nil {
				t.Fatal(err)
			}
			if canceled := <-cancelResult; canceled == claimed {
				t.Fatal("invalid competing decisions", claimed, canceled)
			}
			if ok, err := svc.claimApproval(r, owner, p.ID); err != nil || !ok {
				t.Fatal("claim failed", err)
			}
			// A restarted dispatcher can retry against the original idempotency key.
			if ok, err := svc.claimApproval(r, owner, p.ID); err != nil || !ok {
				t.Fatal("retry failed", err)
			}
			if err := svc.ownedApprovals(r, owner).Take(&row).Error; err != nil || row.State != "applying" {
				t.Fatal("claim state lost", err)
			}
			if n, err := svc.pruneConsoleApprovals(time.Now()); err != nil || n != 0 {
				t.Fatal("premature retention", n, err)
			}
			if n, err := svc.pruneConsoleApprovals(time.Now().Add(8 * 24 * time.Hour)); err != nil || n != 2 {
				t.Fatal("expired retention", n, err)
			}
		})
	}
}
