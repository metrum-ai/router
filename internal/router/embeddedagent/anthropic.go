// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package embeddedagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/metrum-ai/router/internal/stream"
	"net/http"
	"strings"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// One completed native turn. Eino concatenates stream chunks before the next
// model call. Storing the ordered blocks once avoids splitting signed context
// from its tool call or putting hidden reasoning in visible assistant text.
const anthropicTurn = "router_anthropic_blocks"

func (m *libraryModel) streamAnthropic(ctx context.Context, msgs []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	final := m.relay.Final() || m.budget.calls >= m.budget.maxCalls
	options := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...)
	tools := options.Tools
	if final {
		tools = nil
	}
	raw, err := anthropicLibraryRequest(m.cfg, msgs, tools, options.MaxTokens)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", m.relay.URL+"/messages", bytes.NewReader(raw))
	if err != nil {
		return nil, ErrConfig
	}
	req.Header.Set("Authorization", "Bearer "+m.relay.Token)
	req.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrNetwork
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, ErrModel
	}
	r, w := schema.Pipe[*schema.Message](4)
	go func() {
		defer w.Close()
		defer resp.Body.Close()
		var turn anthropicLibraryTurn
		err := stream.VisitBoundedEvents(resp.Body, assistantModelBytes, func(data []byte) (bool, error) { return turn.accept(data, w) })
		if err != nil {
			if errors.Is(err, stream.ErrLimit) || errors.Is(err, stream.ErrFrameTooLarge) {
				err = ErrSize
			}
			if ctx.Err() != nil {
				err = ctx.Err()
			}
			w.Send(nil, err)
		} else if final {
			w.Send(schema.AssistantMessage("\n\nThis answer uses the data gathered before the run limit.", nil), nil)
		}
	}()
	return r, nil
}

