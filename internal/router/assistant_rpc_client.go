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

	"strconv"
	"sync"
	"time"
)

// The launcher supplies stdout and stdin pipes whose Close interrupts outstanding I/O.
// Close the client before waiting on the child. The launcher owns process termination.
type assistantRPCClient struct {
	out      io.ReadCloser
	in       io.WriteCloser
	writer   chan struct{}
	mu       sync.Mutex
	next     uint64
	pending  map[string]chan rpcRecord
	run      *rpcRun
	done     chan struct{}
	readDone chan struct{}
	failure  error
}

type rpcRecord struct {
	wireBytes         int
	Type, ID, Command string
	Success           *bool
	Data              json.RawMessage
	Aborted           *bool
	Message           struct {
		Role, StopReason string
		Usage            struct{ TotalTokens, Output int }
	}
	AssistantMessageEvent struct{ Type, Delta string }
	Method                string
}

type rpcRun struct {
	events chan rpcRecord
	done   chan struct{}
}

type assistantRPCInfo struct {
	Version, Provider, Model, API, ThinkingLevel string
	Commands                                     []string
}

func newAssistantRPCClient(stdout io.ReadCloser, stdin io.WriteCloser) *assistantRPCClient {
	c := &assistantRPCClient{out: stdout, in: stdin, writer: make(chan struct{}, 1), pending: map[string]chan rpcRecord{}, done: make(chan struct{}), readDone: make(chan struct{})}
	go c.read()
	return c
}

func (c *assistantRPCClient) stop(err error) {
	c.mu.Lock()
	if c.failure != nil {
		c.mu.Unlock()
		return
	}
	c.failure = err
	close(c.done)
	c.mu.Unlock()
	c.in.Close()
	c.out.Close()
}

func (c *assistantRPCClient) Close()          { c.stop(errPiUnavailable); <-c.readDone }
func (c *assistantRPCClient) terminal() error { c.mu.Lock(); defer c.mu.Unlock(); return c.failure }

func (c *assistantRPCClient) read() {
	defer close(c.readDone)
	scan := bufio.NewScanner(c.out)
	scan.Buffer(make([]byte, 4096), assistantModelBytes+1)
	// Reject a partial record if the process exits without its terminating LF.
	scan.Split(func(data []byte, eof bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i], nil
		}
		if eof && len(data) > 0 {
			return 0, nil, errPiProtocol
		}
		return 0, nil, nil
	})
	for scan.Scan() {
		var rec rpcRecord
		if json.Unmarshal(scan.Bytes(), &rec) != nil || rec.Type == "" {
			c.stop(errPiProtocol)
			return
		}
		rec.wireBytes = len(scan.Bytes())
		c.mu.Lock()
		ch := c.pending[rec.ID]
		run := c.run
		if rec.Type == "response" {
			delete(c.pending, rec.ID)
		}
		c.mu.Unlock()
		if rec.Type == "response" {
			if ch == nil || rec.Success == nil {
				c.stop(errPiProtocol)
				return
			}
			ch <- rec
		} else if run != nil {
			select {
			case run.events <- rec:
			case <-run.done:
			case <-c.done:
				return
			}
		}
	}
	if errors.Is(scan.Err(), bufio.ErrTooLong) {
		c.stop(errAssistantSize)
	} else {
		c.stop(errPiProtocol)
	}
}

func (c *assistantRPCClient) send(ctx context.Context, command string, fields map[string]any) (chan rpcRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.failure != nil {
		err := c.failure
		c.mu.Unlock()
		return nil, err
	}
	c.next++
	id := strconv.FormatUint(c.next, 10)
	reply := make(chan rpcRecord, 1)
	c.pending[id] = reply
	c.mu.Unlock()
	fields["id"] = id
	fields["type"] = command
	data, err := json.Marshal(fields)
	if err != nil || len(data) > assistantModelBytes {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, errAssistantSize
	}
	select {
	case c.writer <- struct{}{}:
	case <-ctx.Done():
		c.stop(ctx.Err())
		return nil, ctx.Err()
	case <-c.done:
		return nil, c.terminal()
	}
	written := make(chan error, 1)
	go func() {
		line := append(data, '\n')
		n, err := c.in.Write(line)
		if err != nil || n != len(line) {
			err = errPiUnavailable
		}
		<-c.writer
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			c.stop(err)
		}
		return reply, err
	case <-ctx.Done():
		c.stop(ctx.Err())
		return nil, ctx.Err()
	}
}

func rpcData(rec rpcRecord, cmd string) (json.RawMessage, error) {
	if rec.Command != cmd {
		return nil, errPiProtocol
	}
	if !*rec.Success {
		return nil, errPiUnavailable
	}
	return rec.Data, nil
}

func (c *assistantRPCClient) command(ctx context.Context, cmd string, fields map[string]any) (json.RawMessage, error) {
	reply, err := c.send(ctx, cmd, fields)
	if err != nil {
		return nil, err
	}
	select {
	case rec := <-reply:
		return rpcData(rec, cmd)
	case <-ctx.Done():
		c.stop(ctx.Err())
		return nil, ctx.Err()
	case <-c.done:
		select {
		case rec := <-reply:
			return rpcData(rec, cmd)
		default:
			return nil, c.terminal()
		}
	}
}

