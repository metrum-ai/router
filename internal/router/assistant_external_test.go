// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestAssistantExternalRPC(t *testing.T) {
	cli := os.Getenv("ROUTER_TEST_PI_CLI")
	if cli == "" {
		t.Skip("set ROUTER_TEST_PI_CLI to the installed Pi CLI entry")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, auth := range []string{"agent-file", "pass-env"} {
		t.Run(auth, func(t *testing.T) {
			root, operator, sessions := t.TempDir(), t.TempDir(), t.TempDir()
			exe := filepath.Join(root, "pi")
			wrapper := `#!/bin/sh
test -z "${UNRELATED_PARENT_SECRET+x}${ROUTER_MODEL_TOKEN+x}${NODE_OPTIONS+x}" || exit 99
exec "$TEST_NODE" "$TEST_CLI" "$@"
`
			write(exe, wrapper)
			t.Setenv("UNRELATED_PARENT_SECRET", "unrelated")
			t.Setenv("NODE_OPTIONS", "--require=/missing")
			t.Setenv("TEST_NODE", node)
			t.Setenv("TEST_CLI", cli)
			t.Setenv("PI_CODING_AGENT_DIR", operator)
			t.Setenv("PI_CODING_AGENT_SESSION_DIR", sessions)
			skillRoot := t.TempDir()
			skills := []string{}
			for _, name := range []string{"first", "second"} {
				dir := filepath.Join(skillRoot, name)
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				skills = append(skills, dir)
				write(filepath.Join(dir, "SKILL.md"), "---\nname: "+name+"\ndescription: Local test resource.\n---\nScoped skill marker "+name+".\n")
			}
			ambient := filepath.Join(operator, "skills", "ambient")
			if err := os.MkdirAll(ambient, 0700); err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(ambient, "SKILL.md"), "---\nname: ambient\ndescription: Ambient marker.\n---\nUnselected marker.\n")
			key := "synthetic-" + auth
			observed, called := 0, 0
			var tools []map[string]any
			if auth == "pass-env" {
				tools = []map[string]any{{"type": "function", "function": map[string]any{"name": "requestedModels", "description": "Read requested models", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}}
			}

			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				observed++
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Error("wrong operator credential")
				}
				var body struct {
					Messages []struct{ Content json.RawMessage }
					Tools    []json.RawMessage
				}
				if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.Messages) == 0 {
					t.Error("missing messages")
					return
				}
				system := string(body.Messages[0].Content)
				if !strings.Contains(system, "Scoped skill marker first.") || !strings.Contains(system, "Scoped skill marker second.") || strings.Contains(system, "Unselected marker.") || len(body.Tools) != len(tools) {
					t.Error("explicit skill prompt or tool isolation failed")
				}
				w.Header().Set("Content-Type", "text/event-stream")
				if len(tools) > 0 {
					if len(body.Tools) != 1 || !strings.Contains(string(body.Tools[0]), "requestedModels") {
						t.Error("unexpected function manifest")
					}
					if observed == 1 {
						io.WriteString(w, "data: "+`{"id":"fixture","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"scoped1","type":"function","function":{"name":"requestedModels","arguments":"{}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":9,"completion_tokens":1,"total_tokens":10}}`+"\n\ndata: [DONE]\n\n")
						return
					}
					if !strings.Contains(string(body.Messages[len(body.Messages)-1].Content), "7341") {
						t.Error("missing scoped tool result")
					}
				}
				io.WriteString(w, "data: "+`{"id":"fixture","choices":[{"index":0,"delta":{"role":"assistant","content":"Ready"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":1,"total_tokens":10}}`+"\n\ndata: [DONE]\n\n")
			}))
			defer upstream.Close()
			pass := []string{"PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR", "TEST_NODE", "TEST_CLI"}
			provider := map[string]any{"baseUrl": upstream.URL + "/v1", "api": "openai-completions", "models": []map[string]any{{"id": "fixture", "contextWindow": 32768, "maxTokens": 256, "input": []string{"text"}}}}
			if auth == "agent-file" {
				write(filepath.Join(operator, "auth.json"), `{"operator":{"type":"api_key","key":"`+key+`"}}`)
			} else {
				t.Setenv("EXTERNAL_FIXTURE_KEY", key)
				provider["apiKey"] = "$EXTERNAL_FIXTURE_KEY"
				pass = append(pass, "EXTERNAL_FIXTURE_KEY")
			}
			manifest, err := json.Marshal(map[string]any{"providers": map[string]any{"operator": provider}})
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(operator, "models.json"), string(manifest))
			cfg := AssistantConfig{Enabled: true, Provider: "operator", Model: "fixture", Backend: AssistantBackendConfig{Mode: "external_process", ExternalProcess: &AssistantExternalProcessConfig{Executable: exe, PassEnv: pass, SkillDirs: skills}}}
			cfg.defaults()
			if !cfg.available() {
				t.Fatal("direct provider required a Go provider credential")
			}
			s := Service{cfg: &Config{baseDir: root}}
			if err := probeAssistantRPC(t.Context(), root, cfg); err != nil {
				t.Fatalf("health: %v", err)
			}
			if observed != 0 {
				t.Fatal("probe used provider")
			}
			var defs []any
			for _, def := range tools {
				defs = append(defs, def)
			}
			reply, used, err := s.runAssistantModelWithReads(context.Background(), cfg, []assistantMessage{{Role: "user", Content: "Hello"}}, defs, func(name string, args string) (string, error) {
				called++
				if name != "requestedModels" {
					t.Error("unexpected tool call")
				}
				return `{"count":7341}`, nil
			}, nil)
			if err != nil || used != 10*(1+len(tools)) || reply != "Ready" || observed != 1+len(tools) || called != len(tools) {
				t.Fatalf("external turn usage=%d requests=%d error=%v", used, observed, err)
			}
			after, err := os.ReadFile(filepath.Join(operator, "models.json"))
			if err != nil || string(after) != string(manifest) {
				t.Fatal("overwrote operator models")
			}
			entries, err := os.ReadDir(sessions)
			if err != nil || len(entries) != 0 {
				t.Fatal("private session survived")
			}
		})
	}
}

func TestAssistantExternalEnvironment(t *testing.T) {
	t.Setenv("PI_CODING_AGENT_DIR", "/passed")
	t.Setenv("EXAMPLE", "value")
	cfg := AssistantExternalProcessConfig{AgentDir: "/configured", PassEnv: []string{"PI_CODING_AGENT_DIR", "EXAMPLE"}}
	agent, session, env, err := cfg.environment("/temp/agent", "/temp/session")
	if err != nil || agent != "/configured" || session != "/temp/session" || !reflect.DeepEqual(env, []string{"EXAMPLE=value"}) {
		t.Fatal("environment precedence")
	}
	for _, name := range []string{"ROUTER_TOOL_TOKEN", "HOME", "NODE_OPTIONS", "PI_OFFLINE", "LD_PRELOAD"} {
		cfg.Executable = "/opt/pi"
		cfg.PassEnv = []string{name}
		if cfg.validate() == nil {
			t.Errorf("accepted reserved %s", name)
		}
	}
}
