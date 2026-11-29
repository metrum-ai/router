// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestMountedAssistantTruncation(t *testing.T) {
	t.Setenv("ASSISTANT_LIMIT_HASH", mustBcryptHash(t, "fixture"))
	t.Setenv("ASSISTANT_LIMIT_MODEL_KEY", "fixture")
	for _, tc := range []struct {
		name, reason, first, final string
		success                    bool
		requests                   int
	}{
		{"length", "max_output_tokens", "Cost is 1.25 USD. Incom", "More data arrived. Unfin", true, 2},
		{"no complete text", "max_output_tokens", "Incom", "Unfin", false, 2},
		{"moderated", "content_filter", "Completed sentence. Incom", "", false, 1},
		{"unknown", "unknown_reason", "Completed sentence. Incom", "", false, 1},
		{"no reason", "", "Completed sentence. Incom", "", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Max   int `json:"max_output_tokens"`
					Tools []json.RawMessage
				}
				if json.NewDecoder(r.Body).Decode(&req) != nil {
					t.Error("bad request")
					return
				}
				n := calls.Add(1)
				text := tc.first
				wantCap := 12
				if n > 1 {
					text = tc.final
					wantCap = 4
				}
				if int(n) > tc.requests || req.Max != wantCap || (len(req.Tools) == 0) != (n == 2) {
					t.Errorf("round %d cap %d tools %d", n, req.Max, len(req.Tools))
				}
				w.Header().Set("Content-Type", "text/event-stream")
				for _, piece := range strings.SplitAfter(text, ".") {
					raw, _ := json.Marshal(piece)
					fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%s}\n\n", raw)
				}
				fmt.Fprintf(w, "data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":%q},\"usage\":{\"input_tokens\":3,\"output_tokens\":%d,\"total_tokens\":%d}}}\n\n", tc.reason, wantCap, wantCap+3)
			}))
			defer provider.Close()
			cfg := testConfig(t, provider.URL, "fixture", t.TempDir())
			cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(t.TempDir(), "usage.sqlite"))
			cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, PathPrefix: "/admin", Assistant: AssistantConfig{Enabled: true, API: "openai-responses", BaseURL: provider.URL, APIKeyEnv: "ASSISTANT_LIMIT_MODEL_KEY", MaxTokens: 16}}
			cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true, Users: []AdminBasicAuthUser{{Username: "reader", Subject: "basic:reader", Domain: "local/test", PasswordHashEnv: "ASSISTANT_LIMIT_HASH"}}}
			cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{"p, basic:reader, local/test, admin:assistant, use"}}
			s, err := New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			request := func(method, path string) *http.Request {
				r := httptest.NewRequest(method, "http://localhost/admin/api/assistant/"+path, strings.NewReader(`{"threadId":"th","runId":"r","messages":[{"role":"user","content":"question"}]}`))
				r.RemoteAddr = "127.0.0.1:44332"
				r.SetBasicAuth("reader", "fixture")
				r.Header.Set("Origin", "http://localhost")
				return r
			}
			csrf := httptest.NewRecorder()
			s.Handler().ServeHTTP(csrf, request("GET", "csrf"))
			r := request("POST", "agent/default/run")
			for _, c := range csrf.Result().Cookies() {
				r.AddCookie(c)
				if c.Name == adminReportsCSRFCookie {
					r.Header.Set("X-CSRF-Token", c.Value)
				}
			}
			w := httptest.NewRecorder()
			s.Handler().ServeHTTP(w, r)
			var answer strings.Builder
			var terminal string
			for _, line := range strings.Split(w.Body.String(), "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				var e struct{ Type, Delta string }
				if json.Unmarshal([]byte(data), &e) != nil {
					t.Fatal("invalid SSE")
				}
				switch e.Type {
				case "TEXT_MESSAGE_CONTENT":
					answer.WriteString(e.Delta)
				case "RUN_FINISHED", "RUN_ERROR":
					terminal = e.Type
				}
			}
			if w.Code != 200 || int(calls.Load()) != tc.requests {
				t.Fatalf("HTTP %d provider requests %d stream %s", w.Code, calls.Load(), w.Body.String())
			}
			if tc.success {
				if terminal != "RUN_FINISHED" || answer.String() != "Cost is 1.25 USD.\n\nMore data arrived.\n\nAnswer truncated: the completion token limit was reached." {
					t.Fatalf("terminal %s text %q", terminal, answer.String())
				}
			} else if terminal != "RUN_ERROR" || strings.Contains(answer.String(), "Answer truncated") || (tc.reason == "max_output_tokens" && answer.Len() != 0) {
				t.Fatalf("terminal %s text %q", terminal, answer.String())
			}
			if tc.name == "no complete text" && !strings.Contains(w.Body.String(), `"message":"Answer truncated before a complete sentence."`) {
				t.Fatal("missing classified truncation reason")
			}
			expected := 15
			if tc.requests == 2 {
				expected += 7
			}
			if s.assistantLimits.tokens != expected {
				t.Fatalf("charged %d want %d", s.assistantLimits.tokens, expected)
			}
		})
	}
}
