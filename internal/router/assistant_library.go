// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/router/embeddedagent"
)

func (s *Service) runEmbeddedAssistant(ctx context.Context, cfg AssistantConfig, history []assistantMessage, defs []map[string]any, call func(string, json.RawMessage) (any, error), onText func(string)) (int, error) {
	cfg.defaults()
	if len(defs) > 0 && call == nil {
		return 0, errAssistantConfig
	}
	relay, err := s.newAssistantRelay(ctx, cfg)
	if err != nil {
		return 0, err
	}
	defer relay.Close()
	settings := embeddedagent.Config{Model: cfg.Model, API: cfg.API, ReasoningEffort: cfg.ReasoningEffort, MaxRounds: cfg.MaxRounds, MaxToolCalls: cfg.MaxToolCalls, Instruction: assistantRPCPrompt,
		EncodeAnthropic: func(body map[string]any) ([]byte, error) {
			return encodeAnthropicPassthrough(cfg.Model, &IRRequest{Raw: body}, Target{})
		}}
	scoped := embeddedagent.Relay{URL: relay.URL, Token: relay.Token, Usage: relay.Usage, Failure: relay.Failure, Final: func() bool {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		return relay.rounds >= cfg.MaxRounds || relay.remaining <= min(512, (cfg.MaxTokens+3)/4)
	}}
	scope, scopedRun := ctx.Value(embeddedHistoryContextKey{}).(embeddedHistoryScope)
	db := s.usageDBHandle()
	remember := scopedRun && db != nil
	var row embeddedHistoryRow
	var checkpoint embeddedCheckpoint
	var current assistantMessage
	var visible strings.Builder
	summarize := func(ctx context.Context, data string, limit int) (string, error) {
		// The provider can flush a terminal SSE event just before the relay
		// finishes accounting. Wait for its reservation before another call.
		relay.mu.Lock()
		active := relay.active
		relay.mu.Unlock()
		if active != nil {
			select {
			case <-active:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return embeddedagent.Summarize(ctx, settings, scoped, data, limit)
	}
	retention, _ := time.ParseDuration(cfg.HistoryRetention)
	if remember {
		if scope.Subject == "" || scope.RunID == "" || len(history) == 0 {
			return 0, errAssistantInput
		}
		row, checkpoint, err = loadEmbeddedHistory(ctx, db, scope, defs)
		if err != nil {
			return 0, err
		}
		release, err := claimEmbeddedHistory(ctx, db, &row, retention)
		if err != nil {
			return 0, err
		}
		defer release()
		current = history[len(history)-1]
		if err := checkpoint.compact(ctx, cfg.HistoryTokens, summarize); err != nil {
			return relay.Usage(), err
		}
		history = checkpoint.messages(current)
		publish := onText
		onText = func(delta string) {
			visible.WriteString(delta)
			if publish != nil {
				publish(delta)
			}
		}
	}
	messages := make([]embeddedagent.Message, len(history))
	for i, m := range history {
		messages[i] = embeddedagent.Message(m)
	}
	_, err = embeddedagent.Run(ctx, settings, scoped, messages, defs, func(name string, args json.RawMessage) string {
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
	if err == nil && remember {
		var answer string
		answer, err = assistantFilterText(visible.String())
		if err == nil {
			checkpoint.Turns = append(checkpoint.Turns, embeddedTurn{Question: current.Content, Answer: answer})
			err = checkpoint.compact(ctx, cfg.HistoryTokens, summarize)
		}
		if err == nil {
			err = saveEmbeddedHistory(ctx, db, row, checkpoint, retention)
		}
	}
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
	return relay.Usage(), err
}
