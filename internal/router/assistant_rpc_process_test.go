// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssistantRPCProcessRecentHistory(t *testing.T) {
	cli := os.Getenv("ROUTER_TEST_PI_CLI")
	if cli == "" {
		t.Skip("set ROUTER_TEST_PI_CLI to exercise operator Pi")
	}
	dir := t.TempDir()
	t.Setenv("DATA_DIR", filepath.Join(t.TempDir(), "unused"))
	const key = "private-provider-fixture"
	t.Setenv("ASSISTANT_RPC_PROVIDER_KEY", key)
	t.Setenv("NODE_OPTIONS", "--require=/nonexistent-inherited-module")
	history := []assistantMessage{{"user", "Prior question"}, {"assistant", "Earlier answer"}, {"user", "Follow up"}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("missing parent-side provider authorization")
		}
		var req struct {
			Reasoning struct{ Effort string }
			Input     []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if r.URL.Path != "/responses" || req.Reasoning.Effort != "high" {
			t.Error("wrong Responses route or reasoning level")
		}
		if len(req.Input) < 4 {
			t.Error("native session lost history")
		} else if strings.Contains(string(req.Input[len(req.Input)-1].Content), "Another follow-up") {
			var sawAnswer bool
			for _, msg := range req.Input {
				if msg.Role == "assistant" && strings.Contains(string(msg.Content), "Answered") {
					sawAnswer = true
				}
			}
			if !sawAnswer {
				t.Error("restored Pi session lost the settled answer")
			}
		} else {
			last := req.Input[len(req.Input)-3:]
			for i, m := range last {
				if m.Role != history[i].Role || !strings.Contains(string(m.Content), history[i].Content) {
					t.Errorf("incorrect history at %d", i)
				}
			}
		}
		runs, _ := filepath.Glob(filepath.Join(dir, "agent", "rpc-*"))
		if len(runs) != 1 {
			t.Error("expected one private run directory")
		} else {
			runDir := runs[0]
			for _, name := range []string{".", "agent", "sessions", "home", "work", "tmp"} {
				st, err := os.Lstat(filepath.Join(runDir, name))
				if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 {
					t.Errorf("expected private run directory %s", name)
				}
			}
			for _, name := range []string{"sessions/turn.jsonl", "rpc.sock"} {
				st, err := os.Lstat(filepath.Join(runDir, name))
				if err != nil || st.Mode().Perm() != 0600 {
					t.Errorf("expected private %s", name)
				}
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.output_item.added","output_index":0,"item":{"type":"message","id":"msg_fixture","role":"assistant","content":[]}}`,
			`{"type":"response.output_text.delta","output_index":0,"delta":"Answered"}`,
			`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","id":"msg_fixture","role":"assistant","content":[{"type":"output_text","text":"Answered","annotations":[]}]}}`,
			`{"type":"response.completed","response":{"id":"resp_fixture","status":"completed","usage":{"input_tokens":8,"output_tokens":3,"total_tokens":11,"output_tokens_details":{"reasoning_tokens":2}}}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	defer upstream.Close()
	agent := t.TempDir()
	manifest := map[string]any{"providers": map[string]any{"operator": map[string]any{"api": "openai-responses", "apiKey": "$ASSISTANT_RPC_PROVIDER_KEY", "baseUrl": upstream.URL, "models": []any{map[string]any{"id": "fixture", "reasoning": true, "input": []string{"text"}, "contextWindow": 128000, "maxTokens": 2048}}}}}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(agent, "models.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := AssistantConfig{Enabled: true, Provider: "operator", Model: "fixture", API: "openai-responses", ReasoningEffort: "high", Backend: AssistantBackendConfig{Mode: "external_process", ExternalProcess: &AssistantExternalProcessConfig{Executable: cli, AgentDir: agent, PassEnv: []string{"PATH", "ASSISTANT_RPC_PROVIDER_KEY"}}}}
	var text strings.Builder
	turn := &assistantSessionTurn{Backend: "external_process"}
	ctx := context.WithValue(context.Background(), conversationRunKey{}, turn)
	service := &Service{httpClient: upstream.Client(), instanceBaseDir: dir}
	used, err := service.runAssistantTurn(ctx, cfg, history, nil, nil, func(delta string) { text.WriteString(delta) })
	if err != nil || used != 11 || text.String() != "Answered" {
		t.Fatalf("history turn usage=%d err=%v", used, err)
	}
	if len(turn.PiState) == 0 {
		t.Fatal("Pi session missing after settled response")
	}
	restored := &assistantSessionTurn{Backend: "external_process", PiState: turn.PiState}
	ctx = context.WithValue(t.Context(), conversationRunKey{}, restored)
	if _, err := service.runAssistantTurn(ctx, cfg, []assistantMessage{{Role: "user", Content: "Another follow-up"}}, nil, nil, func(string) {}); err != nil {
		t.Fatal("native Pi resume failed", err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "agent", "rpc-*"))
	if len(files) != 0 {
		t.Fatal("run directory survived completion")
	}
}

func TestAssistantCLIAgentDirectoryCapability(t *testing.T) {
	for _, hasFlag := range []bool{false, true} {
		dir := t.TempDir()
		cli := filepath.Join(dir, "pi")
		help := "--mode --tools --no-tools --no-builtin-tools --no-extensions --no-mcp --no-context-files --no-skills --no-prompt-templates --no-themes --no-approve --offline --provider --model --session --session-dir --extension --system-prompt PI_CODING_AGENT_DIR PI_CODING_AGENT_SESSION_DIR"
		if hasFlag {
			help += " --agent-dir"
		}
		script := "#!/bin/sh\ncase \"$1\" in --version) echo 1.6.0;; --help) printf '%s\\n' " + help + ";; esac\n"
		if err := os.WriteFile(cli, []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		_, got, err := assistantCLIHandshake(t.Context(), cli, dir, []string{"PI_CODING_AGENT_DIR=" + dir, "PI_CODING_AGENT_SESSION_DIR=" + dir})
		if err != nil || got != hasFlag {
			t.Fatalf("help advertises --agent-dir=%t, detected %t: %v", hasFlag, got, err)
		}
	}
}

// A verified probe has no prompt. Its child can finish the handshake before
// the extension runtime finishes disposing resources on stdin EOF.
func TestAssistantRPCProbeSlowDisposal(t *testing.T) {
	testAssistantRPCProbe(t, false)
}

func TestAssistantRPCHealthRejectsToolMismatch(t *testing.T) { testAssistantRPCProbe(t, true) }

func testAssistantRPCProbe(t *testing.T, mismatch bool) {
	t.Helper()
	const script = `
const fs = require("node:fs");
const flags = "--mode --tools --no-tools --no-builtin-tools --no-extensions --no-mcp --no-context-files --no-skills --no-prompt-templates --no-themes --no-approve --offline --provider --model --session --session-dir --extension --system-prompt PI_CODING_AGENT_DIR PI_CODING_AGENT_SESSION_DIR";
if (process.argv[2] === "--version") { console.log("1.6.0"); return; }
if (process.argv[2] === "--help") { console.log(flags.split(" ").join("\n")); return; }
const req = require("node:http").request({socketPath:process.env.ROUTER_TOOL_SOCKET,method:"POST",path:"/ready",
 headers:{authorization:"Bearer "+process.env.ROUTER_TOOL_TOKEN}}, res=>res.resume());
req.end('{"tools":[]}');
const input = require("node:readline").createInterface({input:process.stdin});
input.on("line",line=>{
 const {id,type} = JSON.parse(line);
 const data = type === "get_state" ? {model:{provider:"router-relay",id:"fixture"}} : {commands:[]};
 console.log(JSON.stringify({id,type:"response",command:type,success:true,data}));
});
input.on("close",()=>setInterval(()=>{},60000));
`
	source := script
	if mismatch {
		source = strings.Replace(source, `{"tools":[]}`, `{"tools":["unexpected"]}`, 1)
	}
	node, entry, dir := piTestNode(t, source)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	exe := filepath.Join(t.TempDir(), "pi")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexec \"$TEST_NODE\" \"$TEST_ENTRY\" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_NODE", node)
	t.Setenv("TEST_ENTRY", entry)
	err := executeAssistantRPC(ctx, dir, assistantPiRun{external: &AssistantExternalProcessConfig{Executable: exe, PassEnv: []string{"TEST_NODE", "TEST_ENTRY"}}, provider: "router-relay", Model: "fixture"}, nil, nil)
	if mismatch && err != errRPCTools {
		t.Fatalf("tool mismatch returned %v", err)
	}
	if !mismatch && err != nil {
		t.Fatalf("completed probe reported %v during child disposal", err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "agent"))
	if err != nil || len(entries) != 0 {
		t.Fatal("probe left private state")
	}
}

func piTestNode(t *testing.T, script string) (node, entry, dataDir string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("system Node unavailable")
	}
	entry = filepath.Join(t.TempDir(), "fixture.cjs")
	if err := os.WriteFile(entry, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	return node, entry, t.TempDir()
}