func anthropicLibraryRequest(cfg Config, msgs []*schema.Message, tools []*schema.ToolInfo, maxTokens *int) ([]byte, error) {
	var system []string
	var turns []map[string]any
	for _, msg := range msgs {
		var blocks []map[string]any
		role := string(msg.Role)
		switch msg.Role {
		case schema.System:
			system = append(system, msg.Content)
			continue
		case schema.Tool:
			role = "user"
			blocks = append(blocks, map[string]any{"type": "tool_result", "tool_use_id": msg.ToolCallID, "content": msg.Content})
		case schema.User, schema.Assistant:
			if replay, ok := msg.Extra[anthropicTurn].(string); ok && msg.Role == schema.Assistant {
				decoder := json.NewDecoder(strings.NewReader(replay))
				decoder.UseNumber()
				if decoder.Decode(&blocks) != nil {
					return nil, ErrModel
				}
			} else {
				if msg.Content != "" {
					blocks = append(blocks, map[string]any{"type": "text", "text": msg.Content})
				}
				for _, tc := range msg.ToolCalls {
					var input json.RawMessage = json.RawMessage(tc.Function.Arguments)
					if !json.Valid(input) {
						return nil, ErrModel
					}
					blocks = append(blocks, map[string]any{"type": "tool_use", "id": tc.ID, "name": tc.Function.Name, "input": input})
				}
			}
		default:
			return nil, ErrModel
		}
		if len(blocks) == 0 {
			continue
		}
		if n := len(turns); n > 0 && turns[n-1]["role"] == role {
			prev := turns[n-1]
			prev["content"] = append(prev["content"].([]map[string]any), blocks...)
		} else {
			turns = append(turns, map[string]any{"role": role, "content": blocks})
		}
	}
	body := map[string]any{"messages": turns, "thinking": map[string]string{"type": "adaptive"}, "output_config": map[string]string{"effort": cfg.ReasoningEffort}}
	if len(system) > 0 {
		body["system"] = strings.Join(system, "\n\n")
	}
	if len(tools) > 0 {
		defs := make([]map[string]any, 0, len(tools))
		for _, t := range tools {
			p, err := t.ToJSONSchema()
			if err != nil {
				return nil, ErrConfig
			}
			defs = append(defs, map[string]any{"name": t.Name, "description": t.Desc, "input_schema": p})
		}
		body["tools"] = defs
	}
	raw, err := cfg.EncodeAnthropic(body)
	if err != nil {
		return nil, ErrModel
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(raw, &p) != nil {
		return nil, ErrModel
	}
	p["stream"] = json.RawMessage("true")
	if maxTokens != nil {
		p["max_tokens"], _ = json.Marshal(*maxTokens)
	} else {
		delete(p, "max_tokens")
	} // The relay also enforces the remaining run budget.
	raw, err = json.Marshal(p)
	if err != nil || len(raw) > assistantModelBytes {
		return nil, ErrSize
	}
	return raw, nil
}

type anthropicLibraryTurn struct {
	blocks    []map[string]any
	open      bool
	fragments strings.Builder
	signature strings.Builder
	calls     []schema.ToolCall
	started   bool
	stop      string
}

func (t *anthropicLibraryTurn) accept(data []byte, out *schema.StreamWriter[*schema.Message]) (bool, error) {
	var e struct {
		Type  string
		Index *int
		Block map[string]any `json:"content_block"`
		Delta struct {
			Type, Text, Thinking, Signature string
			PartialJSON                     string `json:"partial_json"`
			StopReason                      string `json:"stop_reason"`
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&e) != nil {
		return false, ErrModel
	}
	send := func(m *schema.Message) error {
		if out.Send(m, nil) {
			return context.Canceled
		}
		return nil
	}
	if e.Type == "ping" {
		return false, nil
	}
	if e.Type == "message_start" {
		if t.started {
			return false, ErrModel
		}
		t.started = true
		return false, nil
	}
	if !t.started {
		return false, ErrModel
	}
	switch e.Type {
	case "content_block_start":
		if t.stop != "" || t.open || e.Index == nil || *e.Index != len(t.blocks) {
			return false, ErrModel
		}
		b := e.Block
		switch b["type"] {
		case "thinking":
			t.fragments.WriteString(stringValue(b["thinking"]))
			t.signature.WriteString(stringValue(b["signature"]))
		case "text":
			s := stringValue(b["text"])
			t.fragments.WriteString(s)
			if s != "" {
				if err := send(schema.AssistantMessage(s, nil)); err != nil {
					return false, err
				}
			}
		case "redacted_thinking":
			if stringValue(b["data"]) == "" {
				return false, ErrModel
			}
		case "tool_use":
			if stringValue(b["id"]) == "" || stringValue(b["name"]) == "" {
				return false, ErrModel
			}
		default:
			return false, ErrModel
		}
		t.blocks = append(t.blocks, b)
		t.open = true
	case "content_block_delta", "content_block_stop":
		if !t.open || e.Index == nil || *e.Index != len(t.blocks)-1 {
			return false, ErrModel
		}
		b := t.blocks[*e.Index]
		if e.Type == "content_block_delta" {
			switch {
			case b["type"] == "text" && e.Delta.Type == "text_delta":
				s := e.Delta.Text
				t.fragments.WriteString(s)
				return false, send(schema.AssistantMessage(s, nil))
			case b["type"] == "thinking" && e.Delta.Type == "thinking_delta":
				t.fragments.WriteString(e.Delta.Thinking)
			case b["type"] == "thinking" && e.Delta.Type == "signature_delta":
				t.signature.WriteString(e.Delta.Signature)
			case b["type"] == "tool_use" && e.Delta.Type == "input_json_delta":
				t.fragments.WriteString(e.Delta.PartialJSON)
			default:
				return false, ErrModel
			}
			break
		}
		switch b["type"] {
		case "thinking":
			if t.signature.Len() == 0 {
				return false, ErrModel
			}
			b["thinking"] = t.fragments.String()
			b["signature"] = t.signature.String()
		case "text":
			b["text"] = t.fragments.String()
		case "tool_use":
			raw, err := json.Marshal(b["input"])
			if t.fragments.Len() > 0 {
				raw = []byte(t.fragments.String())
			}
			if err != nil || !json.Valid(raw) || !strings.HasPrefix(strings.TrimSpace(string(raw)), "{") {
				return false, ErrModel
			}
			b["input"] = json.RawMessage(raw)
			id := stringValue(b["id"])
			for _, call := range t.calls {
				if call.ID == id {
					return false, ErrModel
				}
			}
			t.calls = append(t.calls, schema.ToolCall{ID: id, Type: "function", Function: schema.FunctionCall{Name: stringValue(b["name"]), Arguments: string(raw)}})
		}
		t.fragments.Reset()
		t.signature.Reset()
		t.open = false
	case "message_delta":
		if t.open {
			return false, ErrModel
		}
		t.stop = e.Delta.StopReason
	case "message_stop":
		if t.open {
			return false, ErrModel
		}
		switch t.stop {
		case "max_tokens":
			return false, ErrTokens
		case "tool_use":
			if len(t.calls) == 0 {
				return false, ErrModel
			}
		case "end_turn", "stop_sequence":
			if len(t.calls) > 0 {
				return false, ErrModel
			}
		default:
			return false, ErrModel
		}
		raw, err := json.Marshal(t.blocks)
		if err != nil {
			return false, ErrModel
		}
		m := schema.AssistantMessage("", t.calls)
		m.Extra = map[string]any{anthropicTurn: string(raw)}
		return true, send(m)
	default:
		return false, ErrModel
	}
	return false, nil
}

func stringValue(v any) string { s, _ := v.(string); return s }
