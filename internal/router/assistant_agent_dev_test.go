// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !assistant_embed

package router

import (
	"os"
	"path/filepath"
	"testing"
)

func requireAssistantIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("ROUTER_ASSISTANT_DEV_DIR") == "" {
		t.Skip("source integration requires a prepared ROUTER_ASSISTANT_DEV_DIR")
	}
}

func TestAssistantDevelopmentRuntime(t *testing.T) {
	if hasEmbeddedNode {
		t.Fatal("source build unexpectedly embeds Node")
	}
	root := t.TempDir()
	t.Setenv("PATH", root)
	if _, err := assistantNodeExecutable(root, "embedded"); err == nil {
		t.Fatal("source build accepted embedded mode")
	}
	for _, dir := range []string{"", "relative", root} {
		t.Setenv("ROUTER_ASSISTANT_DEV_DIR", dir)
		if _, err := materializeAssistantAgent(root); err == nil {
			t.Fatalf("accepted unprepared development directory %q", dir)
		}
	}
	sdk := filepath.Join(root, "node_modules", "@earendil-works", "pi-coding-agent")
	if err := os.MkdirAll(sdk, 0700); err != nil {
		t.Fatal(err)
	}
	entry := filepath.Join(root, "adapter.mjs")
	for _, path := range []string{entry, filepath.Join(sdk, "package.json")} {
		if err := os.WriteFile(path, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := materializeAssistantAgent(root)
	if err != nil || got != entry {
		t.Fatalf("development entry %q: %v", got, err)
	}
}
