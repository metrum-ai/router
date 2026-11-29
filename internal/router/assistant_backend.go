// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
)

type assistantBackendTurn struct {
	Config  AssistantConfig
	History []assistantMessage
	Tools   []map[string]any
	Call    func(string, json.RawMessage) (any, error)
	Text    func(string)
}

// assistantBackend starts after shared input validation and authorization.
// Each implementation receives the same scoped tool executor and text sink.
type assistantBackend interface {
	Run(context.Context, assistantBackendTurn) (int, error)
}

type embeddedBackend struct{ service *Service }
type processBackend struct{ service *Service }
type serviceBackend struct{ service *Service }

func (s *Service) assistantBackend(mode string) (assistantBackend, error) {
	switch mode {
	case "", "embedded":
		return embeddedBackend{s}, nil
	case "external_process":
		return processBackend{s}, nil
	case "external_service":
		return serviceBackend{s}, nil
	default:
		return nil, errAssistantConfig
	}
}

func (b embeddedBackend) Run(ctx context.Context, t assistantBackendTurn) (int, error) {
	return b.service.runEmbeddedAssistant(ctx, t.Config, t.History, t.Tools, t.Call, t.Text)
}
func (b serviceBackend) Run(ctx context.Context, t assistantBackendTurn) (int, error) {
	return 0, b.service.runAssistantService(ctx, t.Config, t.History, t.Tools, t.Call, t.Text)
}
