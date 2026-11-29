// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package embeddedagent

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"

	"github.com/cloudwego/eino/schema"
)

func libraryChatMessages(msgs []*schema.Message) []map[string]any {
	result := make([]map[string]any, 0, len(msgs))
	for _, msg := range msgs {
		row := map[string]any{"role": msg.Role, "content": msg.Content}
		if msg.Role == schema.Tool {
			row["tool_call_id"] = msg.ToolCallID
		}
		if len(msg.ToolCalls) > 0 {
			calls := make([]map[string]any, 0, len(msg.ToolCalls))
			for _, c := range msg.ToolCalls {
				calls = append(calls, map[string]any{"id": c.ID, "type": "function", "function": map[string]string{"name": c.Function.Name, "arguments": c.Function.Arguments}})
			}
			row["tool_calls"] = calls
		}
		if details, ok := msg.Extra["router_reasoning_details"].(string); ok {
			row["reasoning_details"] = json.RawMessage(details)
		}
		result = append(result, row)
	}
	return result
}

func readLibraryChat(body io.Reader, out *schema.StreamWriter[*schema.Message]) error {
	scan := bufio.NewScanner(body)
	scan.Buffer(make([]byte, 4096), assistantModelBytes)
	var reasoning []json.RawMessage
	var lengthStop bool
	for scan.Scan() {
		data, ok := strings.CutPrefix(scan.Text(), "data:")
		if !ok {
			continue
		}
		data = strings.TrimSpace(data)
		if data == "[DONE]" {
			if lengthStop {
				return ErrTokens
			}
			if len(reasoning) > 0 {
				raw, err := json.Marshal(reasoning)
				if err != nil {
					return ErrModel
				}
				if out.Send(&schema.Message{Role: schema.Assistant, Extra: map[string]any{"router_reasoning_details": string(raw)}}, nil) {
					return context.Canceled
				}
			}
			return nil
		}
		var event struct {
			Choices []struct {
				Index int
				Delta struct {
					Content   string
					Tools     []schema.ToolCall `json:"tool_calls"`
					Reasoning []json.RawMessage `json:"reasoning_details"`
				}
				Finish string `json:"finish_reason"`
			}
			Error json.RawMessage
		}
		if json.Unmarshal([]byte(data), &event) != nil || len(event.Error) > 0 {
			return ErrModel
		}
		for _, c := range event.Choices {
			if c.Index != 0 {
				return ErrModel
			}
			if lengthStop {
				return ErrModel
			}
			if c.Finish == "length" {
				lengthStop = true
				// A length stop can accompany the final text delta or an
				// incomplete tool call. Never dispatch a cut-off call.
				if c.Delta.Content != "" && out.Send(schema.AssistantMessage(c.Delta.Content, nil), nil) {
					return context.Canceled
				}
				continue
			}
			reasoning = append(reasoning, c.Delta.Reasoning...)
			if c.Delta.Content != "" || len(c.Delta.Tools) > 0 {
				if out.Send(schema.AssistantMessage(c.Delta.Content, c.Delta.Tools), nil) {
					return context.Canceled
				}
			}
		}
	}
	return ErrModel
}
