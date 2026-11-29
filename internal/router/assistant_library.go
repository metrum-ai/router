// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/metrum-ai/router/internal/router/embeddedagent"
)

func (s *Service) runEmbeddedAssistant(ctx context.Context, cfg AssistantConfig, history []assistantMessage, defs []map[string]any, call func(string, json.RawMessage) (any, error), onText func(string)) (int, error) {
	cfg.defaults()
	if len(defs) > 0 && call == nil {
		return 0, errAssistantConfig
	}
	relay, err := s.startAssistantRelay(ctx, cfg, true)
	if err != nil {
		return 0, err
	}
	defer relay.Close()
	settings := embeddedagent.Config{Model: cfg.Model, API: cfg.API, ReasoningEffort: cfg.ReasoningEffort, MaxRounds: cfg.MaxRounds, MaxToolCalls: cfg.MaxToolCalls, Instruction: assistantRPCPrompt,
		EncodeAnthropic: func(body map[string]any) ([]byte, error) {
			return encodeAnthropicPassthrough(cfg.Model, &IRRequest{Raw: body}, Target{})
		}}
	scoped := embeddedagent.Relay{Transport: relay.embeddedTransport, URL: relay.URL, Token: relay.Token, Usage: relay.Usage, Failure: relay.Failure, Final: func() bool {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		return relay.rounds >= cfg.MaxRounds || relay.remaining <= min(512, (cfg.MaxTokens+3)/4)
	}}
	messages := make([]embeddedagent.Message, len(history))
	for i, m := range history {
		messages[i] = embeddedagent.Message(m)
	}
	used, err := embeddedagent.Run(ctx, settings, scoped, messages, defs, func(name string, args json.RawMessage) string {
		var value any
		var err error
		if !json.Valid(args) || !strings.HasPrefix(strings.TrimSpace(string(args)), "{") {
			err = invalidToolArgs
		} else {
			value, err = call(name, args)
		}
		if err != nil {
			value = map[string]any{"error": classifyAssistantToolError(err)}
		} else {
			value = map[string]any{"data": value}
		}
		raw, err := json.Marshal(value)
		if err != nil || len(raw) > assistantModelBytes {
			return `{"error":{"class":"internal","message":"The result exceeded the supported size."}}`
		}
		safe, err := assistantFilterText(string(raw))
		if err != nil || !json.Valid([]byte(safe)) {
			return `{"error":{"class":"internal","message":"The result could not be projected."}}`
		}
		return safe
	}, onText)
	switch {
	case errors.Is(err, embeddedagent.ErrConfig):
		err = errAssistantConfig
	case errors.Is(err, embeddedagent.ErrSize):
		err = errAssistantSize
	case errors.Is(err, embeddedagent.ErrModel):
		err = errAssistantModel
	case errors.Is(err, embeddedagent.ErrTokens):
		err = errAssistantTokens
	case errors.Is(err, embeddedagent.ErrNetwork):
		err = errAssistantNetwork
	}
	return used, err
}
