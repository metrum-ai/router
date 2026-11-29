// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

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

func piTestRun() assistantPiRun {
	return assistantPiRun{
		Type: "run", Model: "fixture", BaseURL: "http://127.0.0.1:1/v1", Token: "scoped-relay-token", Messages: []assistantMessage{{"user", "show summary"}},
		Tools: []map[string]any{{"type": "function", "function": map[string]any{"name": "read"}}}, MaxTokens: 32, MaxRounds: 3, MaxToolCalls: 1,
	}
}

func TestAssistantPiNodeIsolationAndRead(t *testing.T) {
	node, entry, dataDir := piTestNode(t, `
const fs = require("node:fs");
const path = require("node:path");
const input = require("node:readline").createInterface({input:process.stdin});
const emit = v => console.log(JSON.stringify(v));
let phase=0;
input.on("line",line=>{
 const m=JSON.parse(line);
 if(phase++===0){
  if(process.env.OPENAI_API_KEY || process.env.PI_TEST_SECRET || process.env.NODE_OPTIONS || process.env.PATH)process.exit(41);
  const root=path.dirname(process.cwd());
  if(path.basename(process.cwd())!=="work" || fs.statSync(root).mode%512!==448)process.exit(42);
  for(const dir of [process.env.HOME,process.env.TMPDIR,process.env.PI_CODING_AGENT_DIR,process.env.PI_CODING_AGENT_SESSION_DIR]){
    if(path.dirname(dir)!==root || fs.statSync(dir).mode%512!==448)process.exit(43);
  }
  if(m.type!=="run" || m.model!=="fixture" || m.token!=="scoped-relay-token" || m.messages[0].content!=="show summary" || m.tools.length!==1 || m.maxRounds!==3 || m.maxToolCalls!==1 || m.maxTokens!==32)process.exit(44);
  emit({type:"text",text:"Reading. "});
  emit({type:"tool",name:"read",id:"call-1",args:{limit:1}});
 }else{
  if(m.type!=="result" || m.id!=="call-1" || m.data.count!==7 || m.data.label.includes("sk-proj-"))process.exit(45);
  emit({type:"text",text:"Seven."});
  emit({type:"done"});
  input.close();
 }
});`)
	if runtime.GOOS == "windows" {
		t.Skip("POSIX directory permissions")
	}
	t.Setenv("OPENAI_API_KEY", "private-provider-fixture")
	t.Setenv("PI_TEST_SECRET", "private-environment-fixture")
	t.Setenv("NODE_OPTIONS", "--require=/nonexistent-injection-test")
	var output strings.Builder
	calls := 0
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := executeAssistantPi(ctx, node, entry, dataDir, piTestRun(), func(name string, args json.RawMessage) (any, error) {
		calls++
		if name != "read" || string(args) != `{"limit":1}` {
			t.Error("unexpected callback")
		}
		return map[string]any{"count": 7, "label": "sk-proj-" + strings.Repeat("a", 48)}, nil
	}, func(delta string) { output.WriteString(delta) })
	if err != nil || calls != 1 || output.String() != "Reading. Seven." {
		t.Fatalf("calls=%d output=%q err=%v", calls, output.String(), err)
	}
	if entries, err := os.ReadDir(dataDir); err != nil || len(entries) != 0 {
		t.Fatal("child directories remain")
	}
}

func TestAssistantPiCancellationReapsChild(t *testing.T) {
	node, entry, dataDir := piTestNode(t, `process.stdin.once("data",()=>{console.log(JSON.stringify({type:"text",text:String(process.pid)}));setInterval(()=>{},5000)});`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pid := 0
	err := executeAssistantPi(ctx, node, entry, dataDir, piTestRun(), nil, func(text string) { pid, _ = strconv.Atoi(text); cancel() })
	if !errors.Is(err, context.Canceled) || pid == 0 {
		t.Fatalf("cancellation err=%v pid=%d", err, pid)
	}
	if runtime.GOOS != "windows" {
		proc, err := os.FindProcess(pid)
		if err == nil {
			defer proc.Release()
			if proc.Signal(syscall.Signal(0)) == nil {
				t.Fatal("child was not reaped")
			}
		}
	}
	if entries, err := os.ReadDir(dataDir); err != nil || len(entries) != 0 {
		t.Fatal("canceled run left private state")
	}
}

func TestAssistantPiRejectsInvalidIPC(t *testing.T) {
	for _, tc := range []struct {
		name, frames string
		want         error
		calls        int
	}{
		{"unknown", `{"type":"private-adapter-message"}`, errPiProtocol, 0},
		{"tool cap", `{"type":"tool","id":"1","name":"read","args":{}}
{"type":"tool","id":"2","name":"read","args":{}}`, errAssistantCalls, 1},
		{"oversize", strings.Repeat("a", assistantModelBytes+1), errAssistantSize, 0},
		{"truncated", `{"type":"text","text":"partial"}`, errPiProtocol, 0},
		{"safe class", `{"type":"error","class":"rounds"}`, errAssistantRounds, 0},
		{"unknown class", `{"type":"error","class":"private-error-body"}`, errPiProtocol, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w bytes.Buffer
			n := 0
			err := assistantPiExchange(context.Background(), &w, strings.NewReader(tc.frames+"\n"), piTestRun(), func(string, json.RawMessage) (any, error) { n++; return true, nil }, nil)
			if !errors.Is(err, tc.want) || n != tc.calls {
				t.Fatalf("calls=%d err=%v", n, err)
			}
		})
	}
}

