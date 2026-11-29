// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package router

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestAdminUnixSocketListenerRejectsUnsafeParent(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := listenAdminUnixSocket(filepath.Join(dir, "admin.sock")); err == nil || !strings.Contains(err.Error(), "writable by other users") {
		t.Fatalf("listener in world-writable non-sticky parent error=%v", err)
	}
}

func TestAdminSocketBindMaskPreservesPrivateRuntimeDirectories(t *testing.T) {
	dir := t.TempDir()
	// Force the exact overlap between socket bind and runtime extraction.
	previous := syscall.Umask(adminSocketBindUmask)
	defer syscall.Umask(previous)
	agent := filepath.Join(dir, "agent")
	if err := os.Mkdir(agent, 0700); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(agent)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0700 {
		t.Fatalf("private agent directory mode %o", st.Mode().Perm())
	}
	if err := os.Mkdir(filepath.Join(agent, "runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "admin.sock")
	ln, err := listenAdminUnixSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	st, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0077 != 0 {
		t.Fatalf("initial socket mode %o", st.Mode().Perm())
	}
}
