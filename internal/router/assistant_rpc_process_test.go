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
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAssistantRPCProcessRecentHistory(t *testing.T) {
	requireAssistantIntegration(t)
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
		} else {
			last := req.Input[len(req.Input)-3:]
			for i, m := range last {
				if m.Role != history[i].Role || !strings.Contains(string(m.Content), history[i].Content) {
					t.Errorf("incorrect history at %d", i)
				}
			}
			var prompt string
			if err := json.Unmarshal(req.Input[0].Content, &prompt); err != nil {
				t.Error("expected text instructions")
				return
			}
			for _, skill := range []string{"api-key-inventory", "quotas", "reports", "routing-config", "security", "charting"} {
				body, err := os.ReadFile(filepath.Join("..", "..", "agent", "skills", skill, "SKILL.md"))
				if err != nil || !strings.Contains(prompt, strings.TrimSpace(string(body))) {
					t.Errorf("missing complete %s skill", skill)
				}
			}
		}
		files, _ := filepath.Glob(filepath.Join(dir, "agent", "rpc-*", "agent", "models.json"))
		if len(files) != 1 {
			t.Error("expected private model configuration")
		} else {
			data, err := os.ReadFile(files[0])
			info, statErr := os.Stat(files[0])
			if err != nil || statErr != nil || info.Mode().Perm() != 0600 || !strings.Contains(string(data), `"apiKey":"$ROUTER_MODEL_TOKEN"`) || strings.Contains(string(data), key) {
				t.Error("unsafe model configuration")
			}
		}
		if len(files) == 1 {
			runDir := filepath.Dir(filepath.Dir(files[0]))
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
	cfg := AssistantConfig{Enabled: true, ReasoningEffort: "high", BaseURL: upstream.URL, APIKeyEnv: "ASSISTANT_RPC_PROVIDER_KEY"}
	var text strings.Builder
	used, err := (&Service{httpClient: upstream.Client(), instanceBaseDir: dir}).runAssistantPi(context.Background(), cfg, history, nil, nil, func(delta string) { text.WriteString(delta) })
	if err != nil || used != 11 || text.String() != "Answered" {
		t.Fatalf("history turn usage=%d err=%v", used, err)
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
		script := "case \"$1\" in --version) echo 1.6.0;; --help) printf '%s\\n' " + help + ";; esac\n"
		if err := os.WriteFile(cli, []byte(script), 0600); err != nil {
			t.Fatal(err)
		}
		_, got, err := assistantCLIHandshake(t.Context(), "/bin/sh", cli, dir, []string{"PI_CODING_AGENT_DIR=" + dir, "PI_CODING_AGENT_SESSION_DIR=" + dir})
		if err != nil || got != hasFlag {
			t.Fatalf("help advertises --agent-dir=%t, detected %t: %v", hasFlag, got, err)
		}
	}
}

// A verified probe has no prompt. Its child can finish the handshake before
// the extension runtime finishes disposing resources on stdin EOF.
func TestAssistantRPCProbeSlowDisposal(t *testing.T) {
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
	node, entry, dir := piTestNode(t, script)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := executeAssistantRPC(ctx, node, entry, entry, dir, assistantPiRun{Model: "fixture"}, nil, nil)
	if err != nil {
		t.Fatalf("completed probe reported %v during child disposal", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "agent" || !entries[0].IsDir() {
		t.Fatalf("unexpected instance layout after probe: %v (%v)", entries, err)
	}
	entries, err = os.ReadDir(filepath.Join(dir, "agent"))
	if err != nil || len(entries) != 0 {
		t.Fatal("probe left private state")
	}
}
