// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type rpcFixture struct {
	c        *assistantRPCClient
	commands *json.Decoder
	events   *io.PipeWriter
	ctx      context.Context
}

func newRPCFixture(t *testing.T) *rpcFixture {
	t.Helper()
	out, events := io.Pipe()
	commands, in := io.Pipe()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	c := newAssistantRPCClient(out, in)
	t.Cleanup(func() { cancel(); c.Close(); events.Close(); commands.Close() })
	return &rpcFixture{c, json.NewDecoder(commands), events, ctx}
}
func (f *rpcFixture) command(t *testing.T, want string) map[string]string {
	t.Helper()
	var cmd map[string]string
	if err := f.commands.Decode(&cmd); err != nil || cmd["type"] != want || cmd["id"] == "" {
		t.Fatal("incorrect RPC command", err)
	}
	return cmd
}
func (f *rpcFixture) reply(t *testing.T, cmd map[string]string, data any) {
	t.Helper()
	if err := json.NewEncoder(f.events).Encode(map[string]any{"type": "response", "id": cmd["id"], "command": cmd["type"], "success": true, "data": data}); err != nil {
		t.Fatal(err)
	}
}
func TestAssistantRPCProbeModel(t *testing.T) {
	f := newRPCFixture(t)
	if _, err := f.c.Probe(f.ctx, "private-output"); !errors.Is(err, errPiProtocol) {
		t.Fatal("accepted unsupported version")
	}
	done := make(chan error, 1)
	go func() {
		info, err := f.c.Probe(f.ctx, "1.6.0")
		if err == nil && (info.Version != "1.6.0" || info.Provider != "fixture" || info.Model != "before" || len(info.Commands) != 1 || info.Commands[0] != "chart") {
			err = errors.New("unexpected probe")
		}
		if err == nil {
			err = f.c.SetModel(f.ctx, "fixture", "after")
		}
		done <- err
	}()
	state := f.command(t, "get_state")
	f.reply(t, state, map[string]any{"model": map[string]string{"provider": "fixture", "id": "before"}})
	list := f.command(t, "get_commands")
	f.reply(t, list, map[string]any{"commands": []any{map[string]string{"name": "chart"}}})
	model := f.command(t, "set_model")
	if model["provider"] != "fixture" || model["modelId"] != "after" || model["id"] == list["id"] {
		t.Fatal("incorrect model command")
	}
	f.reply(t, model, map[string]string{"id": "after", "provider": "fixture"})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
func TestAssistantRPCPromptSettlement(t *testing.T) {
	f := newRPCFixture(t)
	done := make(chan error, 1)
	var text strings.Builder
	go func() { done <- f.c.Prompt(f.ctx, "request", func(s string) { text.WriteString(s) }) }()
	cmd := f.command(t, "prompt")
	io.WriteString(f.events, `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"first\u2028"}}`+"\r\n")
	f.reply(t, cmd, map[string]string{"disposition": "started"})
	io.WriteString(f.events, `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"private"}}
{"type":"agent_end","willRetry":true}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"second"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"stop"}}
`)
	select {
	case <-done:
		t.Fatal("prompt finished before settlement")
	default:
	}
	io.WriteString(f.events, "{\"type\":\"agent_settled\",\"aborted\":false}\n")
	if err := <-done; err != nil || text.String() != "first\u2028second" {
		t.Fatal("incorrect prompt result", err)
	}
}
func TestAssistantRPCAbortCorrelation(t *testing.T) {
	f := newRPCFixture(t)
	prompt := make(chan error, 1)
	abort := make(chan error, 1)
	go func() { prompt <- f.c.Prompt(f.ctx, "private", nil) }()
	p := f.command(t, "prompt")
	go func() { abort <- f.c.Abort(f.ctx) }()
	a := f.command(t, "abort")
	f.reply(t, a, nil)
	if err := <-abort; err != nil {
		t.Fatal(err)
	}
	f.reply(t, p, map[string]string{"disposition": "started"})
	io.WriteString(f.events, "{\"type\":\"agent_settled\",\"aborted\":true}\n")
	if !errors.Is(<-prompt, context.Canceled) {
		t.Fatal("missing cancellation")
	}
}
func TestAssistantRPCFailures(t *testing.T) {
	for _, tc := range []struct {
		name, wire string
		want       error
	}{
		{"response rejection", `{"id":"1","type":"response","command":"prompt","success":false,"error":"private"}` + "\n", errPiUnavailable},
		{"mismatched id", `{"id":"other","type":"response","command":"prompt","success":true}` + "\n", errPiProtocol},
		{"mismatched command", `{"id":"1","type":"response","command":"get_state","success":true}` + "\n", errPiProtocol},
		{"oversize", strings.Repeat("x", assistantModelBytes+2), errAssistantSize},
		{"partial", `{"type":"agent_settled"}`, errPiProtocol},
		{"handled", `{"id":"1","type":"response","command":"prompt","success":true,"data":{"disposition":"handled"}}` + "\n", nil},
		{"length after partial text", `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"partial"}}
{"type":"message_end","message":{"role":"assistant","stopReason":"length","usage":{"totalTokens":14,"output":9}}}
{"type":"agent_settled","aborted":false}
{"id":"1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}
`, errAssistantTokens},
		{"provider", `{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"private"}}
{"type":"agent_settled","aborted":false}
{"id":"1","type":"response","command":"prompt","success":true,"data":{"disposition":"started"}}
`, errAssistantModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRPCFixture(t)
			done := make(chan error, 1)
			go func() { done <- f.c.Prompt(f.ctx, "private", nil) }()
			f.command(t, "prompt")
			io.WriteString(f.events, tc.wire)
			f.events.Close()
			if err := <-done; !errors.Is(err, tc.want) {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}
func TestAssistantRPCCancelDrains(t *testing.T) {
	f := newRPCFixture(t)
	ctx, cancel := context.WithCancel(f.ctx)
	done := make(chan error, 1)
	started := make(chan struct{})
	go func() { done <- f.c.Prompt(ctx, "private", func(string) { close(started) }) }()
	cmd := f.command(t, "prompt")
	f.reply(t, cmd, map[string]string{"disposition": "started"})
	io.WriteString(f.events, `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"started"}}`+"\n")
	<-started
	cancel()
	a := f.command(t, "abort")
	f.reply(t, a, nil)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-f.c.readDone:
	case <-f.ctx.Done():
		t.Fatal("reader did not exit")
	}
}

// Set ROUTER_TEST_PI_CLI to the pinned Pi CLI entrypoint to run this offline smoke.
func TestAssistantRPCPinnedCLI(t *testing.T) {
	cli := os.Getenv("ROUTER_TEST_PI_CLI")
	if cli == "" {
		t.Skip("ROUTER_TEST_PI_CLI is unset")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	env := []string{"HOME=" + root, "PI_CODING_AGENT_DIR=" + root, "PI_OFFLINE=1"}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	versionCmd := exec.CommandContext(ctx, node, cli, "--version")
	versionCmd.Env = env
	versionCmd.Dir = root
	version, err := versionCmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Error("wrong provider path")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+`{"id":"a","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"fixture reply"},"finish_reason":null}]}`+"\n\n")
		fmt.Fprint(w, "data: "+`{"id":"a","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	models := fmt.Sprintf(`{"providers":{"fixture":{"baseUrl":%q,"api":"openai-completions","apiKey":"fixture-key","models":[{"id":"fixture","name":"fixture","input":["text"],"contextWindow":32768,"maxTokens":512}]}}}`, upstream.URL+"/v1")
	if err := os.WriteFile(filepath.Join(root, "models.json"), []byte(models), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, node, cli, "--mode", "rpc", "--provider", "fixture", "--model", "fixture", "--no-tools", "--no-extensions", "--no-mcp", "--no-context-files", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-session", "--no-approve", "--offline")
	cmd.Env = env
	cmd.Dir = root
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := newAssistantRPCClient(out, in)
	defer func() { c.Close(); cancel(); cmd.Wait() }()
	info, err := c.Probe(ctx, strings.TrimSpace(string(version)))
	if err != nil || info.Provider != "fixture" || info.Model != "fixture" {
		t.Fatal("probe failed", err)
	}
	if err := c.SetModel(ctx, "fixture", "fixture"); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	if err := c.Prompt(ctx, "Hello", func(s string) { text.WriteString(s) }); err != nil || text.String() != "fixture reply" {
		t.Fatal("native RPC prompt failed", err)
	}
}

func TestAssistantRPCBoundedText(t *testing.T) {
	f := newRPCFixture(t)
	done := make(chan error, 1)
	var displayed int
	go func() { done <- f.c.Prompt(f.ctx, "fixture", func(s string) { displayed += len(s) }) }()
	cmd := f.command(t, "prompt")
	f.reply(t, cmd, map[string]string{"disposition": "started"})
	delta := strings.Repeat("z", assistantModelBytes/2+1)
	record := map[string]any{"type": "message_update", "assistantMessageEvent": map[string]string{"type": "text_delta", "delta": delta}}
	writer := json.NewEncoder(f.events)
	if err := writer.Encode(record); err != nil {
		t.Fatal(err)
	}
	if err := writer.Encode(record); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, errAssistantSize) || displayed != len(delta) {
		t.Fatal("text exceeded run limit", err)
	}
}

func TestAssistantRPCBlockedWriteDeadline(t *testing.T) {
	f := newRPCFixture(t)
	ctx, cancel := context.WithTimeout(f.ctx, 50*time.Millisecond)
	defer cancel()
	if err := f.c.Abort(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	select {
	case <-f.c.readDone:
	case <-f.ctx.Done():
		t.Fatal("blocked pipe remained open")
	}
}
