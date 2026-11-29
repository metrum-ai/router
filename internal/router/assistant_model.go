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
)

type assistantMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

const (
	assistantModelBytes = 256 << 10
)

// Diagnostic fields are either local constants, an HTTP status, or exact matches
// from the provider allowlists. Never retain the upstream message or raw error.
type assistantFailure struct {
	class, reason                         string
	status                                int
	providerCode, providerType, parameter string
}

func (f assistantFailure) Error() string { return f.reason }

var (
	errAssistantModel   = assistantFailure{class: "provider-response", reason: "The model provider returned an invalid response."}
	errAssistantRounds  = assistantFailure{class: "rounds", reason: "The assistant reached the model round limit for this run."}
	errAssistantCalls   = assistantFailure{class: "tool-calls", reason: "The assistant reached the read tool call limit for this run."}
	errAssistantTokens  = assistantFailure{class: "tokens", reason: "The assistant reached the completion token limit for this run."}
	errAssistantRate    = assistantFailure{class: "rate-limit", reason: "Too many assistant requests this minute. Try again next minute."}
	errAssistantDaily   = assistantFailure{class: "daily-budget", reason: "The daily assistant token budget is exhausted. Try again after midnight UTC."}
	errAssistantSize    = assistantFailure{class: "message-size", reason: "The assistant conversation exceeded its size limit."}
	errAssistantConfig  = assistantFailure{class: "provider-configuration", reason: "The assistant model configuration is unavailable."}
	errAssistantInput   = assistantFailure{class: "assistant-input", reason: "The assistant could not accept this input."}
	errAssistantTool    = assistantFailure{class: "tool-failed", reason: "The assistant could not complete a read tool."}
	errAssistantCall    = assistantFailure{class: "tool-call-invalid", reason: "The model requested an invalid or unavailable tool."}
	errAssistantNetwork = assistantFailure{class: "provider-connection", reason: "The assistant could not communicate with the model provider."}
)

// Only explicit length stops or exhausted local budgets permit partial delivery.
var errAssistantOutputLimit = fmt.Errorf("verified output length: %w", errAssistantTokens)

func assistantProviderFailure(resp *http.Response) assistantFailure {
	f := assistantFailure{class: "provider-rejected", reason: "The model provider rejected the request.", status: resp.StatusCode}
	switch resp.StatusCode {
	case 401, 403:
		f.class, f.reason = "provider-auth", "The model provider denied access."
	case 429:
		f.class, f.reason = "provider-rate-limit", "The model provider rate or quota limit was reached."
	case 408, 504:
		f.class, f.reason = "provider-timeout", "The model provider timed out."
	default:
		if resp.StatusCode >= 500 {
			f.class, f.reason = "provider-unavailable", "The model provider is unavailable."
		}
	}
	var envelope struct {
		Error struct {
			Code        json.RawMessage
			Type, Param string
		}
	}
	const limit = 16 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit || json.Unmarshal(raw, &envelope) != nil {
		return f
	}
	var code string
	_ = json.Unmarshal(envelope.Error.Code, &code)
	switch code {
	case "invalid_api_key", "insufficient_quota", "rate_limit_exceeded", "model_not_found", "context_length_exceeded", "unsupported_parameter", "unsupported_value", "invalid_value", "invalid_request_error", "content_policy_violation":
		f.providerCode = code
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		switch f.providerCode {
		case "model_not_found":
			f.class, f.reason = "provider-model", "The configured model is unavailable."
		case "context_length_exceeded":
			f.class, f.reason = "provider-context-limit", "The conversation exceeded the model's context limit."
		case "insufficient_quota", "rate_limit_exceeded":
			f.class, f.reason = "provider-rate-limit", "The model provider rate or quota limit was reached."
		case "invalid_api_key":
			f.class, f.reason = "provider-auth", "The model provider denied access."
		}
	}
	switch envelope.Error.Type {
	case "invalid_request_error", "authentication_error", "permission_error", "rate_limit_error", "server_error", "api_error", "insufficient_quota":
		f.providerType = envelope.Error.Type
	}
	switch envelope.Error.Param {
	case "reasoning_effort", "max_completion_tokens", "max_tokens", "model", "tools", "tool_choice", "messages":
		f.parameter = envelope.Error.Param
	}
	return f
}

func classifyAssistantFailure(err error) assistantFailure {
	var f assistantFailure
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return assistantFailure{class: "assistant-timeout", reason: "The assistant request timed out."}
	case errors.Is(err, context.Canceled):
		return assistantFailure{class: "assistant-canceled", reason: "The assistant request was canceled."}
	case errors.As(err, &f):
		return f
	default:
		return assistantFailure{class: "assistant-failed", reason: "The assistant could not complete the request."}
	}
}

func assistantFilterText(value string) (string, error) {
	req := IRRequest{Messages: []IRMessage{{Role: "user", Content: value}}}
	_, err := applyPIIFilter(&req, PIIFilterConfig{Enabled: true, SecretsEnabled: true})
	if err != nil {
		return "", errAssistantInput
	}
	return req.Messages[0].Content, nil
}
