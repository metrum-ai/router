// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Run with ROUTER_FORM_BROWSER=1 and
// the admin web package's Playwright dependencies and Chromium installation.
func TestMountedAssistantInputBrowser(t *testing.T) {
	if os.Getenv("ROUTER_FORM_BROWSER") != "1" {
		t.Skip("set ROUTER_FORM_BROWSER to run mounted Chromium acceptance")
	}
	t.Setenv("FORM_FIXTURE_KEY", "fixture")
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var in struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
			Tools []struct{ Function struct{ Name string } }
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || len(in.Messages) == 0 {
			http.Error(w, "invalid fixture input", 400)
			return
		}
		for _, msg := range in.Messages {
			if strings.Contains(string(msg.Content), "2026-01-02T03:04:05Z") {
				t.Error("posture report reached model")
			}
			if strings.Contains(string(msg.Content), "BROWSER_PROVIDER_KEY") || strings.Contains(string(msg.Content), "sk-fixture-browser") {
				t.Error("provider form values reached model")
			}
			if strings.Contains(string(msg.Content), "rtr_alice_search_dev_") || strings.Contains(string(msg.Content), "rtr_admin_") {
				t.Error("issued credential reached model")
			}
		}
		question := ""
		for _, msg := range in.Messages {
			if msg.Role == "user" {
				question = string(msg.Content)
			}
		}
		delta := map[string]any{"role": "assistant"}
		finish := "stop"
		last := in.Messages[len(in.Messages)-1]
		switch {
		case strings.Contains(question, "set up a graph") || strings.Contains(question, "list keys and draw a chart") || strings.Contains(question, "how do I change the quota"):
			found := false
			for _, tool := range in.Tools {
				switch tool.Function.Name {
				case assistantChangeTool:
					found = true
				case assistantInputTool, assistantRegistryProposalTool, proposeCallerEdit, proposeCallerQuota, proposeCallerRevocation:
					t.Error("unexpected eager write schema")
				}
			}
			if !found {
				t.Error("authorized discovery missing")
			}
			delta["content"] = "Read-only request completed."
		case strings.Contains(question, "viewer"):
			for _, tool := range in.Tools {
				if tool.Function.Name == "request_input" || tool.Function.Name == assistantChangeTool {
					t.Error("viewer received write form tool")
				}
			}
			delta["content"] = "Viewer has no write form."
		case last.Role == "tool" && !strings.Contains(string(last.Content), "Available routes:") && !strings.Contains(string(last.Content), "Open a trusted browser form"):
			out := string(last.Content)
			var content string
			if json.Unmarshal(last.Content, &content) == nil {
				out = content
			}
			switch {
			case strings.Contains(out, `"valid"`):
				delta["content"] = "Validation succeeded."
			case strings.Contains(out, "submitted"):
				delta["content"] = "Operator submitted the form."
			case strings.Contains(out, "expired"):
				delta["content"] = "The form expired."
			case strings.Contains(out, "cancelled"):
				delta["content"] = "Operator cancelled the form."
			case strings.Contains(out, "awaiting-user-confirmation"):
				delta["content"] = "Review the proposed change."
			default:
				t.Errorf("unexpected terminal tool outcome")
				delta["content"] = "Tool failed."
			}
			if strings.Contains(out, "743") || strings.Contains(out, "form_id") || strings.Contains(out, "proposal_id") {
				t.Error("private form data reached model")
			}
		default:
			name, args := "request_input", `{"operation":"updateCallerQuota","params":{"id":"alice"},"fields":["quota.day.requests"]}`
			if strings.Contains(question, "posture summary") {
				args = `{"operation":"saveAdminSecurityPostureReport","params":{},"fields":["report"]}`
			}
			if strings.Contains(question, "validate targets") {
				args = `{"operation":"validateConfigGroupTargets","params":{"group":"agent-default"},"fields":["targets"]}`
			}
			if strings.Contains(question, "validate provider") {
				args = `{"operation":"validateProvider","params":{"provider":"preview"},"fields":["base_url","dialect"]}`
			}
			if strings.Contains(question, "add a provider") {
				args = `{"operation":"putProvider","params":{"provider":"gamma"},"fields":["base_url","dialect","api_key_env"]}`
			}
			if strings.Contains(question, "issue a caller") {
				args = `{"operation":"issueCaller","params":{"project":"search","environment":"dev"},"fields":["owner_user","allow","key_slug"]}`
			}
			if strings.Contains(question, "issue an admin key") {
				args = `{"operation":"issueAdminKey","params":{},"fields":["expires_at"]}`
			}
			if strings.Contains(question, "rotate") {
				name, args = "propose_change", `{"operation":"rotateCaller","params":{"id":"alice"}}`
			}
			if strings.Contains(question, "revoke") {
				name, args = "proposeCallerRevocation", `{"id":"alice"}`
			}
			envelope := "{}"
			if last.Role == "tool" {
				if !strings.Contains(string(last.Content), name) {
					t.Errorf("discovery omitted %s", name)
				}
				raw, _ := json.Marshal(map[string]any{"tool": name, "arguments": json.RawMessage(args)})
				envelope = string(raw)
			}
			name, args = assistantChangeTool, envelope
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": fmt.Sprintf("call_fixture_%d", len(in.Messages)), "type": "function", "function": map[string]string{"name": name, "arguments": args}}}
			finish = "tool_calls"
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk, _ := json.Marshal(map[string]any{"id": "fixture", "object": "chat.completion.chunk", "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}, "usage": map[string]int{"prompt_tokens": 20, "completion_tokens": 9, "total_tokens": 29}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	}))
	defer model.Close()
	s, _ := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		c = providerFormGrants(c)
		c = strings.Replace(c, "    path_prefix: /admin", "    path_prefix: /admin\n    security: {enabled: true}", 1)
		c = strings.Replace(c, "  identifiers:", "        - \"p, basic:admin, search/dev, admin:security_reports, write\"\n  identifiers:", 1)
		c = strings.Replace(c, "  identifiers:", "        - \"p, basic:admin, *, admin:keys, issue\"\n  identifiers:", 1)
		c = strings.Replace(c, "allow_console_writes: true", "allow_console_writes: true, requests_per_minute: 30, backend: {mode: embedded}, provider: fixture, api: openai-completions, api_key_env: FORM_FIXTURE_KEY, base_url: "+model.URL+"/v1, timeout: 90s", 1)
		c = strings.Replace(c, "update|revoke", "update|revoke|issue|rotate\"\n        - \"p, basic:admin, *, admin:config, read|write\"\n        - \"p, basic:admin, *, admin:catalog, read", 1)
		return strings.Replace(c, "basic:other, search/dev, admin:quotas, read|write", "basic:other, search/dev, admin:quotas, read", 1)
	})
	// Advance only the isolated fixture records so Chromium can observe expiry
	// without waiting for the operator's normal review window.
	mux := http.NewServeMux()
	mux.Handle("/", s.Handler())
	mux.HandleFunc("POST /fixture/expire-pending", func(w http.ResponseWriter, r *http.Request) {
		for _, model := range []any{&assistantInputRecord{}, &consoleApproval{}} {
			if err := s.usage.db.Model(model).Where("state = ?", "pending").Update("expires", time.Now().Add(-time.Second).UnixMilli()).Error; err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
		}
		w.WriteHeader(204)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	cmd := exec.CommandContext(t.Context(), "node", "admindist/web/e2e/input-mounted.cjs", server.URL)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadActiveCanonicalConfig(s.configControlPlane, "prod")
	if err != nil {
		t.Fatal(err)
	}
	for _, caller := range loaded.Callers {
		if caller.ID == "alice" && caller.Quota.Day.Requests == 743 && caller.Status == accountStatusDisabled {
			return
		}
	}
	t.Fatal("confirmed quota and revocation missing from active database")
}
