// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package embeddedagent

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"
)

type libraryTool struct {
	info   *schema.ToolInfo
	call   func(string, json.RawMessage) string
	budget *libraryRunBudget
}
type libraryRunBudget struct{ calls, maxCalls int }

func (t libraryTool) Info(context.Context) (*schema.ToolInfo, error) { return t.info, nil }
func (t libraryTool) InvokableRun(ctx context.Context, args string, _ ...tool.Option) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if t.budget.calls >= t.budget.maxCalls {
		return `{"error":{"class":"tool-calls","message":"The run reached its tool call limit."}}`, nil
	}
	t.budget.calls++
	return t.call(t.info.Name, json.RawMessage(args)), nil
}

// Run delegates the complete turn to Eino. The router supplies only a run-scoped relay and projected tool executor.
func Run(ctx context.Context, cfg Config, relay Relay, history []Message, defs []map[string]any, call func(string, json.RawMessage) string, onText func(string)) (int, error) {
	budget := &libraryRunBudget{maxCalls: cfg.MaxToolCalls}
	m := &libraryModel{relay: relay, cfg: cfg, budget: budget}
	var tools []tool.BaseTool
	for _, def := range defs {
		fn, ok := def["function"].(map[string]any)
		if !ok {
			return 0, ErrConfig
		}
		name, _ := fn["name"].(string)
		description, _ := fn["description"].(string)
		if name == "" || call == nil {
			return 0, ErrConfig
		}
		var params jsonschema.Schema
		raw, err := json.Marshal(fn["parameters"])
		if err != nil || json.Unmarshal(raw, &params) != nil {
			return 0, ErrConfig
		}
		tools = append(tools, libraryTool{&schema.ToolInfo{Name: name, Desc: description, ParamsOneOf: schema.NewParamsOneOfByJSONSchema(&params)}, call, budget})
	}
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{Name: "router", Model: m, MaxIterations: cfg.MaxRounds + 1, ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: tools, ExecuteSequentially: true, UnknownToolsHandler: func(context.Context, string, string) (string, error) {
		return `{"error":{"class":"forbidden","message":"Tool unavailable to this session."}}`, nil
	}}}})
	if err != nil {
		return 0, ErrConfig
	}
	msgs := []*schema.Message{schema.SystemMessage(cfg.Instruction)}
	for _, h := range history {
		msgs = append(msgs, &schema.Message{Role: schema.RoleType(h.Role), Content: h.Content})
	}
	runner := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent, EnableStreaming: true, CheckPointStore: cfg.CheckpointStore})
	var opts []adk.AgentRunOption
	if cfg.CheckpointStore != nil {
		opts = append(opts, adk.WithCheckPointID(cfg.CheckpointID))
	}
	events := runner.Run(ctx, msgs, opts...)
	for {
		ev, ok := events.Next()
		if !ok {
			break
		}
		if ev.Err != nil {
			if ctx.Err() != nil {
				return relay.Usage(), ctx.Err()
			}
			if failure := relay.Failure(); failure != nil {
				return relay.Usage(), failure
			}
			if errors.Is(ev.Err, ErrTokens) {
				return relay.Usage(), ErrTokens
			}
			return relay.Usage(), ErrModel
		}
		if ev.Output == nil || ev.Output.MessageOutput == nil {
			continue
		}
		out := ev.Output.MessageOutput
		if out.IsStreaming {
			if err := emitLibraryStream(out, onText, cfg.Interrupted); err != nil {
				return relay.Usage(), err
			}
		}
	}
	return relay.Usage(), ctx.Err()
}
