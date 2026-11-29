// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// Package embeddedagent isolates Eino from the router and its credentials.
package embeddedagent

import (
	"context"
	"errors"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// TextProvider is the only capability granted to the embedded text agent.
type TextProvider func(context.Context, []Message) (string, error)

type textModel struct{ generate TextProvider }

func (m textModel) Generate(ctx context.Context, input []*schema.Message, _ ...model.Option) (*schema.Message, error) {
	history := make([]Message, len(input))
	for i, msg := range input {
		history[i] = Message{string(msg.Role), msg.Content}
	}
	text, err := m.generate(ctx, history)
	if err != nil {
		return nil, err
	}
	return schema.AssistantMessage(text, nil), nil
}

func (m textModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	msg, err := m.Generate(ctx, input, opts...)
	if err != nil {
		return nil, err
	}
	return schema.StreamReaderFromArray([]*schema.Message{msg}), nil
}

func (m textModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	if len(tools) > 0 {
		return nil, errors.New("tools unavailable in text backend")
	}
	return m, nil
}

func RunText(ctx context.Context, history []Message, provider TextProvider) (string, error) {
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{Name: "router", Model: textModel{provider}, MaxIterations: 1})
	if err != nil {
		return "", err
	}
	msgs := make([]*schema.Message, len(history))
	for i, msg := range history {
		msgs[i] = &schema.Message{Role: schema.RoleType(msg.Role), Content: msg.Content}
	}
	events := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent}).Run(ctx, msgs)
	var answer string
	for {
		event, ok := events.Next()
		if !ok {
			break
		}
		if event.Err != nil {
			return "", event.Err
		}
		if event.Output == nil || event.Output.MessageOutput == nil {
			continue
		}
		msg, err := event.Output.MessageOutput.GetMessage()
		if err != nil {
			return "", err
		}
		if msg.Role == schema.Assistant {
			answer = msg.Content
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if answer == "" {
		return "", errors.New("embedded agent ended without an assistant message")
	}
	return answer, nil
}
