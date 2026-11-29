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
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type AssistantConfig struct {
	Enabled            bool   `yaml:"enabled" json:"enabled"`
	Provider           string `yaml:"provider" json:"provider"`
	BaseURL            string `yaml:"base_url" json:"base_url"`
	Model              string `yaml:"model" json:"model"`
	APIKeyEnv          string `yaml:"api_key_env" json:"api_key_env"`
	MaxTokens          int    `yaml:"max_tokens" json:"max_tokens"`
	RequestsPerMinute  int    `yaml:"requests_per_minute" json:"requests_per_minute"`
	DailyTokenBudget   int    `yaml:"daily_token_budget" json:"daily_token_budget"`
	Timeout            string `yaml:"timeout" json:"timeout"`
	AllowConsoleWrites bool   `yaml:"allow_console_writes" json:"allow_console_writes"`
}

func (a *AssistantConfig) defaults() {
	if !a.Enabled {
		return
	}
	if a.Provider == "" {
		a.Provider = "openai"
	}
	if a.BaseURL == "" {
		switch a.Provider {
		case "openai":
			a.BaseURL = "https://api.openai.com/v1"
		case "openrouter":
			a.BaseURL = "https://openrouter.ai/api/v1"
		}
	}
	if a.Model == "" {
		a.Model = "gpt-6-luna"
	}
	if a.APIKeyEnv == "" {
		if a.Provider == "openrouter" {
			a.APIKeyEnv = "OPENROUTER_API_KEY"
		} else {
			a.APIKeyEnv = "OPENAI_API_KEY"
		}
	}
	if a.MaxTokens == 0 {
		a.MaxTokens = 2048
	}
	if a.RequestsPerMinute == 0 {
		a.RequestsPerMinute = 12
	}
	if a.DailyTokenBudget == 0 {
		a.DailyTokenBudget = 500000
	}
	if a.Timeout == "" {
		a.Timeout = "50s"
	}
}

func (a AssistantConfig) validate() error {
	if !a.Enabled {
		return nil
	}
	timeout, err := time.ParseDuration(a.Timeout)
	u, e := url.Parse(a.BaseURL)
	if err != nil || timeout <= 0 || timeout > 5*time.Minute || e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || a.MaxTokens <= 0 || a.MaxTokens > 32768 || a.RequestsPerMinute <= 0 || a.DailyTokenBudget <= 0 {
		return errors.New("invalid server.admin_reports.assistant endpoint, timeout or limits")
	}
	return nil
}

func (a AssistantConfig) available() bool { return a.Enabled && os.Getenv(a.APIKeyEnv) != "" }

type assistantLimits struct {
	mu               sync.Mutex
	minute, day      int64
	requests, tokens int
}

func (l *assistantLimits) reserve(a AssistantConfig, n int) (func(int), bool) {
	now := time.Now().Unix()
	day := now / 86400
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.day != day {
		l.day = day
		l.tokens = 0
	}
	if l.minute != now/60 {
		l.minute = now / 60
		l.requests = 0
	}
	if l.requests >= a.RequestsPerMinute || n > a.DailyTokenBudget-l.tokens {
		return nil, false
	}
	l.requests++
	l.tokens += n
	return func(used int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.day == day && used > 0 {
			l.tokens += used - n
		}
	}, true
}

