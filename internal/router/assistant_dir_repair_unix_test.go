// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package router

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAssistantDirectoryRepairChecksInodeAndMode(t *testing.T) {
	parent := t.TempDir()
	path := filepath.Join(parent, "agent")
	if err := os.Mkdir(path, 0600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	original := filepath.Join(parent, "original")
	if err := os.Rename(path, original); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(original, path); err != nil {
		t.Fatal(err)
	}
	if repairAssistantDir(path, st) == nil {
		t.Fatal("followed a symlink while repairing")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0600); err != nil {
		t.Fatal(err)
	}
	if repairAssistantDir(path, st) == nil {
		t.Fatal("repaired a replacement directory")
	}
	if err := os.Chmod(path, 0640); err != nil {
		t.Fatal(err)
	}
	st, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if repairAssistantDir(path, st) == nil {
		t.Fatal("repaired a group-readable directory")
	}
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0640 {
		t.Fatal("unexpected mode change")
	}
}
