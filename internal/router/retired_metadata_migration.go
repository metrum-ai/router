// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"fmt"
	"gorm.io/gorm"
)

func retiredMetadataMigration(scope string, version int) MigrationDefinition {
	apply, verify := applyRetiredServerMetadata, verifyRetiredServerMetadata
	applyName, verifyName := "applyRetiredServerMetadata", "verifyRetiredServerMetadata"
	if scope == usageMigrationScope {
		apply, verify = applyRetiredRequestMetadata, verifyRetiredRequestMetadata
		applyName, verifyName = "applyRetiredRequestMetadata", "verifyRetiredRequestMetadata"
	}
	key := scope + ".retired-metadata.v1"
	return MigrationDefinition{
		ID: 2026121001, Scope: scope, Name: "remove obsolete deployment metadata", Release: "2026.12",
		SchemaVersion: version, Checksum: MigrationChecksum(key), Dependencies: []int{2026111630},
		Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey: key + "@" + applyName, PostconditionKey: key + "@" + verifyName,
		ExecutionMode: "transactional", LockClass: "online", TimeoutClass: "bounded", Apply: apply, Verify: verify,
	}
}

var retiredServerColumns = []string{"license_enabled", "license_path", "license_state_path"}
var retiredRequestColumns = []string{"license_status", "license_reason", "license_id", "license_customer_id", "license_sku", "license_key_id", "license_expiry", "license_grace_active"}

func applyRetiredServerMetadata(db *gorm.DB) error {
	return checkRetiredColumns(db, "router_config_server", retiredServerColumns, true)
}
func verifyRetiredServerMetadata(db *gorm.DB) error {
	return checkRetiredColumns(db, "router_config_server", retiredServerColumns, false)
}
func applyRetiredRequestMetadata(db *gorm.DB) error {
	for _, index := range []string{"idx_request_usage_license_status", "idx_request_usage_license_reason"} {
		// The migration definition supplies the table and column or index names from fixed schema lists.
		// nosemgrep: go.lang.security.audit.database.string-formatted-query.string-formatted-query
		if err := db.Exec("DROP INDEX IF EXISTS " + index).Error; err != nil {
			return err
		}
	}
	return checkRetiredColumns(db, "request_usage", retiredRequestColumns, true)
}
func verifyRetiredRequestMetadata(db *gorm.DB) error {
	return checkRetiredColumns(db, "request_usage", retiredRequestColumns, false)
}

// Table and column identifiers come exclusively from the migration definition.
func checkRetiredColumns(db *gorm.DB, table string, retired []string, drop bool) error {
	columns, err := db.Migrator().ColumnTypes(table)
	if err != nil {
		return err
	}
	for _, column := range columns {
		for _, name := range retired {
			if column.Name() != name {
				continue
			}
			if !drop {
				return fmt.Errorf("obsolete column %s.%s remains", table, name)
			}
			// The migration definition supplies the table and column or index names from fixed schema lists.
			// nosemgrep: go.lang.security.audit.database.string-formatted-query.string-formatted-query
			if err := db.Exec("ALTER TABLE " + table + " DROP COLUMN " + name).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
