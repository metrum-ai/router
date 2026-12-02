// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"os"
	"testing"

	"gorm.io/gorm"
)

// TestAdminE2EInventory exports the production mount inventory for the binary
// end-to-end suite. Neither a database query nor a handler is needed here.
func TestAdminE2EInventory(t *testing.T) {
	path := os.Getenv("ADMIN_E2E_INVENTORY")
	if path == "" {
		t.Skip("inventory export requested by make admin-e2e")
	}
	service := &Service{usage: &usageStore{db: &gorm.DB{}}, adminKeys: &adminKeyStore{}}
	registry, err := service.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	type entry struct{ ID, Method, Path string }
	var inventory []entry
	for _, op := range registry.Operations() {
		inventory = append(inventory, entry{op.ID, op.Method, op.Path})
	}
	data, err := json.Marshal(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
}
