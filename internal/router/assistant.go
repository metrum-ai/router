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
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

type AssistantConfig struct {
	Backend            AssistantBackendConfig `yaml:"backend,omitempty" json:"backend,omitempty"`
	API                string                 `yaml:"api,omitempty" json:"api,omitempty"`
	ReasoningEffort    string                 `yaml:"reasoning_effort,omitempty" json:"reasoning_effort,omitempty"`
	ShutdownGrace      string                 `yaml:"shutdown_grace,omitempty" json:"shutdown_grace,omitempty"`
	Runtime            string                 `yaml:"runtime,omitempty" json:"runtime,omitempty"`
	Enabled            bool                   `yaml:"enabled" json:"enabled"`
	Provider           string                 `yaml:"provider" json:"provider"`
	BaseURL            string                 `yaml:"base_url" json:"base_url"`
	Model              string                 `yaml:"model" json:"model"`
	APIKeyEnv          string                 `yaml:"api_key_env" json:"api_key_env"`
	MaxRounds          int                    `yaml:"max_rounds" json:"max_rounds"`
	MaxToolCalls       int                    `yaml:"max_tool_calls" json:"max_tool_calls"`
	MaxTokens          int                    `yaml:"max_tokens" json:"max_tokens"`
	RequestsPerMinute  int                    `yaml:"requests_per_minute" json:"requests_per_minute"`
	DailyTokenBudget   int                    `yaml:"daily_token_budget" json:"daily_token_budget"`
	Timeout            string                 `yaml:"timeout" json:"timeout"`
	AllowConsoleWrites bool                   `yaml:"allow_console_writes" json:"allow_console_writes"`
}

// Inherit a named provider as a unit. A custom assistant endpoint must supply
// its own credential reference, so an endpoint override cannot redirect a key.
func (a *AssistantConfig) inheritProvider(providers map[string]ProviderConfig) {
	if !a.Enabled || (a.Backend.Mode != "" && a.Backend.Mode != "embedded") || a.Provider == "" || a.BaseURL != "" || a.APIKeyEnv != "" {
		return
	}
	p, ok := providers[a.Provider]
	if !ok || p.BaseURL == "" || p.APIKeyEnv == "" {
		return
	}
	a.BaseURL, a.APIKeyEnv = p.BaseURL, p.APIKeyEnv
	dialect := p.Dialect
	if m, ok := p.Models[a.Model]; ok {
		if m.Dialect != "" {
			dialect = m.Dialect
		}
		if m.Model != "" {
			a.Model = m.Model
		}
	}
	if a.API == "" {
		switch dialect {
		case "anthropic":
			a.API = "anthropic-messages"
		case "openai-responses":
			a.API = dialect
		case "openai-chat":
			a.API = "openai-completions"
		}
	}
}

