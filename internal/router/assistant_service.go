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
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

var externalEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

type AssistantBackendConfig struct {
	ExternalProcess *AssistantExternalProcessConfig `yaml:"external_process,omitempty" json:"external_process,omitempty"`
	Mode            string                          `yaml:"mode,omitempty" json:"mode,omitempty"`
	ExternalService *AssistantServiceConfig         `yaml:"external_service,omitempty" json:"external_service,omitempty"`
}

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

type assistantServiceMessage struct {
	ID         string            `json:"id"`
	Role       string            `json:"role"`
	Content    string            `json:"content"`
	ToolCalls  []json.RawMessage `json:"toolCalls,omitempty"`
	ToolCallID string            `json:"toolCallId,omitempty"`
}

func (s *Service) newAssistantServiceRound(config *AssistantServiceConfig) (assistantCompleteRound, error) {
	if config == nil || config.validate() != nil {
		return nil, errAssistantConfig
	}
	key := []byte(os.Getenv(config.SigningKeyEnv))
	if len(key) < 32 {
		return nil, errAssistantConfig
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: key}, (&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, errAssistantConfig
	}
	client := &http.Client{Transport: s.assistantServiceTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	thread := rand.Text()
	seen := make(map[string]bool)
	return func(ctx context.Context, payload map[string]any) (assistantModelTurn, int, int, error) {
		var empty assistantModelTurn
		var transcript []struct {
			Role       string            `json:"role"`
			Content    string            `json:"content"`
			ToolCalls  []json.RawMessage `json:"tool_calls"`
			ToolCallID string            `json:"tool_call_id"`
		}
		raw, err := json.Marshal(payload["messages"])
		if err != nil || len(raw) > 4*assistantModelBytes || json.Unmarshal(raw, &transcript) != nil {
			return empty, 0, 0, errAssistantLimit
		}
		messages := make([]assistantServiceMessage, 0, len(transcript))
		for i, m := range transcript {
			content, err := assistantFilterText(m.Content)
			if err != nil {
				return empty, 0, 0, err
			}
			messages = append(messages, assistantServiceMessage{ID: thread + "-" + strconv.Itoa(i), Role: m.Role, Content: content, ToolCalls: m.ToolCalls, ToolCallID: m.ToolCallID})
		}
		tools := []map[string]any{}
		offered := map[string]bool{}
		defs, _ := payload["tools"].([]any)
		for _, d := range defs {
			def, _ := d.(map[string]any)
			fn, _ := def["function"].(map[string]any)
			name, _ := fn["name"].(string)
			if name == "" {
				return empty, 0, 0, errAssistantConfig
			}
			offered[name] = true
			tools = append(tools, fn)
		}
		run := rand.Text()
		body, err := json.Marshal(map[string]any{"threadId": thread, "runId": run, "messages": messages, "tools": tools, "context": []any{}, "state": map[string]any{}, "forwardedProps": map[string]any{}})
		if err != nil || len(body) > 4*assistantModelBytes {
			return empty, 0, 0, errAssistantLimit
		}
		result, err := requestAssistantServiceRound(ctx, client, signer, config.URL, thread, run, body, offered, seen, 2)
		if err != nil {
			return empty, 0, 0, err
		}
		text, err := assistantFilterText(result.text)
		if err != nil {
			return empty, 0, 0, err
		}
		turn := assistantModelTurn{Role: "assistant", Content: text}
		for _, call := range result.calls {
			raw, err := json.Marshal(call)
			if err != nil {
				return empty, 0, 0, errAssistantModel
			}
			turn.ToolCalls = append(turn.ToolCalls, raw)
		}
		// The service does not report trusted token usage. Zero keeps the full admission reservation.
		return turn, 0, 0, nil
	}, nil
}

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
				return turn, errAssistantInput
			}
			if active.ID != "" || e.ToolCallID == "" || len(e.ToolCallID) > 256 || seen[e.ToolCallID] {
				return turn, errAssistantModel
			}
			if len(seen) >= maxCalls {
				return turn, errAssistantLimit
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
				return turn, errAssistantInput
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
		return turn, errAssistantLimit
	}
	if scan.Err() != nil || !finished || data.Len() != 0 {
		return turn, errAssistantModel
	}
	turn.text = answer.String()
	return turn, nil
}
