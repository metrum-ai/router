// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const assistantResponsesRounds = 2

type AssistantConfig struct {
	API               string                 `yaml:"api,omitempty" json:"api,omitempty"`
	ReasoningEffort   string                 `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	Backend           AssistantBackendConfig `yaml:"backend,omitempty" json:"backend,omitempty"`
	Enabled           bool                   `yaml:"enabled" json:"enabled"`
	Provider          string                 `yaml:"provider" json:"provider"`
	BaseURL           string                 `yaml:"base_url" json:"base_url"`
	Model             string                 `yaml:"model" json:"model"`
	APIKeyEnv         string                 `yaml:"api_key_env" json:"api_key_env"`
	MaxTokens         int                    `yaml:"max_tokens" json:"max_tokens"`
	RequestsPerMinute int                    `yaml:"requests_per_minute" json:"requests_per_minute"`
	DailyTokenBudget  int                    `yaml:"daily_token_budget" json:"daily_token_budget"`
	Timeout           string                 `yaml:"timeout" json:"timeout"`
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
	if a.API == "" && a.Provider == "openai" && strings.TrimRight(a.BaseURL, "/") == "https://api.openai.com/v1" && (a.Backend.Mode == "" || a.Backend.Mode == "embedded") {
		a.API = "openai-responses"
	}
	if a.API == "openai-responses" && a.ReasoningEffort == "" {
		a.ReasoningEffort = "medium"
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
	if err != nil || timeout <= 0 || timeout > 5*time.Minute || a.MaxTokens <= 0 || a.MaxTokens > 32768 || a.RequestsPerMinute <= 0 || a.DailyTokenBudget <= 0 {
		return errors.New("invalid server.admin_reports.assistant timeout or limits")
	}
	if a.Backend.Mode != "external_process" && a.Backend.ExternalProcess != nil {
		return errors.New("external_process settings require external_process mode")
	}
	if a.API != "" && a.API != "openai-completions" && a.API != "openai-responses" {
		return errors.New("invalid embedded assistant API")
	}
	if a.API == "openai-responses" && a.Backend.Mode != "" && a.Backend.Mode != "embedded" {
		return errors.New("embedded Responses requires the embedded assistant backend")
	}
	if a.ReasoningEffort != "" {
		switch a.ReasoningEffort {
		case "low", "medium", "high":
		default:
			return errors.New("invalid embedded assistant reasoning effort")
		}
		if a.API != "openai-responses" {
			return errors.New("reasoning effort requires the Responses API")
		}
	}
	switch a.Backend.Mode {
	case "external_process":
		if a.Backend.ExternalService != nil {
			return errors.New("external_service settings require external_service mode")
		}
		return a.Backend.ExternalProcess.validate()
	case "external_service":
		if a.Backend.ExternalService == nil {
			return errors.New("external_service backend configuration is required")
		}
		return a.Backend.ExternalService.validate()
	case "", "embedded", "disabled":
		if a.Backend.ExternalService != nil {
			return errors.New("external_service settings require external_service mode")
		}
	default:
		return errors.New("invalid assistant backend mode")
	}
	if a.Backend.Mode == "disabled" {
		return nil
	}
	if (a.Provider != "openai" && a.Provider != "openrouter") || e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return errors.New("invalid server.admin_reports.assistant endpoint")
	}
	if u.RawQuery != "" || u.Fragment != "" || (u.Scheme == "http" && u.Hostname() != "localhost" && !net.ParseIP(u.Hostname()).IsLoopback()) {
		return errors.New("assistant base URL requires HTTPS or loopback HTTP and no query or fragment")
	}
	if a.API == "openai-responses" {
		official := map[string]string{"OPENAI_API_KEY": "api.openai.com", "OPENROUTER_API_KEY": "openrouter.ai"}
		if host := official[a.APIKeyEnv]; host != "" && (u.Scheme != "https" || !strings.EqualFold(u.Host, host)) {
			return errors.New("built-in provider credentials require their official HTTPS origin")
		}
	}
	return nil
}

func (a AssistantConfig) available() bool {
	if !a.Enabled || a.Backend.Mode == "disabled" {
		return false
	}
	if a.Backend.Mode == "external_process" {
		return a.Backend.ExternalProcess != nil
	}
	if a.Backend.Mode == "external_service" {
		c := a.Backend.ExternalService
		return c != nil && len(os.Getenv(c.SigningKeyEnv)) >= 32
	}
	return os.Getenv(a.APIKeyEnv) != ""
}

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

type assistantRunState struct {
	subject adminAuthSubject
	failure assistantFailure
}
type assistantRunStateKey struct{}

func assistantState(r *http.Request) *assistantRunState {
	state, _ := r.Context().Value(assistantRunStateKey{}).(*assistantRunState)
	return state
}

// Observe the exact run paths outside routing and authentication. Discovery
// polling never creates a run diagnostic.
func (s *Service) observeAssistantRun(next http.Handler) http.Handler {
	if s.cfg == nil {
		return next
	}
	root := cleanAdminReportsPrefix(s.cfg.Server.AdminReports.PathPrefix)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != root+"/api/assistant/run" && r.URL.Path != root+"/api/assistant/agent/default/run" {
			next.ServeHTTP(w, r)
			return
		}
		state := new(assistantRunState)
		r = r.WithContext(context.WithValue(r.Context(), assistantRunStateKey{}, state))
		recorder := &adminReportStatusWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		if state.failure.class == "" && status >= 400 {
			switch status {
			case 401:
				state.failure = assistantFailure{class: "login-required", reason: "A console login is required."}
			case 403:
				state.failure = assistantFailure{class: "permission-denied", reason: "Assistant access was denied."}
			case 404:
				if r.Method == http.MethodPost || !s.cfg.Server.AdminReports.Assistant.available() {
					state.failure = assistantFailure{class: "assistant-unavailable", reason: "The assistant is unavailable."}
					break
				}
				// Some unsupported methods are rejected by the outer mux with 404.
				fallthrough
			case 405:
				state.failure = assistantFailure{class: "method-not-allowed", reason: "The request method is unavailable."}
			default:
				state.failure = assistantFailure{class: "assistant-rejected", reason: "The assistant request was rejected."}
			}
		}
		if state.failure.class != "" {
			logAssistantFailure(state.failure)
			// A terminal RUN_ERROR travels on an already-open HTTP 200 stream.
			if status < 400 {
				status = http.StatusBadGateway
			}
		}
		s.recordAdminSecurityAccess(r, state.subject, status, state.failure.class, "admin:assistant", "use")
	})
}

func noteAssistantFailure(r *http.Request, f assistantFailure) {
	if state := assistantState(r); state != nil {
		state.failure = f
	}
}

func (s *Service) handleAssistant(w http.ResponseWriter, r *http.Request, prefix, path string, sub adminAuthSubject) {
	const object = "admin:assistant"
	a := s.cfg.Server.AdminReports.Assistant
	state := assistantState(r)
	if state != nil {
		state.subject = sub
	}
	w.Header().Set("Cache-Control", "no-store")
	if !a.available() {
		http.NotFound(w, r)
		return
	}
	recorder := &adminReportStatusWriter{ResponseWriter: w}
	defer func() {
		if state != nil {
			return
		}
		status := recorder.status
		if status == 0 {
			status = 200
		}
		s.recordAdminSecurityAccess(r, sub, status, "", object, "use")
	}()
	w = recorder
	if !s.cfg.Server.AdminAuth.Authorization.Enabled || (sub.source != "basic" && sub.source != "oidc_session") {
		http.Error(w, "console login required", 403)
		return
	}
	if status, _, denied := s.reportsAuthorize(r, sub, object, "use", false); denied {
		http.Error(w, "assistant forbidden", status)
		return
	}
	switch path {
	case "/api/assistant/info", "/api/assistant/csrf":
		if r.Method != "GET" {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(405)
			return
		}
		if path == "/api/assistant/csrf" {
			s.handleAdminSecurityCSRFToken(w, r, prefix)
			return
		}
		if a.Backend.Mode == "external_process" {
			s.assistantRPCHealth.discover(w, r)
			return
		}
		runtimeMode := "embedded-go"
		if a.Backend.Mode == "external_service" {
			runtimeMode = "external-service"

		}
		writeJSON(w, 200, map[string]any{"version": "1.90.2", "mode": "sse", "runtime": map[string]any{"mode": runtimeMode, "state": "ready"}, "agents": map[string]any{"default": map[string]string{"name": "Router assistant", "description": "Console assistant"}}})
	case "/api/assistant/run", "/api/assistant/agent/default/run":
		if r.Method != "POST" {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(405)
			return
		}
		if !s.validAdminReportsCSRF(w, r, prefix+path) {
			noteAssistantFailure(r, assistantFailure{class: "csrf-invalid", reason: "The console security token was rejected."})
			return
		}
		if a.Backend.Mode == "external_process" {
			if _, ok := s.assistantRPCHealth.available(w, r); !ok {
				return
			}
		}
		s.serveAssistantRun(w, r, a, sub)
	default:
		http.NotFound(w, r)
	}
}

func logAssistantFailure(f assistantFailure) {
	slog.Warn("assistant_run_failed", "class", f.class, "upstream_status", f.status, "provider_code", f.providerCode, "provider_type", f.providerType, "provider_param", f.parameter)
}

func rejectAssistantRun(w http.ResponseWriter, r *http.Request, status int, f assistantFailure) {
	noteAssistantFailure(r, f)
	http.Error(w, f.reason, status)
}

func (s *Service) serveAssistantRun(w http.ResponseWriter, r *http.Request, a AssistantConfig, sub adminAuthSubject) {
	var input assistantRunInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10))
	if dec.Decode(&input) != nil || dec.Decode(&struct{}{}) != io.EOF || len(input.Messages) == 0 || len(input.Messages) > 64 || input.ThreadID == "" || input.RunID == "" || len(input.ThreadID) > 128 || len(input.RunID) > 128 {
		rejectAssistantRun(w, r, http.StatusBadRequest, errAssistantInput)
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
			rejectAssistantRun(w, r, http.StatusBadRequest, errAssistantInput)
			return
		}
		if strings.TrimSpace(content) == "" {
			continue
		}
		size += len(content)
		messages = append(messages, assistantMessage{Role: m.Role, Content: content})
	}
	if len(messages) == 0 || messages[len(messages)-1].Role != "user" {
		rejectAssistantRun(w, r, http.StatusBadRequest, errAssistantInput)
		return
	}
	reader := assistantReportReader{s, r, sub}
	defs := reader.definitions()
	reserve := size + a.MaxTokens
	if len(defs) > 0 {
		reserve += size + assistantReadBytes + 4096
	}
	finish, ok := s.assistantLimits.reserve(a, reserve)
	if !ok {
		rejectAssistantRun(w, r, http.StatusTooManyRequests, errAssistantLimit)
		return
	}
	timeout, _ := time.ParseDuration(a.Timeout)
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	event := func(kind string, fields map[string]any) {
		fields["type"] = kind
		b, _ := json.Marshal(fields)
		fmt.Fprintf(w, "data: %s\n\n", b)
		_ = http.NewResponseController(w).Flush()
	}
	event("RUN_STARTED", map[string]any{"threadId": input.ThreadID, "runId": input.RunID})
	text, used, err := s.runAssistantModelWithReads(ctx, a, messages, defs, reader.read, func(name string, chart any) error {
		if _, ok := reader.allowed(name); !ok {
			return errAssistantInput
		}
		event("CUSTOM", map[string]any{"name": "render_chart", "value": chart})
		return nil
	})
	finish(used)
	if err != nil {
		failure := classifyAssistantFailure(err)
		noteAssistantFailure(r, failure)
		event("RUN_ERROR", map[string]any{"message": failure.reason, "code": failure.class})
		return
	}
	id := input.RunID + "-answer"
	event("TEXT_MESSAGE_START", map[string]any{"messageId": id, "role": "assistant"})
	event("TEXT_MESSAGE_CONTENT", map[string]any{"messageId": id, "delta": text})
	event("TEXT_MESSAGE_END", map[string]any{"messageId": id})
	event("RUN_FINISHED", map[string]any{"threadId": input.ThreadID, "runId": input.RunID})
}

func (w *adminReportStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