type assistantRunInput struct {
	ThreadID string `json:"threadId"`
	RunID    string `json:"runId"`
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

func (s *Service) handleAssistant(w http.ResponseWriter, r *http.Request, prefix, path string, sub adminAuthSubject) {
	const object = "admin:assistant"
	a := s.cfg.Server.AdminReports.Assistant
	w.Header().Set("Cache-Control", "no-store")
	if !a.available() {
		http.NotFound(w, r)
		return
	}
	recorder := &adminReportStatusWriter{ResponseWriter: w}
	defer func() {
		status := recorder.status
		if status == 0 {
			status = 200
		}
		s.recordAdminSecurityAccess(r, sub, status, "", object, "use")
	}()
	w = recorder
	if sub.source != "basic" && sub.source != "oidc_session" {
		http.Error(w, "console login required", 403)
		return
	}
	if status, _, denied := s.reportsAuthorize(r, sub, object, "use", false); denied {
		http.Error(w, "assistant forbidden", status)
		return
	}
	switch path {
	case "/assistant", "/api/assistant/info", "/api/assistant/csrf":
		if r.Method != "GET" {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(405)
			return
		}
		if path == "/assistant" {
			s.setAdminReportHeaders(w, false)
			s.serveAdminReportAsset(w, r, "index.html")
			return
		}
		if path == "/api/assistant/csrf" {
			s.handleAdminSecurityCSRFToken(w, r, prefix)
			return
		}
		writeJSON(w, 200, map[string]any{"version": "1.90.2", "mode": "sse", "agents": map[string]any{"default": map[string]string{"name": "Router assistant", "description": "Read authorized router reports"}}})
	case "/api/assistant/run", "/api/assistant/agent/default/run":
		if r.Method != "POST" {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(405)
			return
		}
		if !s.validAdminReportsCSRF(w, r, prefix+path) {
			return
		}
		s.serveAssistantRun(w, r, sub, a)
	default:
		http.NotFound(w, r)
	}
}

func (s *Service) serveAssistantRun(w http.ResponseWriter, r *http.Request, sub adminAuthSubject, a AssistantConfig) {
	var input assistantRunInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if dec.Decode(&input) != nil || dec.Decode(&struct{}{}) != io.EOF || len(input.Messages) == 0 || len(input.Messages) > 64 || input.ThreadID == "" || input.RunID == "" || len(input.ThreadID) > 128 || len(input.RunID) > 128 {
		http.Error(w, "invalid turn", 400)
		return
	}
	var messages []assistantMessage
	size := 0
	for _, m := range input.Messages {
		if m.Role != "user" && m.Role != "assistant" {
			continue
		}
		var content string
		if json.Unmarshal(m.Content, &content) != nil {
			http.Error(w, "invalid message", 400)
			return
		}
		if strings.TrimSpace(content) == "" {
			continue
		}
		size += len(content)
		messages = append(messages, assistantMessage{Role: m.Role, Content: content})
	}
	if len(messages) == 0 || messages[len(messages)-1].Role != "user" {
		http.Error(w, "user message required", 400)
		return
	}
	finish, ok := s.assistantLimits.reserve(a, size+a.MaxTokens)
	if !ok {
		http.Error(w, "assistant limit reached", 429)
		return
	}
	timeout, _ := time.ParseDuration(a.Timeout)
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	tools := []map[string]any{}
	if _, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminReports, "read", false); !denied {
		tools = assistantReadToolDefinitions()
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	event := func(kind string, fields map[string]any) {
		fields["type"] = kind
		b, _ := json.Marshal(fields)
		fmt.Fprintf(w, "data: %s\n\n", b)
		_ = http.NewResponseController(w).Flush()
	}
	event("RUN_STARTED", map[string]any{"threadId": input.ThreadID, "runId": input.RunID})
	sequence := 0
	text, used, err := s.runAssistantModel(ctx, a, messages, tools, func(name string, args json.RawMessage) (any, error) {
		if name != "getAdminReportSummary" && name != "chart_metrics" {
			return nil, errors.New("unavailable tool")
		}
		sequence++
		id := fmt.Sprintf("%s-tool-%d", input.RunID, sequence)
		result, err := s.assistantReadTool(r.WithContext(ctx), sub, name, args)
		status := 200
		if err != nil {
			status = 403
		}
		s.recordAdminSecurityAccess(r, sub, status, "", "admin:assistant", name)
		event("TOOL_CALL_START", map[string]any{"toolCallId": id, "toolCallName": name})
		event("TOOL_CALL_ARGS", map[string]any{"toolCallId": id, "delta": string(args)})
		event("TOOL_CALL_END", map[string]any{"toolCallId": id})
		event("TOOL_CALL_RESULT", map[string]any{"messageId": id + "-result", "toolCallId": id, "content": http.StatusText(status), "role": "tool"})
		if err == nil && name == "chart_metrics" {
			event("CUSTOM", map[string]any{"name": name, "value": result})
		}
		return result, err
	})
	finish(used)
	if err != nil {
		event("RUN_ERROR", map[string]any{"message": "Assistant request failed", "code": "assistant-run-failed"})
		return
	}
	id := input.RunID + "-answer"
	event("TEXT_MESSAGE_START", map[string]any{"messageId": id, "role": "assistant"})
	event("TEXT_MESSAGE_CONTENT", map[string]any{"messageId": id, "delta": text})
	event("TEXT_MESSAGE_END", map[string]any{"messageId": id})
	event("RUN_FINISHED", map[string]any{"threadId": input.ThreadID, "runId": input.RunID})
}

func (w *adminReportStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
