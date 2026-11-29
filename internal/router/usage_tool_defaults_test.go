// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/fergusstrange/embedded-postgres/v2/eptest"
	"gorm.io/gorm"
)

func TestUsageToolDefaults(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres"} {
		for _, install := range []string{"fresh", "upgrade"} {
			t.Run(driver+"/"+install, func(t *testing.T) {
				cfg := UsageDBConfig{Driver: driver}
				if driver == "sqlite" {
					cfg.Path = filepath.Join(t.TempDir(), "usage.sqlite")
				} else {
					cfg.DSN = eptest.Start(t).ConnectionURL()
				}
				runner, closeDB, err := UsageMigrationRunner(cfg)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = closeDB() })
				db := runner.db
				if install == "upgrade" {
					var prior []MigrationDefinition
					for _, d := range usageMigrationDefinitions {
						if d.ID < toolRoutingUsageMigrationID {
							prior = append(prior, d)
						}
					}
					old, err := NewMigrationRunnerWithDataJobs(db, usageMigrationScope, usageMigrationCompatibility, prior, usageDataJobDefinitions)
					if err != nil {
						t.Fatal(err)
					}
					if err := old.ApplyPending("tool-defaults"); err != nil {
						t.Fatal(err)
					}
					if db.Migrator().HasColumn(&usageRecord{}, "ToolCallCount") {
						t.Fatal("expected a pre-tool-routing schema")
					}
					legacy := recordFromRow(usageRow{RequestID: "old-plain"})
					if err := db.Omit("OrganizationID", "TeamID", "ToolCallCount", "ToolRetries", "ToolEscalations",
						"ToolFirstFailureClass", "ToolReliabilityBucket", "ToolReliabilitySource").Create(legacy).Error; err != nil {
						t.Fatal(err)
					}
				}
				if err := runner.ApplyPending("tool-defaults"); err != nil {
					t.Fatal(err)
				}
				if err := runner.ApplyMaintenancePendingWithEvidence("tool-defaults", "disposable-test-db"); err != nil {
					t.Fatal(err)
				}
				if err := runner.ApplyPending("tool-defaults"); err != nil {
					t.Fatal(err)
				}
				store := &usageStore{db: db}
				if err := store.writeUsageBatch(context.Background(), []logRecord{{RequestID: "new-plain"}}); err != nil {
					t.Fatal(err)
				}
				count := 1
				if install == "upgrade" {
					count++
				}
				assertPlainToolDefaults(t, db, count)
			})
		}
	}
}

func assertPlainToolDefaults(t *testing.T, db *gorm.DB, plainRows int) {
	t.Helper()
	driver := db.Dialector.Name()
	catalog := `SELECT "notnull", dflt_value FROM pragma_table_info('request_usage') WHERE name = ?`
	if driver == "postgres" {
		catalog = `SELECT is_nullable = 'NO', column_default FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'request_usage' AND column_name = ?`
	}
	for _, column := range []struct{ name, literal string }{
		{"tool_call_count", "0"}, {"tool_retries", "0"}, {"tool_escalations", "0"},
		{"tool_first_failure_class", "''"}, {"tool_reliability_bucket", "''"}, {"tool_reliability_source", "''"},
	} {
		var notNull bool
		var defaultSQL string
		if err := db.Raw(catalog, column.name).Row().Scan(&notNull, &defaultSQL); err != nil {
			t.Fatal(err)
		}
		matches := defaultSQL == column.literal
		if column.literal == "''" {
			matches = matches || (driver == "sqlite" && defaultSQL == `""`) || (driver == "postgres" && defaultSQL == "''::text")
		}
		if !notNull || !matches {
			t.Fatalf("%s: NOT NULL=%t DEFAULT %q, want %s", column.name, notNull, defaultSQL, column.literal)
		}
		var nulls, defaults int
		if err := db.Raw("SELECT COUNT(*) FROM request_usage WHERE " + column.name + " IS NULL").Row().Scan(&nulls); err != nil {
			t.Fatal(err)
		}
		if err := db.Raw("SELECT COUNT(*) FROM request_usage WHERE " + column.name + " = " + column.literal).Row().Scan(&defaults); err != nil {
			t.Fatal(err)
		}
		if nulls != 0 || defaults != plainRows {
			t.Fatalf("%s: NULL rows=%d, default rows=%d, want 0 and %d", column.name, nulls, defaults, plainRows)
		}
		t.Logf("%s: NOT NULL=%t DEFAULT %s, NULL rows=%d, default rows=%d", column.name, notNull, defaultSQL, nulls, defaults)
	}
}
