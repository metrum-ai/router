// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Run with ROUTER_FORM_BROWSER=1, the built console, and
// the admin web package's Playwright dependencies and Chromium installation.
func TestMountedAssistantInputBrowser(t *testing.T) {
	if os.Getenv("ROUTER_FORM_BROWSER") != "1" {
		t.Skip("set ROUTER_FORM_BROWSER to run mounted Chromium acceptance")
	}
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
		question := ""
		for _, msg := range in.Messages {
			if strings.Contains(string(msg.Content), "BROWSER_PROVIDER_KEY") || strings.Contains(string(msg.Content), "sk-fixture-browser") {
				t.Error("provider form values reached model")
			}
			if strings.Contains(string(msg.Content), "rtr_alice_search_dev_") {
				t.Error("issued credential reached model")
			}
			if msg.Role == "user" {
				question = string(msg.Content)
			}
		}
		delta := map[string]any{"role": "assistant"}
		last := in.Messages[len(in.Messages)-1]
		switch {
		case strings.Contains(question, "viewer"):
			for _, tool := range in.Tools {
				if tool.Function.Name == "request_input" {
					t.Error("viewer received write form tool")
				}
			}
			delta["content"] = "Viewer has no write form."
		case last.Role == "tool":
			out := string(last.Content)
			switch {
			case strings.Contains(out, "invalid"):
				delta["content"] = "Validation failed."
			case strings.Contains(out, "valid"):
				delta["content"] = "Validation succeeded."
			case strings.Contains(out, "submitted"):
				delta["content"] = "Operator submitted the form."
			case strings.Contains(out, "cancelled"):
				delta["content"] = "Operator cancelled the form."
			case strings.Contains(out, "awaiting-user-confirmation"):
				delta["content"] = "Review the proposed revocation."
			default:
				t.Errorf("unexpected terminal tool outcome")
				delta["content"] = "Tool failed."
			}
			if strings.Contains(out, "743") || strings.Contains(out, "form_id") || strings.Contains(out, "proposal_id") {
				t.Error("private form data reached model")
			}
		default:
			name, args := "request_input", `{"operation":"updateCallerQuota","params":{"id":"alice"},"fields":["quota.day.requests"]}`
			if strings.Contains(question, "add a provider") {
				args = `{"operation":"putProvider","params":{"provider":"gamma"},"fields":["base_url","dialect","api_key_env"]}`
			}
			if strings.Contains(question, "validate targets") {
				args = `{"operation":"validateConfigGroupTargets","params":{"group":"agent-default"},"fields":["targets"]}`
			}
			if strings.Contains(question, "validate provider") {
				args = `{"operation":"validateProvider","params":{"provider":"preview"},"fields":["base_url","dialect"]}`
			}
			if strings.Contains(question, "issue a caller") {
				args = `{"operation":"issueCaller","params":{"project":"search","environment":"dev"},"fields":["owner_user","allow","key_slug"]}`
			}
			if strings.Contains(question, "rotate") {
				name, args = "propose_change", `{"operation":"rotateCaller","params":{"id":"alice"}}`
			}
			if strings.Contains(question, "revoke") {
				name, args = "proposeCallerRevocation", `{"id":"alice"}`
			}
			delta["tool_calls"] = []any{map[string]any{"index": 0, "id": "call_fixture", "type": "function", "function": map[string]string{"name": name, "arguments": args}}}
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"choices": []any{map[string]any{"message": delta}},
			"usage":   map[string]int{"prompt_tokens": 20, "completion_tokens": 9, "total_tokens": 29},
		})
	}))
	defer model.Close()
	s, _ := newMountedConsoleFixtureWithConfig(t, func(c string) string {
		c = providerFormGrants(c)
		c = strings.Replace(c, "allow_console_writes: true", "allow_console_writes: true, base_url: "+model.URL+"/v1, timeout: 90s", 1)
		c = strings.Replace(c, "      policy:\n", "      policy:\n        - \"p, basic:admin, search/dev, admin:reports, read\"\n        - \"p, basic:other, search/dev, admin:reports, read\"\n", 1)
		c = strings.Replace(c, "update|revoke", "update|revoke|issue|rotate\"\n        - \"p, basic:admin, *, admin:config, read|write\"\n        - \"p, basic:admin, *, admin:catalog, read", 1)
		return strings.Replace(c, "basic:other, search/dev, admin:quotas, read|write", "basic:other, search/dev, admin:quotas, read", 1)
	})
	server := httptest.NewServer(s.Handler())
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
