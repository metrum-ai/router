// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Frozen pre-RPC exchange for the existing compatibility fixtures.
func executeAssistantPi(ctx context.Context, node, entry, dataDir string, run assistantPiRun, call func(string, json.RawMessage) (any, error), onText func(string)) (result error) {
	dir, err := os.MkdirTemp(dataDir, "assistant-run-")
	if err != nil {
		return errPiUnavailable
	}
	defer os.RemoveAll(dir)
	for _, name := range []string{"agent", "sessions", "work", "home", "tmp"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			return errPiUnavailable
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, entry)
	cmd.Dir = filepath.Join(dir, "work")
	cmd.Env = []string{
		"HOME=" + filepath.Join(dir, "home"),
		"USERPROFILE=" + filepath.Join(dir, "home"),
		"TMPDIR=" + filepath.Join(dir, "tmp"),
		"TEMP=" + filepath.Join(dir, "tmp"),
		"TMP=" + filepath.Join(dir, "tmp"),
		"PI_CODING_AGENT_DIR=" + filepath.Join(dir, "agent"),
		"PI_CODING_AGENT_SESSION_DIR=" + filepath.Join(dir, "sessions"),
	}
	// stderr is intentionally discarded. Only stdout frames cross this boundary.
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return errPiUnavailable
	}
	defer stdout.Close()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return errPiUnavailable
	}
	defer stdin.Close()
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errPiUnavailable
	}
	// Closing both parent descriptors on cancellation also unblocks IPC if
	// a child has left an inherited descriptor open elsewhere.
	stop := context.AfterFunc(ctx, func() {
		stdin.Close()
		stdout.Close()
	})
	defer func() {
		stdin.Close()
		stdout.Close()
		if result != nil {
			cancel()
		}
		// A completion frame does not entitle the child to linger after EOF.
		timer := time.AfterFunc(2*time.Second, func() { _ = cmd.Process.Kill() })
		waitErr := cmd.Wait()
		timer.Stop()
		stop()
		if result == nil && waitErr != nil {
			result = errPiUnavailable
		}
	}()
	result = assistantPiExchange(ctx, stdin, stdout, run, call, onText)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return result
}

func assistantPiExchange(ctx context.Context, w io.Writer, r io.Reader, run assistantPiRun, call func(string, json.RawMessage) (any, error), onText func(string)) error {
	allowed := map[string]bool{}
	for _, tool := range run.Tools {
		fn, _ := tool["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if tool["type"] == "function" && name != "" {
			allowed[name] = true
		}
	}
	if err := assistantPiWrite(w, run); err != nil {
		return err
	}
	seen := map[string]bool{}
	textBytes := 0
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), assistantModelBytes+1)
	for scan.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		var msg struct {
			Type, Text, ID, Name, Class string
			Args                        json.RawMessage
		}
		if err := json.Unmarshal(scan.Bytes(), &msg); err != nil {
			return errPiProtocol
		}
		switch msg.Type {
		case "text":
			if msg.Text == "" {
				return errPiProtocol
			}
			textBytes += len(msg.Text)
			if textBytes > assistantModelBytes {
				return errAssistantSize
			}
			if onText != nil {
				onText(msg.Text)
			}
		case "tool", "tool_error":
			if msg.Type == "tool_error" {
				if msg.Class != "invalid-arguments" && msg.Class != "forbidden" {
					return errPiProtocol
				}
				if seen[msg.ID] {
					continue
				}
			}
			if len(seen) >= run.MaxToolCalls {
				return errAssistantCalls
			}
			if msg.ID == "" || len(msg.ID) > 256 || seen[msg.ID] {
				return errAssistantCall
			}
			seen[msg.ID] = true
			if msg.Type == "tool_error" {
				name := msg.Name
				if !allowed[name] {
					name = "unknown"
				}
				slog.Warn("assistant_tool_failed", "tool", name, "class", msg.Class)
				continue
			}
			if err := assistantPiToolResult(w, msg.ID, msg.Name, msg.Args, allowed[msg.Name], call); err != nil {
				return err
			}
		case "done":
			return nil
		case "error":
			return assistantPiFailure(msg.Class)
		default:
			return errPiProtocol
		}
	}
	if errors.Is(scan.Err(), bufio.ErrTooLong) {
		return errAssistantSize
	}
	return errPiProtocol
}

func assistantPiFailure(class string) error {
	for _, f := range []assistantFailure{errAssistantRounds, errAssistantCalls, errAssistantTokens, errAssistantTool, errAssistantCall, errAssistantSize, errAssistantInput, errAssistantModel, errAssistantNetwork, errAssistantConfig} {
		if class == f.class {
			return f
		}
	}
	switch strings.TrimSpace(class) {
	case "assistant-timeout":
		return context.DeadlineExceeded
	case "assistant-canceled":
		return context.Canceled
	}
	return errPiProtocol
}
