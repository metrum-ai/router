// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

type AssistantServiceConfig struct {
	URL           string `yaml:"url" json:"url"`
	SigningKeyEnv string `yaml:"signing_key_env" json:"signing_key_env"`
	Timeout       string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

func (c AssistantServiceConfig) validate() error {
	u, err := url.Parse(c.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(c.URL, "#") || !externalEnvName.MatchString(c.SigningKeyEnv) {
		return errors.New("external_service requires an HTTPS endpoint and a dedicated signing key environment variable")
	}
	if c.Timeout != "" {
		d, err := time.ParseDuration(c.Timeout)
		if err != nil || d <= 0 || d > 5*time.Minute {
			return errors.New("external_service timeout must be positive and at most 5m")
		}
	}
	return nil
}

func (s *Service) runAssistantService(ctx context.Context, cfg AssistantConfig, history []assistantMessage, defs []map[string]any, call func(string, json.RawMessage) (any, error), onText func(string)) error {
	client := http.Client{Transport: s.assistantServiceTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c := cfg.Backend.ExternalService
	if c == nil || c.validate() != nil {
		return errAssistantConfig
	}
	if c.Timeout != "" {
		timeout, _ := time.ParseDuration(c.Timeout)
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	key := []byte(os.Getenv(c.SigningKeyEnv))
	if len(key) < 32 {
		return errAssistantConfig
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return errAssistantConfig
	}
	thread := rand.Text()
	messages := []map[string]any{}
	for _, m := range history {
		messages = append(messages, map[string]any{"id": rand.Text(), "role": m.Role, "content": m.Content})
	}
	offered := map[string]bool{}
	tools := []map[string]any{}
	for _, def := range defs {
		fn, _ := def["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if name == "" || call == nil {
			return errAssistantConfig
		}
		offered[name] = true
		tools = append(tools, fn)
	}
	runContext := []map[string]string{{
		"description": "Session read capabilities",
		"value":       assistantAccessInstruction + assistantDisabledReadNote(ctx),
	}}
	seen := map[string]bool{}
	for round := 0; round < cfg.MaxRounds; round++ {
		run := rand.Text()
		body, err := json.Marshal(map[string]any{"threadId": thread, "runId": run, "messages": messages, "tools": tools, "context": runContext, "state": map[string]any{}, "forwardedProps": map[string]any{}})
		if err != nil || len(body) > 4*assistantModelBytes {
			return errAssistantSize
		}
		events, err := requestAssistantServiceRound(ctx, &client, signer, c.URL, thread, run, body, offered, seen, cfg.MaxToolCalls)
		if err != nil {
			return err
		}
		if len(events.calls) == 0 {
			if events.text == "" {
				return errAssistantModel
			}
			if onText != nil {
				onText(events.text)
			}
			return nil
		}
		if round+1 == cfg.MaxRounds {
			return errAssistantRounds
		}
		message := map[string]any{"role": "assistant", "id": rand.Text(), "toolCalls": events.calls, "content": events.text}
		messages = append(messages, message)
		for _, tc := range events.calls {
			if err := ctx.Err(); err != nil {
				return err
			}
			value, callErr := call(tc.Function.Name, json.RawMessage(tc.Function.Arguments))
			if callErr != nil {
				value = map[string]any{"error": classifyAssistantToolError(callErr)}
			}
			raw, err := json.Marshal(value)
			if err != nil || len(raw) > assistantModelBytes {
				return errAssistantSize
			}
			content, err := assistantFilterText(string(raw))
			if err != nil {
				return err
			}
			messages = append(messages, map[string]any{"id": rand.Text(), "role": "tool", "toolCallId": tc.ID, "content": content})
		}
	}
	return errAssistantRounds
}

// The remote service can request tools only on this outbound exchange. A
// credential never grants an inbound router capability.
func requestAssistantServiceRound(ctx context.Context, client *http.Client, signer jose.Signer, endpoint, thread, run string, body []byte, offered, seen map[string]bool, maxCalls int) (serviceTurn, error) {
	now := time.Now()
	expiry := now.Add(time.Minute)
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(expiry) {
		expiry = deadline
	}
	digest := sha256.Sum256(body)
	claims := jwt.Claims{
		Issuer: "router-assistant", Subject: thread, Audience: jwt.Audience{endpoint}, ID: run,
		IssuedAt: jwt.NewNumericDate(now), Expiry: jwt.NewNumericDate(expiry),
	}
	token, err := jwt.Signed(signer).Claims(claims).Claims(map[string]any{
		"scope": "ag-ui:run", "body_sha256": hex.EncodeToString(digest[:]),
	}).Serialize()
	if err != nil {
		return serviceTurn{}, errAssistantConfig
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return serviceTurn{}, errAssistantConfig
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	res, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return serviceTurn{}, ctx.Err()
		}
		return serviceTurn{}, errAssistantModel
	}
	typ, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if res.StatusCode != 200 || typ != "text/event-stream" {
		res.Body.Close()
		return serviceTurn{}, errAssistantModel
	}
	events, err := readServiceTurn(res.Body, thread, run, offered, seen, maxCalls)
	res.Body.Close()
	if ctx.Err() != nil {
		return serviceTurn{}, ctx.Err()
	}
	return events, err
}

type serviceFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}
type serviceCall struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Function serviceFunction `json:"function"`
}
type serviceTurn struct {
	text  string
	calls []serviceCall
}

func readServiceTurn(body io.Reader, thread, run string, offered, seen map[string]bool, maxCalls int) (serviceTurn, error) {
	var turn serviceTurn
	limit := &io.LimitedReader{R: body, N: assistantModelBytes + 1}
	scan := bufio.NewScanner(limit)
	scan.Buffer(make([]byte, 4096), assistantModelBytes)
	var data, answer, args strings.Builder
	var started, finished bool
	var textID string
	var active serviceCall
	for scan.Scan() {
		line := scan.Text()
		if strings.HasPrefix(line, "data:") {
			data.WriteString(strings.TrimPrefix(line, "data:"))
			data.WriteByte('\n')
			continue
		}
		if line != "" || data.Len() == 0 {
			continue
		}
		var e struct{ Type, ThreadID, RunID, MessageID, Delta, ToolCallID, ToolCallName string }
		if json.Unmarshal([]byte(data.String()), &e) != nil || finished {
			return turn, errAssistantModel
		}
		data.Reset()
		if !started && e.Type != "RUN_STARTED" {
			return turn, errAssistantModel
		}
		switch e.Type {
		case "RUN_STARTED":
			if started || e.ThreadID != thread || e.RunID != run {
				return turn, errAssistantModel
			}
			started = true
		case "TEXT_MESSAGE_START":
			if e.MessageID == "" || textID != "" {
				return turn, errAssistantModel
			}
			textID = e.MessageID
		case "TEXT_MESSAGE_CONTENT":
			if textID == "" || textID != e.MessageID {
				return turn, errAssistantModel
			}
			answer.WriteString(e.Delta)
		case "TEXT_MESSAGE_END":
			if textID == "" || textID != e.MessageID {
				return turn, errAssistantModel
			}
			textID = ""
		case "TOOL_CALL_START":
			if !offered[e.ToolCallName] {
				return turn, forbiddenTool
			}
			if active.ID != "" || e.ToolCallID == "" || len(e.ToolCallID) > 256 || seen[e.ToolCallID] {
				return turn, errAssistantModel
			}
			if len(seen) >= maxCalls {
				return turn, errAssistantCalls
			}
			seen[e.ToolCallID] = true
			active = serviceCall{ID: e.ToolCallID, Type: "function", Function: serviceFunction{Name: e.ToolCallName}}
		case "TOOL_CALL_ARGS":
			if active.ID == "" || e.ToolCallID != active.ID {
				return turn, errAssistantModel
			}
			args.WriteString(e.Delta)
		case "TOOL_CALL_END":
			if active.ID == "" || e.ToolCallID != active.ID {
				return turn, errAssistantModel
			}
			a := strings.TrimSpace(args.String())
			if !strings.HasPrefix(a, "{") || !json.Valid([]byte(a)) {
				return turn, invalidToolArgs
			}
			active.Function.Arguments = a
			turn.calls = append(turn.calls, active)
			active = serviceCall{}
			args.Reset()
		case "RUN_FINISHED":
			if e.ThreadID != thread || e.RunID != run || active.ID != "" || textID != "" {
				return turn, errAssistantModel
			}
			finished = true
		case "STEP_STARTED", "STEP_FINISHED":
		default:
			return turn, errAssistantModel
		}
	}
	if limit.N == 0 {
		return turn, errAssistantSize
	}
	if scan.Err() != nil || !finished || data.Len() != 0 {
		return turn, errAssistantModel
	}
	turn.text = answer.String()
	return turn, nil
}
