// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
)

func TestVersionedStateFileKeepsPrimaryAfterPartialWrite(t *testing.T) {
	const helper = "ROUTER_TEST_QUOTA_PARTIAL_WRITE"
	if os.Getenv(helper) == "1" {
		// Limit only the child so the backup fits but the new file cannot.
		signal.Ignore(syscall.SIGXFSZ)
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 8, Max: 8}); err != nil {
			t.Fatal(err)
		}
		if err := writeVersionedStateFile("state.json", []byte("replacement")); err == nil {
			t.Fatal("expected a staging write error")
		}
		return
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := writeVersionedStateFile(path, []byte("original")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestVersionedStateFileKeepsPrimaryAfterPartialWrite$")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), helper+"=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("limited write: %v: %s", err, output)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "original" {
		t.Fatalf("primary after partial write = %q, %v", raw, err)
	}
}

func TestVersionedStateFileReplacesBroadBackupPermissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "quota", "state")
	if err := writeVersionedStateFile(path, []byte("first")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path+".bak", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path+".bak", 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeVersionedStateFile(path, []byte("second")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{filepath.Dir(path), path, path + ".bak"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s allows group or other access: %o", filepath.Base(name), info.Mode().Perm())
		}
	}
}
