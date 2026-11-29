// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build assistant_embed

package router

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestMaterializeAssistantAgent(t *testing.T) {
	dataDir := t.TempDir()
	var wg sync.WaitGroup
	var entries [2]string
	var errs [2]error
	for i := range entries {
		wg.Add(1)
		go func() { defer wg.Done(); entries[i], errs[i] = materializeAssistantAgent(dataDir) }()
	}
	wg.Wait()
	if err := errors.Join(errs[:]...); err != nil {
		t.Fatal(err)
	}
	if entries[0] != entries[1] {
		t.Fatal("concurrent starts published different runtimes")
	}
	entry := entries[0]
	dir := filepath.Dir(entry)
	for _, name := range []string{"sbom.spdx.json", "THIRD_PARTY_NOTICES.txt", "node_modules/@earendil-works/pi-coding-agent/package.json"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	// This also catches a stale embedded payload after editing the adapter.
	want, err := os.ReadFile("../../agent/adapter.mjs")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(entry)
	if err != nil || !bytes.Equal(want, got) {
		t.Fatal("regenerate the embedded assistant asset after changing the adapter")
	}
	lock, err := os.ReadFile("../../agent/package-lock.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := os.ReadFile(filepath.Join(dir, "sbom.spdx.json"))
	if err != nil {
		t.Fatal(err)
	}
	var sbom struct {
		DocumentNamespace string `json:"documentNamespace"`
	}
	if err := json.Unmarshal(manifest, &sbom); err != nil || !strings.HasSuffix(sbom.DocumentNamespace, fmt.Sprintf("/%x", sha256.Sum256(lock))) {
		t.Fatal("embedded dependency payload is stale")
	}
	t.Run("system Node import", func(t *testing.T) {
		node, err := exec.LookPath("node")
		if err != nil {
			t.Skip("system Node unavailable")
		}
		cmd := exec.Command(node, "--input-type=module", "-e", `
 await import("./adapter.mjs");
 const sdk = await import("@earendil-works/pi-coding-agent");
 if (typeof sdk.createAgentSession !== "function") throw Error("missing createAgentSession");
 `)
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + t.TempDir(), "PI_OFFLINE=1"}
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("import: %v: %s", err, b)
		}
	})
	extra := filepath.Join(dir, "unexpected.mjs")
	if err := os.WriteFile(extra, []byte("export {};"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := materializeAssistantAgent(dataDir); err == nil {
		t.Fatal("accepted unexpected module")
	}
	if err := os.Remove(extra); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry, []byte("export {};"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := materializeAssistantAgent(dataDir); err == nil {
		t.Fatal("accepted modified entry")
	}
}

func TestMaterializeAssistantAgentRejectsLinkedRuntime(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "agent")); err != nil {
		t.Skip(err)
	}
	if _, err := materializeAssistantAgent(dir); err == nil {
		t.Fatal("accepted symlink instead of private agent directory")
	}
}

func requireAssistantIntegration(t *testing.T) { t.Helper() }
