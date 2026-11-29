// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

var (
	errRPCVersion = assistantFailure{class: "agent-incompatible-version", reason: "The embedded console requires Pi CLI version 1.6.0."}
	errRPCTools   = assistantFailure{class: "agent-tool-mismatch", reason: "The active Pi tools differ from the router tool allowlist."}
)

type assistantRPCDiagnostic struct {
	Ready   bool   `json:"ready"`
	Mode    string `json:"mode"`
	Version string `json:"version,omitempty"`
	Class   string `json:"class,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type assistantRPCHealth struct {
	cancel context.CancelFunc
	done   chan struct{}
	// Published to readers by closing done.
	result assistantRPCDiagnostic
}

func startAssistantRPCHealth(cfg AssistantConfig) *assistantRPCHealth {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	h := &assistantRPCHealth{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		defer cancel()
		err := probeEmbeddedAssistantRPC(ctx, cfg)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		h.result = assistantRPCDiagnostic{Mode: "embedded-rpc", Ready: err == nil}
		if err == nil {
			h.result.Version = "1.6.0"
			return
		}
		f := classifyAssistantFailure(err)
		h.result.Class, h.result.Detail = f.class, f.reason
		if ctx.Err() != context.Canceled {
			slog.Warn("assistant_rpc_not_ready", "class", f.class, "reason", f.reason)
		}
	}()
	return h
}

func (h *assistantRPCHealth) wait(ctx context.Context) (assistantRPCDiagnostic, error) {
	if h == nil {
		return assistantRPCDiagnostic{Mode: "embedded-rpc", Class: errPiUnavailable.class, Detail: errPiUnavailable.reason}, nil
	}
	select {
	case <-h.done:
		return h.result, nil
	case <-ctx.Done():
		return assistantRPCDiagnostic{}, ctx.Err()
	}
}

func probeEmbeddedAssistantRPC(ctx context.Context, cfg AssistantConfig) error {
	dir := os.Getenv("DATA_DIR")
	if dir == "" {
		return errPiUnavailable
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return errPiUnavailable
	}
	node, err := assistantNodeExecutable(dir, cfg.Runtime)
	if err != nil {
		return errPiUnavailable
	}
	cli, extension, err := materializeAssistantRPC(dir)
	if err != nil {
		return errPiUnavailable
	}
	// Exercise the production launcher and scoped tool handshake without starting
	// a provider relay, resolving a provider key, or sending a prompt.
	run := assistantPiRun{Model: cfg.Model, BaseURL: "http://127.0.0.1:1/v1", Token: "probe-only",
		MaxTokens: cfg.MaxTokens, Tools: append(append(assistantReadToolDefinitions(), assistantVisualDefinition()), assistantKeyDefinitions()...)}
	if cfg.AllowConsoleWrites {
		run.Tools = append(run.Tools, assistantProposalDefinition(proposeCallerQuota), assistantProposalDefinition(proposeCallerRevocation))
	}
	return executeAssistantRPC(ctx, node, cli, extension, dir, run, nil, nil)
}

func (h *assistantRPCHealth) available(w http.ResponseWriter, r *http.Request) (assistantRPCDiagnostic, bool) {
	health, err := h.wait(r.Context())
	if err != nil {
		return health, false
	}
	if !health.Ready {
		f := assistantFailure{class: health.Class, reason: health.Detail}
		noteAssistantFailure(r, f)
		w.Header().Set("X-Assistant-Error-Class", f.class)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"agents": map[string]any{}, "runtime": health})
		return health, false
	}
	return health, true
}
