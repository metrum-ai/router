// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAssistantShutdownRejectsNewRuns(t *testing.T) {
	svc := &Service{cfg: &Config{}}
	svc.cfg.Server.AdminReports.Assistant.ShutdownGrace = "10ms"
	ctx, finish, ok := svc.assistantDrain.begin(t.Context())
	if !ok {
		t.Fatal("run rejected before shutdown")
	}
	done := svc.BeginAssistantShutdown()
	if _, _, ok := svc.assistantDrain.begin(t.Context()); ok {
		t.Fatal("new run admitted while draining")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("grace never elapsed")
	}
	if !errors.Is(context.Cause(ctx), errRouterRestarting) {
		t.Fatalf("unexpected cause: %v", context.Cause(ctx))
	}
	select {
	case <-done:
		t.Fatal("returned before terminal event")
	default:
	}
	finish()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("handler did not drain")
	}
}
