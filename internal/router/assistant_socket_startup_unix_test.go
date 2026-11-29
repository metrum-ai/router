// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build assistant_embed && unix

package router

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAssistantStartupConcurrentAdminSocket(t *testing.T) {
	// Use short paths for sockaddr_un and a fresh extraction on every startup.
	parent, err := os.MkdirTemp("", "pi-bind-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(parent)
	data := filepath.Join(parent, "data")
	t.Setenv("DATA_DIR", data)
	cfg := AssistantConfig{Enabled: true}
	cfg.defaults()
	for i := 0; i < 100; i++ {
		h := startAssistantRPCHealth(cfg)
		socket, err := listenAdminUnixSocket(filepath.Join(parent, "admin.sock"))
		got, waitErr := h.wait(t.Context())
		h.cancel()
		if err != nil {
			t.Fatalf("iteration %d bind: %v", i, err)
		}
		if err := socket.Close(); err != nil {
			t.Fatal(err)
		}
		if waitErr != nil || !got.Ready {
			t.Fatalf("iteration %d startup: %+v, %v", i, got, waitErr)
		}
		for _, dir := range []string{"agent", "agent/runtime"} {
			info, err := os.Lstat(filepath.Join(data, dir))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode() != os.ModeDir|0700 {
				t.Fatalf("iteration %d %s mode %v", i, dir, info.Mode())
			}
		}
		if err := os.RemoveAll(data); err != nil {
			t.Fatal(err)
		}
	}
}
