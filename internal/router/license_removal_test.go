// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestL001LoadConfigWithoutLicenseBlockEmitsNoWarning(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	writeMinimalYAMLConfig(t, path, "")
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg == nil {
		t.Fatal("expected config")
	}
	if strings.Contains(buf.String(), "server.license") {
		t.Fatalf("unexpected license warning: %s", buf.String())
	}
}

func TestL002LoadConfigWithLegacyLicenseBlockRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	legacy := `
  license: {}
`
	writeMinimalYAMLConfig(t, path, legacy)
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	_, err := LoadConfig(path)
	if err == nil {
		t.Fatal("expected server.license rejection")
	}
	if !strings.Contains(err.Error(), "server.license") || !strings.Contains(err.Error(), "rejected in 4.0.0") || !strings.Contains(err.Error(), "remove the server.license block") {
		t.Fatalf("rejection missing version guidance: %v", err)
	}
	if strings.Contains(buf.String(), "server.license") {
		t.Fatalf("rejection must not also warn: %s", buf.String())
	}
}

func writeMinimalYAMLConfig(t *testing.T, path, serverExtra string) {
	t.Helper()
	content := `server:
  quota_defaults: {day: {requests: 5000}}
  listen: ":0"
  identifiers:
    mode: passthrough
  cache:
    enabled: false
  usage_db:
    enable: false
    migration_policy: auto-safe
  logging:
    path: ` + filepath.Join(filepath.Dir(path), "requests.jsonl") + `
` + serverExtra + `
state_path: ` + filepath.Join(filepath.Dir(path), "state.json") + `
providers:
  mock:
    base_url: http://127.0.0.1:9/v1
    dialect: openai-chat
    api_key: secret
    api_key_env: MOCK_API_KEY
    key_id: mock-key
models:
  default:
    strategy: static
    targets:
      - provider: mock
        model: mock-model
callers:
  - id: alice
    token_hash: ` + configAdminTestTokenHash() + `
    token_id: rtr_admin_api_test_harness
    allow: [default]
`
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
