// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

//go:build !assistant_embed

package router

import (
	"os"
	"testing"
)

func requireAssistantIntegration(t *testing.T) {
	t.Helper()
	if os.Getenv("ROUTER_ASSISTANT_DEV_DIR") == "" {
		t.Skip("source integration requires a prepared ROUTER_ASSISTANT_DEV_DIR")
	}
}
