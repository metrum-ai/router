// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServingStoragePathsUseInstanceBase(t *testing.T) {
	t.Setenv("MOCK_API_KEY", "fixture")
	t.Chdir(t.TempDir())
	for _, dataDir := range []string{"", "local-data"} {
		dir := t.TempDir()
		base := filepath.Join(dir, dataDir)
		path := filepath.Join(dir, "config.yaml")
		doc := strings.Replace(serveAuthCanonicalYAML(), "server:\n", "server:\n  data_dir: "+dataDir+"\n", 1)
		doc += "state_path: state/counters.json\n"
		if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadConfigForServe(path)
		if err != nil {
			t.Fatal(err)
		}
		for got, want := range map[string]string{
			cfg.StatePath:           filepath.Join(base, "state/counters.json"),
			cfg.Server.Logging.Path: filepath.Join(base, "requests.jsonl"),
			cfg.Server.UsageDB.Path: filepath.Join(base, "state/usage.sqlite"),
		} {
			if got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		}
		stored, err := os.ReadFile(path)
		if err != nil || string(stored) != doc {
			t.Fatalf("source config changed: %v", err)
		}
	}
}

func TestServingConfigResolvesRelativeAdminSocket(t *testing.T) {
	t.Setenv("MOCK_API_KEY", "fixture")
	dir := t.TempDir()
	path := filepath.Join(dir, "router.yaml")
	doc := "admin:\n  unix_socket: {path: admin.sock}\n" + serveAuthCanonicalYAML()
	if err := os.WriteFile(path, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfigForServe(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.Admin.UnixSocket.Path, filepath.Join(dir, "admin.sock"); got != want {
		t.Fatalf("admin socket = %q, want %q", got, want)
	}
}
