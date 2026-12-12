// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package smartrouterctl

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCopySQLiteFamilyCreatesPrivateBackup(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "backup", "usage.sqlite")
	suffixes := []string{"", "-wal", "-shm"}
	for _, suffix := range suffixes {
		if err := os.WriteFile(src+suffix, []byte("usage"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Old databases and sidecars can have broader permissions.
		if err := os.Chmod(src+suffix, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := copySQLiteFamily(src, dst); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Dir(dst), dst, dst + "-wal", dst + "-shm"} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has group or other permissions: %o", filepath.Base(path), info.Mode().Perm())
		}
	}
}
