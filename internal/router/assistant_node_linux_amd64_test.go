// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build assistant_embed

package router

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestEmbeddedAssistantNodeCleanPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	var wg sync.WaitGroup
	var paths [2]string
	var errs [2]error
	for i := range paths {
		wg.Add(1)
		go func() { defer wg.Done(); paths[i], errs[i] = assistantNodeExecutable(dir, "auto") }()
	}
	wg.Wait()
	if errs[0] != nil || errs[1] != nil || paths[0] != paths[1] {
		t.Fatalf("concurrent materialization: paths %v errors %v", paths, errs)
	}
	node := paths[0]
	cmd := exec.Command(node, "--version")
	cmd.Env = []string{"PATH=", "HOME=" + dir}
	if b, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(b)) != "v24.22.3" {
		t.Fatalf("embedded Node version %q: %v", b, err)
	}
	entry, err := materializeAssistantAgent(dir)
	if err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(node, "--input-type=module", "-e", `await import("./adapter.mjs"); const sdk=await import("@earendil-works/pi-coding-agent"); if(typeof sdk.createAgentSession!=="function")process.exit(1);`)
	cmd.Dir = filepath.Dir(entry)
	cmd.Env = []string{"PATH=", "HOME=" + dir, "PI_OFFLINE=1"}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("packaged SDK import: %v %s", err, b)
	}
	// Retain a discoverable system executable: corrupt embedded content must
	// fail verification even when a fallback would otherwise be available.
	fallback := t.TempDir()
	if err := os.WriteFile(filepath.Join(fallback, "node"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fallback)
	if err := os.Chmod(node, 0700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(node, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt([]byte{0}, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(node, 0500); err != nil {
		t.Fatal(err)
	}
	if _, err := assistantNodeExecutable(dir, "auto"); err == nil {
		t.Fatal("accepted tampered executable")
	}
	if got, err := assistantNodeExecutable(dir, "system"); err != nil || got != filepath.Join(fallback, "node") {
		t.Fatalf("explicit system fallback: got %q err %v", got, err)
	}
	if err := os.Remove(node); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(fallback, "node"), node); err != nil {
		t.Fatal(err)
	}
	if _, err := assistantNodeExecutable(dir, "embedded"); err == nil {
		t.Fatal("accepted linked executable")
	}
}

func TestAssistantNodeBadModeOrUnsafeRoot(t *testing.T) {
	root := t.TempDir()
	if _, err := assistantNodeExecutable(root, "surprise"); err == nil {
		t.Fatal("accepted unknown mode")
	}
	if err := os.Chmod(root, 0777); err != nil {
		t.Fatal(err)
	}
	if _, err := assistantNodeExecutable(root, "embedded"); err == nil {
		t.Fatal("accepted a publicly writable data directory")
	}
}
