// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/metrum-ai/router/internal/router"
)

func TestMigrateQuotaDefaultsOnCopy(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "copy.yaml")
	// This fixture represents a pre-migration installation, independent of the
	// current release's runnable examples.
	original := []byte(`server:
  listen: :8080
  identifiers: {mode: passthrough}
providers:
  local:
    dialect: openai-chat
    base_url: http://localhost:8081/v1
    models:
      test: {model: test}
models:
  local:
    strategy: static
    targets:
      - {provider: local, model_ref: test}
# preserve this extension
x-extension: "$UNEXPANDED"
`)
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--quota-defaults", "--config", path, "--month-tokens", "1000"}
	if err := migrateQuotaDefaults(append(args, "--dry-run")); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatal("dry run modified config")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatal("dry run created files")
	}
	if err := migrateQuotaDefaults(append(args, "--write")); err != nil {
		t.Fatal(err)
	}
	after, err = os.ReadFile(path)
	if err != nil || !bytes.Contains(after, []byte("# preserve this extension")) || !bytes.Contains(after, []byte("$UNEXPANDED")) {
		t.Fatal("migration lost unrelated content")
	}
	cfg, err := router.LoadConfig(path)
	if err != nil || cfg.Server.QuotaDefaults.Month.Tokens != 1000 {
		t.Fatalf("staged config invalid: %v", err)
	}
	if err := migrateQuotaDefaults(append(args, "--write")); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(path)
	if !bytes.Equal(again, after) {
		t.Fatal("second write changed content")
	}
	for _, invalid := range [][]string{{"--quota-defaults", "--write", "--unlimited"}, {"--config", path, "--quota-defaults", "--write", "--unlimited"}} {
		if err := migrateQuotaDefaults(invalid); err == nil {
			t.Fatal("accepted invalid migration")
		}
	}
	dbConfig := strings.Replace(string(original), "server:\n", "server:\n  config_source: {mode: database}\n", 1)
	if err := os.WriteFile(path, []byte(dbConfig), 0600); err != nil {
		t.Fatal(err)
	}
	if err := migrateQuotaDefaults(append(args, "--write")); err == nil {
		t.Fatal("accepted DB bootstrap")
	}
}