func TestAssistantPiCrashAfterDone(t *testing.T) {
	node, entry, dataDir := piTestNode(t, `process.stdin.once("data",()=>{process.stderr.write("private crash details");process.stdout.write('{"type":"done"}\n',()=>process.exit(12));});`)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := executeAssistantPi(ctx, node, entry, dataDir, piTestRun(), nil, nil); !errors.Is(err, errPiUnavailable) {
		t.Fatalf("unexpected exit classification: %v", err)
	}
}

func TestAssistantPiDuplicateCall(t *testing.T) {
	run := piTestRun()
	run.MaxToolCalls = 2
	frame := "{\"type\":\"tool\",\"id\":\"one\",\"name\":\"read\",\"args\":{}}\n"
	calls := 0
	err := assistantPiExchange(context.Background(), &bytes.Buffer{}, strings.NewReader(frame+frame), run, func(string, json.RawMessage) (any, error) { calls++; return nil, nil }, nil)
	if !errors.Is(err, errAssistantCall) || calls != 1 {
		t.Fatalf("callbacks=%d err=%v", calls, err)
	}
}

func TestAssistantPiRecoverableToolFailures(t *testing.T) {
	const private = "<script>private-layout</script>"
	for _, tc := range []struct {
		name, tool string
		failure    error
		recover    bool
	}{
		{"wrapped layout rejection", "generateSandboxedUi", nil, true},
		{"visual authorization denial", "generateSandboxedUi", ErrAdminForbidden, false},
		{"other tool layout error", "read", errVisualLayout, false},
		{"invalid arguments", "read", invalidToolArgs, false},
		{"denied read", "read", forbiddenTool, false},
		{"missing report", "read", missingToolData, false},
		{"temporarily unavailable", "read", unavailableTool, false},
		{"generic safe fallback", "read", errors.New(private), false},
		{"unoffered tool", "unoffered-private-name", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := piTestRun()
			run.Tools = append(run.Tools, assistantVisualDefinition())
			frames := `{"type":"tool","id":"call1","name":"` + tc.tool + `","args":{"html":"` + private + `"}}
{"type":"text","text":"Fallback"}
{"type":"done"}
`
			var logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer slog.SetDefault(old)
			var wire, browser bytes.Buffer
			failure := tc.failure
			calls := 0
			err := assistantPiExchange(context.Background(), &wire, strings.NewReader(frames), run, func(_ string, args json.RawMessage) (any, error) {
				calls++
				if tc.recover {
					failure = emitAssistantVisual(args, "activity", func(string, map[string]any) { t.Error("invalid layout emitted an activity") })
					if !errors.Is(failure, errVisualLayout) {
						t.Fatal("fixture was not rejected by layout validation")
					}
					failure = fmt.Errorf("%s: %w", private, failure)
				}
				return private, failure
			}, func(delta string) { browser.WriteString(delta) })
			wantCalls := 1
			if tc.tool == "unoffered-private-name" {
				wantCalls = 0
			}
			if calls != wantCalls || strings.Contains(wire.String(), private) || strings.Contains(wire.String(), "unoffered-private-name") || strings.Contains(browser.String(), private) {
				t.Fatal("unexpected callback count or private HTML in output")
			}
			lines := strings.Split(strings.TrimSuffix(wire.String(), "\n"), "\n")
			if err != nil || browser.String() != "Fallback" || len(lines) != 2 {
				t.Fatalf("failed to continue: %v", err)
			}
			var result map[string]json.RawMessage
			if json.Unmarshal([]byte(lines[1]), &result) != nil || len(result) != 3 || string(result["type"]) != `"result"` || string(result["id"]) != `"call1"` {
				t.Fatal("incorrect result envelope")
			}
			var detail map[string]string
			if json.Unmarshal(result["error"], &detail) != nil || len(detail) != 2 || detail["class"] == "" || detail["message"] == "" {
				t.Fatal("incorrect structured error")
			}
			if wantCalls == 0 {
				if detail["class"] != "forbidden" || strings.Count(logs.String(), "assistant_tool_failed") != 1 || !strings.Contains(logs.String(), `"tool":"unknown"`) || strings.Contains(logs.String(), tc.tool) || strings.Contains(logs.String(), private) {
					t.Fatal("unexpected unoffered tool class")
				}
			} else if want := classifyAssistantToolError(failure); detail["class"] != want.Class || detail["message"] != want.Message || logs.Len() != 0 {
				t.Fatal("unexpected classified error")
			}
		})
	}
}