// Probe reports native command discovery and the current provider/model. Pi 1.6
// exposes its version through the executable's --version, outside RPC.
func (c *assistantRPCClient) Probe(ctx context.Context, version string) (assistantRPCInfo, error) {
	var info assistantRPCInfo
	if version != "1.6.0" {
		return info, errPiProtocol
	}
	raw, err := c.command(ctx, "get_state", map[string]any{})
	if err != nil {
		return info, err
	}
	var state struct {
		Model         struct{ Provider, ID, API string }
		ThinkingLevel string `json:"thinkingLevel"`
	}
	if json.Unmarshal(raw, &state) != nil {
		return info, errPiProtocol
	}
	raw, err = c.command(ctx, "get_commands", map[string]any{})
	if err != nil {
		return info, err
	}
	var list struct{ Commands []struct{ Name string } }
	if json.Unmarshal(raw, &list) != nil || list.Commands == nil || len(list.Commands) > 512 {
		return info, errPiProtocol
	}
	info = assistantRPCInfo{Version: version, Provider: state.Model.Provider, Model: state.Model.ID, API: state.Model.API, ThinkingLevel: state.ThinkingLevel}
	for _, cmd := range list.Commands {
		if cmd.Name == "" || len(cmd.Name) > 256 {
			return assistantRPCInfo{}, errPiProtocol
		}
		info.Commands = append(info.Commands, cmd.Name)
	}
	return info, nil
}

func (c *assistantRPCClient) SetModel(ctx context.Context, provider, model string) error {
	raw, err := c.command(ctx, "set_model", map[string]any{"provider": provider, "modelId": model})
	if err != nil {
		return err
	}
	var selected struct{ Provider, ID string }
	if model == "" || provider == "" || json.Unmarshal(raw, &selected) != nil || selected.ID != model || selected.Provider != provider {
		return errPiProtocol
	}
	return nil
}

func (c *assistantRPCClient) Abort(ctx context.Context) error {
	_, err := c.command(ctx, "abort", map[string]any{})
	return err
}

func (c *assistantRPCClient) Prompt(ctx context.Context, message string, onText func(string)) (err error) {
	return c.prompt(ctx, message, onText, nil)
}

func (c *assistantRPCClient) prompt(ctx context.Context, message string, onText func(string), account func(total, output int, toolUse bool) error) (err error) {
	run := &rpcRun{events: make(chan rpcRecord, 8), done: make(chan struct{})}
	c.mu.Lock()
	if c.run != nil {
		c.mu.Unlock()
		return errPiProtocol
	}
	c.run = run
	c.mu.Unlock()
	defer func() {
		close(run.done)
		if ctx.Err() != nil {
			abortCtx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
			_ = c.Abort(abortCtx)
			cancel()
			err = ctx.Err()
		}
		if err != nil {
			c.stop(err)
		}
		c.mu.Lock()
		c.run = nil
		c.mu.Unlock()
	}()
	reply, err := c.send(ctx, "prompt", map[string]any{"message": message})
	if err != nil {
		return err
	}
	accepted, settled := false, false
	var lastAssistantError error
	total, records, drained := 0, 0, 0
	for !accepted || !settled {
		var rec rpcRecord
		select {
		case <-ctx.Done():
			return ctx.Err()
		case rec = <-reply:
			reply = nil
		case rec = <-run.events:
		case <-c.done:
			// Consume already received records before reporting a closed pipe.
			select {
			case rec = <-reply:
				reply = nil
			case rec = <-run.events:
			default:
				return c.terminal()
			}
		}
		records++
		drained += rec.wireBytes
		if records > 65536 || drained > 16<<20 {
			return errAssistantSize
		}
		switch rec.Type {
		case "response":
			raw, err := rpcData(rec, "prompt")
			if err != nil {
				return err
			}
			var ack struct{ Disposition string }
			if json.Unmarshal(raw, &ack) != nil {
				return errPiProtocol
			}
			switch ack.Disposition {
			case "handled":
				return nil
			case "started", "queued":
				accepted = true
			default:
				return errPiProtocol
			}
		case "message_update":
			if rec.AssistantMessageEvent.Type == "text_delta" {
				delta := rec.AssistantMessageEvent.Delta
				total += len(delta)
				if total > assistantModelBytes {
					return errAssistantSize
				}
				if onText != nil {
					onText(delta)
				}
			}
		case "message_end":
			if rec.Message.Role == "assistant" {
				if account != nil {
					if err := account(rec.Message.Usage.TotalTokens, rec.Message.Usage.Output, rec.Message.StopReason == "toolUse"); err != nil {
						return err
					}
				}
				switch rec.Message.StopReason {
				case "error", "aborted":
					lastAssistantError = errAssistantModel
				case "length":
					lastAssistantError = errAssistantOutputLimit
				default:
					lastAssistantError = nil
				}
			}
		case "agent_settled":
			if rec.Aborted == nil {
				return errPiProtocol
			}
			if *rec.Aborted {
				return context.Canceled
			}
			settled = true
		case "extension_ui_request":
			switch rec.Method {
			case "select", "confirm", "input", "editor":
				return errPiProtocol
			}
		}
	}
	return lastAssistantError
}