func (a *AssistantConfig) defaults() {
	if a.ShutdownGrace == "" {
		a.ShutdownGrace = "60s"
	}
	if a.MaxRounds == 0 {
		a.MaxRounds = 12
	}
	if a.MaxToolCalls == 0 {
		a.MaxToolCalls = 24
	}
	if !a.Enabled {
		return
	}
	embedded := a.Backend.Mode == "" || a.Backend.Mode == "embedded"
	if a.Provider == "" {
		a.Provider = "openai"
	}
	if a.API == "" {
		a.API = "openai-completions"
		if a.Provider == "anthropic" && embedded {
			a.API = "anthropic-messages"
		} else if a.Provider == "openai" {
			a.API = "openai-responses"
		}
	}
	if a.ReasoningEffort == "" {
		a.ReasoningEffort = "medium"
	}
	if a.BaseURL == "" && embedded {
		switch a.Provider {
		case "openai":
			a.BaseURL = "https://api.openai.com/v1"
		case "anthropic":
			a.BaseURL = "https://api.anthropic.com"
		case "openrouter":
			a.BaseURL = "https://openrouter.ai/api/v1"
		}
	}
	if a.Model == "" && a.API != "anthropic-messages" {
		a.Model = "gpt-6-luna"
	}
	if a.APIKeyEnv == "" && embedded {
		if a.Provider == "anthropic" {
			a.APIKeyEnv = "ANTHROPIC_API_KEY"
		} else if a.Provider == "openrouter" {
			a.APIKeyEnv = "OPENROUTER_API_KEY"
		} else if a.Provider == "openai" {
			a.APIKeyEnv = "OPENAI_API_KEY"
		}
	}
	if a.MaxTokens == 0 {
		a.MaxTokens = 16384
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
	// Canonical configuration mutations validate YAML before startup defaults run.
	a.defaults()
	if !a.Enabled {
		return nil
	}
	if grace, err := time.ParseDuration(a.ShutdownGrace); err != nil || grace <= 0 || grace > 5*time.Minute {
		return errors.New("assistant.shutdown_grace must be positive and at most 5m")
	}
	if err := a.Backend.validate(); err != nil {
		return err
	}
	switch a.API {
	case "anthropic-messages":
		if a.Model == "" || (a.Backend.Mode != "" && a.Backend.Mode != "embedded") {
			return errors.New("anthropic-messages requires an explicit model and embedded backend")
		}
	case "openai-responses", "openai-completions":
	default:
		return errors.New("invalid assistant.api")
	}
	switch a.ReasoningEffort {
	case "low", "medium", "high":
	default:
		return errors.New("assistant.reasoning_effort must be low, medium or high")
	}
	if a.Runtime != "" {
		return errors.New("assistant.runtime was removed; configure assistant.backend instead")
	}
	timeout, err := time.ParseDuration(a.Timeout)
	u, e := url.Parse(a.BaseURL)
	if err != nil || timeout <= 0 || timeout > 5*time.Minute || a.MaxRounds < 1 || a.MaxRounds > 12 || a.MaxToolCalls < 1 || a.MaxToolCalls > 24 || a.MaxTokens <= 0 || a.MaxTokens > 32768 || a.RequestsPerMinute <= 0 || a.DailyTokenBudget <= 0 {
		return errors.New("invalid server.admin_reports.assistant endpoint, timeout or limits")
	}
	if a.Backend.Mode == "external_service" && (a.BaseURL != "" || a.APIKeyEnv != "") {
		return errors.New("external_service owns its model endpoint and credentials")
	}
	if a.Backend.Mode == "external_service" {
		return nil
	}
	if a.Backend.Mode == "external_process" {
		if a.BaseURL != "" || a.APIKeyEnv != "" {
			return errors.New("external Pi configures provider credentials and URLs in its own agent directory")
		}
		return nil
	}
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || a.APIKeyEnv == "" || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("invalid assistant provider endpoint or credential")
	}
	// Built-in provider credentials are bound to the official HTTPS origin.
	// Operators can configure a distinct key for a compatible endpoint.
	official := map[string]string{"ANTHROPIC_API_KEY": "api.anthropic.com", "OPENAI_API_KEY": "api.openai.com", "OPENROUTER_API_KEY": "openrouter.ai"}
	if host := official[a.APIKeyEnv]; host != "" && (u.Scheme != "https" || !strings.EqualFold(u.Host, host)) {
		return errors.New("assistant provider key requires its official HTTPS origin")
	}
	return nil
}

func (a AssistantConfig) available() bool {
	if a.Backend.Mode == "external_service" {
		return a.Enabled && a.Backend.ExternalService != nil && len(os.Getenv(a.Backend.ExternalService.SigningKeyEnv)) >= 32
	}
	return a.Enabled && (a.Backend.Mode == "external_process" || os.Getenv(a.APIKeyEnv) != "")
}

type assistantLimits struct {
	mu               sync.Mutex
	minute, day      int64
	requests, tokens int
}

func (l *assistantLimits) reserve(a AssistantConfig, n int) (func(int), assistantFailure) {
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
	if l.requests >= a.RequestsPerMinute {
		return nil, errAssistantRate
	}
	if n > a.DailyTokenBudget-l.tokens {
		return nil, errAssistantDaily
	}
	l.requests++
	l.tokens += n
	return func(used int) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.day == day && used > 0 {
			l.tokens += used - n
		}
	}, assistantFailure{}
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