func TestAssistantPiLocalToolFailures(t *testing.T) {
	for _, tc := range []struct {
		name, args string
		value      any
		want       assistantToolError
		calls      int
	}{
		{"missing arguments", "", nil, invalidToolArgs, 0},
		{"null arguments", `,"args":null`, nil, invalidToolArgs, 0},
		{"non-object arguments", `,"args":["private-value"]`, nil, invalidToolArgs, 0},
		{"unencodable", `,"args":{}`, make(chan int), internalToolError, 1},
		{"oversized result", `,"args":{}`, strings.Repeat("x", assistantModelBytes), internalToolError, 1},
		{"oversized frame", `,"args":{}`, strings.Repeat("x", assistantModelBytes-4), internalToolError, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wire, logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer slog.SetDefault(old)
			calls := 0
			frames := `{"type":"tool","id":"private-id","name":"read"` + tc.args + "}\n" + `{"type":"done"}` + "\n"
			err := assistantPiExchange(context.Background(), &wire, strings.NewReader(frames), piTestRun(), func(string, json.RawMessage) (any, error) { calls++; return tc.value, nil }, nil)
			if err != nil || calls != tc.calls {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			lines := strings.Split(strings.TrimSpace(wire.String()), "\n")
			var result struct {
				Type, ID string
				Error    assistantToolError
				Data     json.RawMessage
			}
			if len(lines) != 2 || json.Unmarshal([]byte(lines[1]), &result) != nil || result.Type != "result" || result.ID != "private-id" || result.Error != tc.want || result.Data != nil {
				t.Fatal("incorrect result")
			}
			if strings.Count(logs.String(), "assistant_tool_failed") != 1 || !strings.Contains(logs.String(), `"tool":"read"`) || strings.Contains(logs.String(), "private-") {
				t.Fatal("incorrect failure log")
			}
		})
	}
}

func TestAssistantPiLocalValidationFrames(t *testing.T) {
	run := piTestRun()
	run.MaxToolCalls = 2
	first := `{"type":"tool_error","id":"a","name":"read","class":"invalid-arguments"}` + "\n"
	second := `{"type":"tool_error","id":"b","name":"private-name","class":"forbidden"}` + "\n"
	tool := `{"type":"tool","id":"c","name":"read","args":{}}` + "\n"
	for _, tc := range []struct {
		name, frames string
		want         error
		warnings     int
	}{
		{"duplicate at cap", first + second + first + `{"type":"done"}`, nil, 2},
		{"shared tool budget", first + second + tool, errAssistantCalls, 2},
		{"reused dispatch id", first + strings.Replace(tool, `"c"`, `"a"`, 1), errAssistantCall, 1},
		{"unexpected class", strings.Replace(first, "invalid-arguments", "private-class", 1), errPiProtocol, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var wire, logs bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			defer slog.SetDefault(old)
			err := assistantPiExchange(context.Background(), &wire, strings.NewReader(tc.frames), run, func(string, json.RawMessage) (any, error) {
				t.Fatal("validation frame reached callback")
				return nil, nil
			}, nil)
			if !errors.Is(err, tc.want) || strings.Count(wire.String(), "\n") != 1 || strings.Count(logs.String(), "assistant_tool_failed") != tc.warnings || strings.Contains(logs.String(), "private-") {
				t.Fatal("unexpected validation frame handling", err)
			}
			if tc.warnings > 0 && (!strings.Contains(logs.String(), `"tool":"read"`) || !strings.Contains(logs.String(), `"class":"invalid-arguments"`)) {
				t.Fatal("missing invalid argument warning")
			}
			if tc.warnings == 2 && (!strings.Contains(logs.String(), `"tool":"unknown"`) || !strings.Contains(logs.String(), `"class":"forbidden"`)) {
				t.Fatal("missing forbidden warning")
			}
		})
	}
}
