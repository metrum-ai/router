// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package smartrouterctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstanceUsageFromUnrelatedWorkingDirectory(t *testing.T) {
	sample, err := os.ReadFile("../../config.minimal.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	t.Chdir(cwd)
	if err := os.WriteFile("env.json", []byte("malformed decoy"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		dir := t.TempDir()
		path := filepath.Join(dir, "router.yaml")
		config := strings.Replace(string(sample), "server:\n", "server:\n  data_dir: data\n", 1)
		config = strings.Replace(config, "    path: usage.sqlite\n", "", 1)
		config = strings.Replace(config, "state_path: router-state.json", "state_path: ledger/state.json", 1)
		if err := os.WriteFile(path, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := LoadInstanceUsageConfig(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, want := cfg.Server.UsageDB.Path, filepath.Join(dir, "data", "ledger", "usage.sqlite"); got != want {
			t.Fatalf("database %q, want %q", got, want)
		}
		if got, want := InstanceFile(cfg, "backup.sqlite"), filepath.Join(dir, "data", "backup.sqlite"); got != want {
			t.Fatalf("backup %q, want %q", got, want)
		}
		absolute := filepath.Join(dir, "custom.sqlite")
		if InstanceFile(cfg, absolute) != absolute {
			t.Fatal("absolute path changed")
		}
	}
}