func assistantAPIPath(path string) bool {
	switch path {
	case "/api/assistant/forms", "/api/assistant/forms/submit", "/api/assistant/forms/cancel", "/api/assistant/approvals", "/api/assistant/apply", "/api/assistant/info", "/api/assistant/csrf", "/api/assistant/run", "/api/assistant/agent/default/run", "/api/assistant/sandbox/read", "/api/assistant/sandbox/frame":
		return true
	}
	return false
}

func assistantRunPath(path string) bool {
	return path == "/api/assistant/run" || path == "/api/assistant/agent/default/run"
}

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
		if !assistantRunPath(strings.TrimPrefix(r.URL.Path, root)) && !(root == "/admin" && assistantRunPath(strings.TrimPrefix(r.URL.Path, "/admin/reports"))) {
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
	if sub.source != "basic" && sub.source != "oidc_session" {
		http.Error(w, "console login required", 403)
		return
	}
	if status, _, denied := s.reportsAuthorize(r, sub, object, "use", false); denied {
		http.Error(w, "assistant forbidden", status)
		return
	}
	switch path {
	case "/api/assistant/forms", "/api/assistant/forms/submit", "/api/assistant/forms/cancel":
		s.handleAssistantInput(w, r, sub, path)
	case "/api/assistant/approvals":
		s.handleConsoleApprovals(w, r, sub)
	case "/api/assistant/apply":
		s.handleConsoleWriteApply(w, r, sub)
	case "/api/assistant/sandbox/frame":
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		serveAssistantFrame(w)
	case "/api/assistant/sandbox/read":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		if !s.validAdminReportsCSRF(w, r, r.URL.Path) {
			return
		}
		s.handleSandboxRead(w, r, sub)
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
		s.assistantRPCHealth.discover(w, r)
	case "/api/assistant/run", "/api/assistant/agent/default/run":
		if r.Method != "POST" {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(405)
			return
		}
		if !s.validAdminReportsCSRF(w, r, r.URL.Path) {
			noteAssistantFailure(r, assistantFailure{class: "csrf-invalid", reason: "The console security token was rejected."})
			return
		}
		if _, ok := s.assistantRPCHealth.available(w, r); !ok {
			return
		}
		s.serveAssistantRun(w, r, sub, a)
	default:
		http.NotFound(w, r)
	}
}

func logAssistantFailure(f assistantFailure) {
	slog.Warn("assistant_run_failed", "class", f.class, "upstream_status", f.status, "provider_code", f.providerCode, "provider_type", f.providerType, "provider_param", f.parameter)
}

func rejectAssistantRun(w http.ResponseWriter, r *http.Request, status int, f assistantFailure) {
	noteAssistantFailure(r, f)
	w.Header().Set("X-Assistant-Error-Class", f.class)
	http.Error(w, f.reason, status)
}

