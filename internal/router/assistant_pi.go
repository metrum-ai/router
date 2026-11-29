// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
	"bytes"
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

var (
	errPiUnavailable = assistantFailure{class: "agent-unavailable", reason: "The assistant runtime is unavailable."}
	errPiProtocol    = assistantFailure{class: "agent-protocol", reason: "The assistant runtime returned an invalid response."}
)

type assistantPiRun struct {
	Type         string             `json:"type"`
	Model        string             `json:"model"`
	BaseURL      string             `json:"baseURL"`
	Token        string             `json:"token"`
	Messages     []assistantMessage `json:"messages"`
	Tools        []map[string]any   `json:"tools"`
	MaxTokens    int                `json:"maxTokens"`
	MaxRounds    int                `json:"maxRounds"`
	MaxToolCalls int                `json:"maxToolCalls"`
}

func (s *Service) runAssistantPi(ctx context.Context, cfg AssistantConfig, messages []assistantMessage, tools []map[string]any, call func(string, json.RawMessage) (any, error), onText func(string)) (int, error) {
	cfg.defaults()
	if !cfg.Enabled || cfg.validate() != nil {
		return 0, errAssistantConfig
	}
	timeout, _ := time.ParseDuration(cfg.Timeout)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if len(messages) == 0 || len(messages) > 128 || len(tools) > 128 {
		return 0, errAssistantSize
	}
	filtered := make([]assistantMessage, 0, len(messages))
	size := 0
	for _, m := range messages {
		if m.Role != "user" && m.Role != "assistant" {
			return 0, errAssistantInput
		}
		if strings.TrimSpace(m.Content) == "" {
			return 0, errAssistantInput
		}
		size += len(m.Content)
		if size > assistantModelBytes {
			return 0, errAssistantSize
		}
		content, err := assistantFilterText(m.Content)
		if err != nil {
			return 0, err
		}
		filtered = append(filtered, assistantMessage{Role: m.Role, Content: content})
	}
	if filtered[len(filtered)-1].Role != "user" {
		return 0, errAssistantInput
	}
	dataDir := os.Getenv("DATA_DIR")
	if dataDir == "" {
		return 0, errPiUnavailable
	}
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return 0, errPiUnavailable
	}
	node, err := exec.LookPath("node")
	if err != nil {
		return 0, errPiUnavailable
	}
	if !filepath.IsAbs(node) {
		return 0, errPiUnavailable
	}
	entry, err := materializeAssistantAgent(dataDir)
	if err != nil {
		return 0, errPiUnavailable
	}
	relay, err := s.newAssistantRelay(ctx, cfg)
	if err != nil {
		return 0, err
	}
	if tools == nil {
		tools = []map[string]any{}
	}
	run := assistantPiRun{
		Type: "run", Model: cfg.Model, BaseURL: relay.URL, Token: relay.Token,
		Messages: filtered, Tools: tools, MaxTokens: cfg.MaxTokens,
		MaxRounds: cfg.MaxRounds, MaxToolCalls: cfg.MaxToolCalls,
	}
	err = func() error {
		defer relay.Close()
		return executeAssistantPi(ctx, node, entry, dataDir, run, call, onText)
	}()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		} else if failure := relay.Failure(); failure != nil {
			err = failure
		}
	}
	return relay.Usage(), err
}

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

func assistantPiWrite(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil || len(data) > assistantModelBytes {
		return errAssistantSize
	}
	_, err = w.Write(append(data, '\n'))
	if err != nil {
		return errPiUnavailable
	}
	return nil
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

func assistantPiToolResult(w io.Writer, id, name string, args json.RawMessage, offered bool, call func(string, json.RawMessage) (any, error)) error {
	writeFailure := func(issue assistantToolError) error {
		return assistantPiWrite(w, map[string]any{"type": "result", "id": id, "error": issue})
	}
	var issue assistantToolError
	switch {
	case !offered:
		name = "unknown"
		issue = forbiddenTool
	case !bytes.HasPrefix(bytes.TrimSpace(args), []byte("{")):
		issue = invalidToolArgs
	case call == nil:
		issue = unavailableTool
	default:
		value, err := call(name, args)
		if err != nil {
			// The handler already logged and audited this dispatched failure.
			return writeFailure(classifyAssistantToolError(err))
		}
		raw, err := json.Marshal(value)
		if err == nil && len(raw) <= assistantModelBytes {
			safe, err := assistantFilterText(string(raw))
			if err == nil && json.Valid([]byte(safe)) {
				err = assistantPiWrite(w, map[string]any{"type": "result", "id": id, "data": json.RawMessage(safe)})
				if !errors.Is(err, errAssistantSize) {
					return err
				}
			}
		}
		issue = internalToolError
	}
	slog.Warn("assistant_tool_failed", "tool", name, "class", issue.Class)
	return writeFailure(issue)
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
