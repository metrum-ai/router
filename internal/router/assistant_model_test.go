// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import "testing"

func TestAssistantAdmissionLimits(t *testing.T) {
	cfg := AssistantConfig{RequestsPerMinute: 1, DailyTokenBudget: 16}
	var limits assistantLimits
	if _, f := limits.reserve(cfg, 17); f.class != "daily-budget" {
		t.Fatal(f)
	}
	if _, f := limits.reserve(cfg, 8); f.class != "" {
		t.Fatal(f)
	}
	if _, f := limits.reserve(cfg, 8); f.class != "rate-limit" {
		t.Fatal(f)
	}
}