func (s *Service) serveAssistantRun(w http.ResponseWriter, r *http.Request, sub adminAuthSubject, a AssistantConfig) {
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
	runCtx, release, accepted := s.assistantDrain.begin(r.Context())
	if !accepted {
		rejectAssistantRun(w, r, http.StatusServiceUnavailable, errRouterRestarting)
		return
	}
	defer release()
	finish, admission := s.assistantLimits.reserve(a, size+a.MaxTokens)
	if admission.class != "" {
		rejectAssistantRun(w, r, http.StatusTooManyRequests, admission)
		return
	}
	timeout, _ := time.ParseDuration(a.Timeout)
	ctx, cancel := context.WithTimeout(runCtx, timeout)
	defer cancel()
	tools, available, disabled := s.assistantReadCatalog(r, sub)
	if len(disabled) > 0 {
		ctx = context.WithValue(ctx, assistantDisabledReadsKey{}, disabled)
	}
	var inputOps, registryProposals []string
	if registry, err := s.adminV1ProductionRegistry(); err == nil && available != nil && s.consoleWriteEnabled() && s.consoleWrites.mux != nil {
		registryProposals = s.assistantRegistryProposals(r, sub, registry)
		if len(registryProposals) > 0 {
			available[assistantRegistryProposalTool] = true
			tools = append(tools, assistantRegistryProposalDefinition(registryProposals, registry))
		}
		inputOps = s.assistantInputOperations(r, sub, registry)
		if len(inputOps) > 0 {
			available[assistantInputTool] = true
			tools = append(tools, assistantInputDefinition(inputOps))
		}
		for _, name := range []string{proposeCallerEdit, proposeCallerQuota, proposeCallerRevocation} {
			op, ok := registry.Lookup(assistantProposalOperation(name))
			if !ok {
				continue
			}
			if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, op.Domain == AdminDomainGlobal); !denied {
				available[name] = true
				tools = append(tools, assistantProposalDefinition(name))
			}
		}
	}
	inventory := make(map[string]string) // Source read status for this run.
	readResults := make(map[string]assistantChartRead)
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
	textID := input.RunID + "-answer"
	textOpen := false
	// Library model streams and tool callbacks may arrive from different goroutines.
	var publish sync.Mutex
	answer := assistantAnswer{emit: func(delta string) {
		if !textOpen {
			event("TEXT_MESSAGE_START", map[string]any{"messageId": textID, "role": "assistant"})
			textOpen = true
		}
		event("TEXT_MESSAGE_CONTENT", map[string]any{"messageId": textID, "delta": delta})
	}}
	ctx = context.WithValue(ctx, assistantAnswerInterruptKey{}, func() {
		publish.Lock()
		defer publish.Unlock()
		answer.interrupt()
	})
	used, err := s.runAssistantTurn(ctx, a, messages, tools, func(name string, args json.RawMessage) (any, error) {
		publish.Lock()
		defer publish.Unlock()
		if !available[name] {
			return nil, assistantToolError{"unavailable", "This operation is unavailable in this session."}
		}
		sequence++
		id := fmt.Sprintf("%s-tool-%d", input.RunID, sequence)
		event("TOOL_CALL_START", map[string]any{"toolCallId": id, "toolCallName": name})
		var result any
		var err error
		if name == assistantInputTool {
			result, err = s.assistantRequestInput(r.WithContext(ctx), sub, inputOps, args, event)
		} else if name == "generateSandboxedUi" {
			err = s.emitAuthorizedVisual(r.WithContext(ctx), sub, args, id+"-activity", event)
			result = map[string]string{"status": "rendered"}
		} else if name == "render_chart" {
			var ref struct {
				ID string `json:"source_tool_call_id"`
			}
			if json.Unmarshal(args, &ref) != nil || ref.ID == "" {
				err = invalidToolArgs
			} else if source, ok := readResults[ref.ID]; ok {
				result, err = renderAssistantChart(source.name, source.data, args)
			} else {
				err = assistantToolError{"not-found", "Read the data in this turn, then use its source_tool_call_id."}
			}
		} else if name == "getUsageBreakdown" {
			result, err = s.assistantUsageBreakdown(r.WithContext(ctx), sub, args)
		} else if name == "getCallerQuotaPivot" {
			result, err = s.assistantQuotaPivot(r.WithContext(ctx), sub, args)
		} else if assistantIncidentOperation(name) {
			result, err = s.assistantIncidentRead(r.WithContext(ctx), sub, name, args)
		} else if name == assistantRegistryProposalTool || assistantProposalOperation(name) != "" {
			var proposal consoleWriteProposal
			if name == assistantRegistryProposalTool {
				proposal, err = s.prepareRegistryProposal(r.WithContext(ctx), sub, registryProposals, args)
			} else {
				proposal, err = s.assistantPrepareProposal(r.WithContext(ctx), sub, name, args)
			}
			if err == nil {
				event("CUSTOM", map[string]any{"name": "proposal", "value": proposal})
				result = map[string]string{"status": "awaiting-user-confirmation"}
			}
		} else if assistantKeyOperation(name) {
			result, err = s.assistantKeyRead(r.WithContext(ctx), sub, name, args)
		} else if assistantRegistryReadOperation(name) && name != "getAdminReportSummary" {
			result, err = s.assistantRegistryRead(r.WithContext(ctx), sub, name, args)
		} else {
			result, err = s.assistantReadTool(r.WithContext(ctx), sub, name, args)
		}
		modelResult := result
		if err == nil && (name == "getAdminReportSummary" || name == "chart_metrics" || name == "getUsageBreakdown" || name == "getCallerQuotaPivot" || assistantKeyOperation(name) || assistantIncidentOperation(name) || assistantRegistryReadOperation(name)) {
			var fields map[string]json.RawMessage
			fields, err = rememberAssistantRead(readResults, id, name, result)
			modelResult = fields
			if err == nil {
				if rows, ok := result.(assistantKeyResult); ok {
					s.addInventoryCoverage(r, sub, available, inventory, name, rows, fields)
				}
			}
		}
		status := 200
		resultContent := "OK"
		if name == assistantInputTool && err == nil {
			terminal, _ := json.Marshal(result)
			resultContent = string(terminal)
		}
		if err != nil {
			issue := classifyAssistantToolError(err)
			if issue.Class == "unavailable" {
				inventory[name] = "unavailable"
			}
			failureJSON, _ := json.Marshal(map[string]assistantToolError{"error": issue})
			resultContent = string(failureJSON)
			slog.Warn("assistant_tool_failed", "tool", name, "class", issue.Class)
			status = map[string]int{"invalid-arguments": 400, "forbidden": 403, "not-found": 404, "unavailable": 503, "internal": 500}[issue.Class]
		}
		s.recordAdminSecurityAccess(r, sub, status, "", "admin:assistant", name)
		safeArgs := string(args)
		if name == assistantInputTool || name == assistantRegistryProposalTool || name == "generateSandboxedUi" || assistantProposalOperation(name) != "" {
			safeArgs = "{}"
		}
		event("TOOL_CALL_ARGS", map[string]any{"toolCallId": id, "delta": safeArgs})
		event("TOOL_CALL_END", map[string]any{"toolCallId": id})
		event("TOOL_CALL_RESULT", map[string]any{"messageId": id + "-result", "toolCallId": id, "content": resultContent, "role": "tool"})
		if err == nil && name != assistantRegistryProposalTool && name != assistantInputTool && name != "generateSandboxedUi" && assistantProposalOperation(name) == "" {
			browserResult := result
			if detail, ok := result.(assistantKeyResult); ok && detail.EffectiveQuota != nil {
				// The controlled table consumes the formatted rows; Pi also receives the field origins.
				browserResult = assistantKeyResult{Rows: detail.Rows}
			}
			event("CUSTOM", map[string]any{"name": name, "value": browserResult})
		}
		return modelResult, err
	}, func(delta string) {
		publish.Lock()
		defer publish.Unlock()
		answer.write(delta)
	})
	finish(used)
	if errors.Is(context.Cause(runCtx), errRouterRestarting) {
		err = errRouterRestarting
	}
	if answer.overflow && err == nil {
		err = errAssistantSize
	}
	if errors.Is(err, errAssistantOutputLimit) && !answer.overflow && ctx.Err() == nil {
		answer.interrupt()
		if answer.readable {
			answer.emit("\n\nAnswer truncated: the completion token limit was reached.")
			err = nil
		} else {
			err = assistantFailure{class: errAssistantTokens.class, reason: "Answer truncated before a complete sentence."}
		}
	} else {
		answer.commit()
	}
	if textOpen {
		event("TEXT_MESSAGE_END", map[string]any{"messageId": textID})
	}
	if err != nil {
		failure := classifyAssistantFailure(err)
		noteAssistantFailure(r, failure)
		event("RUN_ERROR", map[string]any{"message": failure.reason, "code": failure.class})
		return
	}
	event("RUN_FINISHED", map[string]any{"threadId": input.ThreadID, "runId": input.RunID})
}

func (w *adminReportStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Service) assistantReportGrant(r *http.Request, sub adminAuthSubject, object, action string) bool {
	_, _, denied := s.reportsAuthorize(r, sub, object, action, false)
	return !denied
}
