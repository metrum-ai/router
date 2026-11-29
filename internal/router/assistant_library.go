// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"io/fs"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/compose"
	"github.com/cloudwego/eino/schema"
	"github.com/eino-contrib/jsonschema"
	assets "github.com/metrum-ai/router/agent"
)

type libraryTool struct {
	info   *schema.ToolInfo
	call   func(string, json.RawMessage) (any, error)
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
	var value any
	var err error
	if !json.Valid([]byte(args)) || !strings.HasPrefix(strings.TrimSpace(args), "{") {
		err = invalidToolArgs
	} else {
		value, err = t.call(t.info.Name, json.RawMessage(args))
	}
	if err != nil {
		value = map[string]any{"error": classifyAssistantToolError(err)}
	} else {
		value = map[string]any{"data": value}
	}
	raw, err := json.Marshal(value)
	if err != nil || len(raw) > assistantModelBytes {
		return `{"error":{"class":"internal","message":"The result exceeded the supported size."}}`, nil
	}
	safe, err := assistantFilterText(string(raw))
	if err != nil || !json.Valid([]byte(safe)) {
		return `{"error":{"class":"internal","message":"The result could not be projected."}}`, nil
	}
	return safe, nil
}

func (s *Service) runEmbeddedAssistant(ctx context.Context, cfg AssistantConfig, history []assistantMessage, defs []map[string]any, call func(string, json.RawMessage) (any, error), onText func(string)) (used int, runErr error) {
	cfg.defaults()
	relay, err := s.newAssistantRelay(ctx, cfg)
	if err != nil {
		return 0, err
	}
	// A decoder can see EOF when the relay rejects a terminal event. Join the
	// active request before reading the settled usage and safe failure class.
	defer func() {
		relay.Close()
		used = relay.Usage()
		if ctx.Err() != nil {
			runErr = ctx.Err()
		} else if err := relay.Failure(); err != nil {
			runErr = err
		}
	}()
	budget := &libraryRunBudget{maxCalls: cfg.MaxToolCalls}
	m := &libraryModel{relay: relay, cfg: cfg, budget: budget}
	var tools []tool.BaseTool
	for _, def := range defs {
		fn, ok := def["function"].(map[string]any)
		if !ok {
			return 0, errAssistantConfig
		}
		name, _ := fn["name"].(string)
		description, _ := fn["description"].(string)
		if name == "" || call == nil {
			return 0, errAssistantConfig
		}
		var params jsonschema.Schema
		raw, err := json.Marshal(fn["parameters"])
		if err != nil || json.Unmarshal(raw, &params) != nil {
			return 0, errAssistantConfig
		}
		tools = append(tools, libraryTool{&schema.ToolInfo{Name: name, Desc: description, ParamsOneOf: schema.NewParamsOneOfByJSONSchema(&params)}, call, budget})
	}
	var instruction strings.Builder
	instruction.WriteString(assistantRPCPrompt)
	paths, err := fs.Glob(assets.Skills, "skills/*/SKILL.md")
	if err != nil {
		return 0, errAssistantConfig
	}
	for _, path := range paths {
		b, err := assets.Skills.ReadFile(path)
		if err != nil {
			return 0, errAssistantConfig
		}
		instruction.WriteString("\n\n")
		instruction.Write(b)
	}
	agent, err := adk.NewChatModelAgent(ctx, &adk.ChatModelAgentConfig{Name: "router", Model: m, MaxIterations: cfg.MaxRounds + 1, ToolsConfig: adk.ToolsConfig{ToolsNodeConfig: compose.ToolsNodeConfig{Tools: tools, ExecuteSequentially: true, UnknownToolsHandler: func(context.Context, string, string) (string, error) {
		return `{"error":{"class":"forbidden","message":"Tool unavailable to this session."}}`, nil
	}}}})
	if err != nil {
		return 0, errAssistantConfig
	}
	msgs := []*schema.Message{schema.SystemMessage(instruction.String())}
	for _, h := range history {
		msgs = append(msgs, &schema.Message{Role: schema.RoleType(h.Role), Content: h.Content})
	}
	events := adk.NewRunner(ctx, adk.RunnerConfig{Agent: agent, EnableStreaming: true}).Run(ctx, msgs)
	for {
		ev, ok := events.Next()
		if !ok {
			break
		}
		if ev.Err != nil {
			return 0, errAssistantModel
		}
		if ev.Output == nil || ev.Output.MessageOutput == nil {
			continue
		}
		out := ev.Output.MessageOutput
		if out.IsStreaming {
			if err := emitLibraryStream(out, onText); err != nil {
				return 0, err
			}
		}
	}
	return 0, nil
}
