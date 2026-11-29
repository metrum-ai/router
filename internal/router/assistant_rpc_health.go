// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

var (
	errRPCVersion = assistantFailure{class: "agent-incompatible-version", reason: "The console requires Pi CLI version 1.6.0."}
	errRPCTools   = assistantFailure{class: "agent-tool-mismatch", reason: "The active Pi tools differ from the router tool allowlist."}
)

type assistantRPCDiagnostic struct {
	State   string `json:"state"`
	Ready   bool   `json:"ready"`
	Mode    string `json:"mode"`
	Version string `json:"version,omitempty"`
	Class   string `json:"class,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type assistantRPCHealth struct {
	mode   string
	cancel context.CancelFunc
	done   chan struct{}
	// Published to readers by closing done.
	result assistantRPCDiagnostic
}

func startAssistantRPCHealth(dir string, cfg AssistantConfig) *assistantRPCHealth {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	if cfg.Backend.Mode == "" || cfg.Backend.Mode == "embedded" {
		h := &assistantRPCHealth{mode: "embedded-go", cancel: cancel, done: make(chan struct{}), result: assistantRPCDiagnostic{Mode: "embedded-go", Version: "eino/v0.9.23", State: "ready", Ready: true}}
		cancel()
		close(h.done)
		return h
	}
	if cfg.Backend.Mode == "external_service" {
		h := &assistantRPCHealth{mode: "external-service", cancel: cancel, done: make(chan struct{}), result: assistantRPCDiagnostic{Mode: "external-service", Ready: true, State: "ready"}}
		cancel()
		close(h.done)
		return h
	}
	mode := "external-rpc"
	h := &assistantRPCHealth{mode: mode, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(h.done)
		defer cancel()
		err := probeAssistantRPC(ctx, dir, cfg)
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		h.result = assistantRPCDiagnostic{Mode: mode, Ready: err == nil}
		if err == nil {
			h.result.State = "ready"
			h.result.Version = "1.6.0"
			return
		}
		h.result.State = "failed"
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
		return assistantRPCDiagnostic{Mode: "external-rpc", State: "failed", Class: errPiUnavailable.class, Detail: errPiUnavailable.reason}, nil
	}
	select {
	case <-h.done:
		return h.result, nil
	case <-ctx.Done():
		return assistantRPCDiagnostic{}, ctx.Err()
	}
}

func probeAssistantRPC(ctx context.Context, dir string, cfg AssistantConfig) error {
	if cfg.Backend.Mode != "external_process" || cfg.Backend.ExternalProcess == nil {
		return errPiUnavailable
	}

	// Exercise the production launcher and scoped tool handshake without starting
	// a provider relay, resolving a provider key, or sending a prompt.
	cfg.defaults()
	run := assistantPiRun{API: cfg.API, ReasoningEffort: cfg.ReasoningEffort, Model: cfg.Model,
		MaxTokens: cfg.MaxTokens, Tools: append(append(assistantReadToolDefinitions(), assistantVisualDefinition()), assistantKeyDefinitions()...)}
	run.external = cfg.Backend.ExternalProcess
	run.provider = cfg.Provider
	run.Tools = append(run.Tools, assistantQuotaPivotDefinition(), assistantChartDefinition(), assistantUsageDefinition())
	run.Tools = append(run.Tools, assistantIncidentDefinitions()...)
	return executeAssistantRPC(ctx, dir, run, nil, nil)
}

// discovery returns immediately while the single process-wide probe is pending.
func (h *assistantRPCHealth) discover(w http.ResponseWriter, r *http.Request) {
	if h != nil {
		select {
		case <-h.done:
		default:
			w.Header().Set("Retry-After", "1")
			writeJSON(w, http.StatusAccepted, map[string]any{"agents": map[string]any{}, "runtime": assistantRPCDiagnostic{Mode: h.mode, State: "starting"}})
			return
		}
	}
	health, ok := h.available(w, r)
	if ok {
		writeJSON(w, http.StatusOK, map[string]any{"version": "1.90.2", "mode": "sse", "runtime": health, "agents": map[string]any{"default": map[string]string{"name": "Router assistant", "description": "Read authorized router reports"}}})
	}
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
