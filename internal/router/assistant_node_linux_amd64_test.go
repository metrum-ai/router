// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build assistant_embed

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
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
	cli, extension, err := materializeAssistantRPC(dir)
	if err != nil {
		t.Fatal(err)
	}
	testPackagedRPC(t, node, cli, extension)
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

func testPackagedRPC(t *testing.T, node, cli, extension string) {
	t.Helper()
	home := t.TempDir()
	// Keep the absolute socket path within Linux's sockaddr_un limit.
	sockDir, err := os.MkdirTemp("", "pi-rpc-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(sockDir)
	socket := filepath.Join(sockDir, "tools.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan []string, 1)
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(403)
			return
		}
		switch r.URL.Path {
		case "/tools":
			fmt.Fprint(w, `[{"type":"function","function":{"name":"fixtureTool","description":"Fixture","parameters":{"type":"object","properties":{}}}}]`)
		case "/ready":
			var msg struct{ Tools []string }
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil {
				http.Error(w, "invalid JSON", 400)
				return
			}
			select {
			case ready <- msg.Tools:
			default:
			}
			fmt.Fprint(w, "{}")
		default:
			http.NotFound(w, r)
		}
	})}
	go server.Serve(listener)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, cli, "--mode", "rpc", "--offline", "--no-session", "--no-extensions", "-e", extension, "--tools", "fixtureTool", "--no-mcp", "--no-skills", "--no-context-files", "--no-prompt-templates", "--no-themes")
	cmd.Dir = home
	cmd.Env = []string{"PATH=", "HOME=" + home, "PI_CODING_AGENT_DIR=" + filepath.Join(home, "agent"), "ROUTER_TOOL_SOCKET=" + socket, "ROUTER_TOOL_TOKEN=fixture"}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); cancel(); cmd.Wait() }()
	if _, err := fmt.Fprintln(in, `{"type":"get_state","id":"packaging"}`); err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(out)
	for {
		var response struct {
			Type, ID, Command string
			Success           bool
		}
		if err := dec.Decode(&response); err != nil {
			t.Fatalf("Pi RPC response: %v", err)
		}
		if response.ID != "packaging" {
			continue
		}
		if response.Type != "response" || response.Command != "get_state" || !response.Success {
			t.Fatalf("unexpected Pi response: %+v", response)
		}
		break
	}
	select {
	case tools := <-ready:
		if len(tools) != 1 || tools[0] != "fixtureTool" {
			t.Fatalf("unexpected active tools: %v", tools)
		}
	case <-ctx.Done():
		t.Fatal("packaged extension did not attest its tools")
	}
}
