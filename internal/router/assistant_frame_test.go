// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssistantSandboxFrameEnvelope(t *testing.T) {
	w := httptest.NewRecorder()
	serveAssistantFrame(w)
	policy := w.Header().Get("Content-Security-Policy")
	for _, directive := range []string{"default-src 'none'", "connect-src 'none'", "base-uri 'none'", "form-action 'none'", "frame-ancestors 'self'", "sandbox allow-scripts"} {
		if !strings.Contains(policy, directive) {
			t.Errorf("missing %s", directive)
		}
	}
	if strings.Contains(policy, "allow-same-origin") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("frame must be opaque and uncached")
	}
	html := w.Body.String()
	if !strings.Contains(html, `content="`+assistantFramePolicy+`"><script>`) || !strings.Contains(html, assistantFrameBootstrap) {
		t.Fatal("frame bootstrap must follow the host policy")
	}
}
