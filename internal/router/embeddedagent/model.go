// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package embeddedagent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/cloudwego/eino/adk"
	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// libraryModel translates Eino messages at the existing scoped model boundary.
// Only the router relay holds the upstream credential and meters provider usage.
type libraryModel struct {
	relay  Relay
	cfg    Config
	budget *libraryRunBudget
	tools  []*schema.ToolInfo
}

func (m libraryModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	m.tools = tools
	return &m, nil
}
func (m *libraryModel) Generate(ctx context.Context, msgs []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	stream, err := m.Stream(ctx, msgs, opts...)
	if err != nil {
		return nil, err
	}
	defer stream.Close()
	var parts []*schema.Message
	for {
		part, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		parts = append(parts, part)
	}
	return schema.ConcatMessages(parts)
}

func (m *libraryModel) Stream(ctx context.Context, msgs []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	if m.cfg.API == "anthropic-messages" {
		return m.streamAnthropic(ctx, msgs, opts...)
	}

	bound := model.GetCommonOptions(&model.Options{Tools: m.tools}, opts...).Tools
	final := m.relay.Final() || m.budget.calls >= m.budget.maxCalls
	if final {
		bound = nil
	}
	var path string
	var payload map[string]any
	var decode func(io.Reader, *schema.StreamWriter[*schema.Message]) error
	switch m.cfg.API {
	case "openai-responses":
		path, decode = "/responses", readLibraryResponses
		payload = map[string]any{"model": m.cfg.Model, "stream": true, "store": false, "input": libraryResponsesInput(msgs)}
	case "openai-completions":
		path, decode = "/chat/completions", readLibraryChat
		payload = map[string]any{"model": m.cfg.Model, "stream": true, "messages": libraryChatMessages(msgs)}
	default:
		return nil, ErrConfig
	}
	if len(bound) > 0 {
		tools := make([]map[string]any, 0, len(bound))
		for _, t := range bound {
			p, err := t.ToJSONSchema()
			if err != nil {
				return nil, ErrConfig
			}
			fn := map[string]any{"name": t.Name, "description": t.Desc, "parameters": p, "strict": false}
			if m.cfg.API == "openai-completions" {
				fn = map[string]any{"type": "function", "function": fn}
			} else {
				fn["type"] = "function"
			}
			tools = append(tools, fn)
		}
		payload["tools"] = tools
	}
	res, err := m.request(ctx, path, payload)
	if err != nil {
		return nil, err
	}
	reader, writer := schema.Pipe[*schema.Message](4)
	go func() {
		defer writer.Close()
		defer res.Body.Close()
		err := decode(res.Body, writer)
		if err == errResponsesEOF && len(bound) > 0 && m.cfg.API == "openai-responses" && ctx.Err() == nil && m.relay.FinalPending != nil && m.relay.FinalPending() {
			// The local relay only arms this handoff after charging validated
			// incomplete usage. The original messages contain completed rounds;
			// never replay the interrupted response or any of its calls.
			delete(payload, "tools")
			payload["input"] = append(libraryResponsesInput(msgs), map[string]string{"role": "developer", "content": "Answer directly in one or two sentences using completed reads. Refer to already displayed tables for long lists. Explain any missing information. The interrupted draft is not a completed result."})
			marker := schema.AssistantMessage("\n\nThe previous response was cut short.\n\n", nil)
			marker.Extra = map[string]any{"router_interrupted": true}
			if writer.Send(marker, nil) {
				return
			}
			var last *http.Response
			last, err = m.request(ctx, path, payload)
			if err == nil {
				defer last.Body.Close()
				err = decodeLibraryResponses(last.Body, writer, true)
			}
		}
		if err == errResponsesEOF {
			err = ErrModel
		}
		if err != nil {
			writer.Send(nil, err)
		} else if final {
			writer.Send(schema.AssistantMessage("\n\nThis answer uses the data gathered before the run limit.", nil), nil)
		}
	}()
	return reader, nil
}

func (m *libraryModel) request(ctx context.Context, path string, payload map[string]any) (*http.Response, error) {
	raw, err := json.Marshal(payload)
	if err != nil || len(raw) > assistantModelBytes {
		return nil, ErrSize
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.relay.URL+path, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+m.relay.Token)
	if m.relay.Transport == nil {
		return nil, ErrConfig
	}
	client := http.Client{Transport: m.relay.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, ErrNetwork
	}
	if res.StatusCode != 200 {
		res.Body.Close()
		return nil, ErrModel
	}
	return res, nil
}

func readLibraryResponses(body io.Reader, out *schema.StreamWriter[*schema.Message]) error {
	return decodeLibraryResponses(body, out, false)
}

var errResponsesEOF = errors.New("relay stream ended before response.completed")

func decodeLibraryResponses(body io.Reader, out *schema.StreamWriter[*schema.Message], finalOnly bool) error {
	var calls []schema.ToolCall
	visible := false
	scan := bufio.NewScanner(body)
	scan.Buffer(make([]byte, 4096), assistantModelBytes)
	// Publish native items together. Eino concatenates string metadata across
	// chunks, which would join adjacent reasoning objects into invalid JSON.
	var items []json.RawMessage
	var pendingText strings.Builder
	flushText := func() {
		if pendingText.Len() > 0 {
			item, _ := json.Marshal(map[string]string{"role": "assistant", "content": pendingText.String()})
			items = append(items, item)
			pendingText.Reset()
		}
	}
	for scan.Scan() {
		data, ok := strings.CutPrefix(scan.Text(), "data: ")
		if !ok {
			continue
		}
		var ev struct {
			Type, Delta string
			Item        json.RawMessage
			Response    struct {
				Incomplete struct{ Reason string } `json:"incomplete_details"`
			}
		}
		if json.Unmarshal([]byte(data), &ev) != nil {
			return ErrModel
		}
		var chunk *schema.Message
		switch ev.Type {
		case "response.output_text.delta":
			visible = visible || strings.TrimSpace(ev.Delta) != ""
			pendingText.WriteString(ev.Delta)
			chunk = schema.AssistantMessage(ev.Delta, nil)
		case "response.function_call_arguments.delta", "response.function_call_arguments.done", "response.output_item.added":
			if finalOnly {
				var item struct{ Type string }
				if strings.HasPrefix(ev.Type, "response.function_call_arguments.") || json.Unmarshal(ev.Item, &item) != nil || item.Type == "function_call" {
					return ErrModel
				}
			}
		case "response.output_item.done":
			var item struct {
				Type, Name, Arguments string
				ID                    string `json:"call_id"`
			}
			if json.Unmarshal(ev.Item, &item) != nil {
				return ErrModel
			}
			switch item.Type {
			case "message":
				pendingText.Reset()
				items = append(items, ev.Item)
			case "reasoning":
				flushText()
				items = append(items, ev.Item)
			case "function_call":
				flushText()
				items = append(items, ev.Item)
				if item.ID == "" || item.Name == "" {
					return ErrModel
				}
				if finalOnly {
					return ErrModel
				}
				calls = append(calls, schema.ToolCall{ID: item.ID, Type: "function", Function: schema.FunctionCall{Name: item.Name, Arguments: item.Arguments}})
			}
		case "response.completed":
			flushText()
			if finalOnly && !visible {
				return ErrModel
			}
			if len(items) > 0 && out.Send(&schema.Message{Role: schema.Assistant, ToolCalls: calls, Extra: map[string]any{"router_response_items": items}}, nil) {
				return context.Canceled
			}
			// The local relay terminates the HTTP body after validating usage
			// and settling this round. Wait for its EOF before closing the
			// body or allowing the next model call to start.
			if _, err := io.Copy(io.Discard, body); err != nil {
				return ErrNetwork
			}
			return nil
		case "response.incomplete":
			if ev.Response.Incomplete.Reason == "max_output_tokens" {
				return ErrTokens
			}
			return ErrModel
		}
		if chunk != nil && out.Send(chunk, nil) {
			return context.Canceled
		}
	}
	if scan.Err() != nil {
		return ErrNetwork
	}
	return errResponsesEOF
}

func emitLibraryStream(output *adk.MessageVariant, text func(string), interrupted func()) error {
	defer output.MessageStream.Close()
	for {
		m, err := output.MessageStream.Recv()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if interrupted != nil && m.Extra["router_interrupted"] == true {
			interrupted()
			continue
		}
		if text != nil && m.Role == schema.Assistant && m.Content != "" {
			text(m.Content)
		}
	}
}

func libraryResponsesInput(msgs []*schema.Message) []any {
	input := make([]any, 0, len(msgs))
	for _, msg := range msgs {
		if items, ok := msg.Extra["router_response_items"].([]json.RawMessage); ok && msg.Role == schema.Assistant {
			for _, item := range items {
				input = append(input, item)
			}
			continue
		}
		if msg.Role == schema.Tool {
			input = append(input, map[string]any{"type": "function_call_output", "call_id": msg.ToolCallID, "output": msg.Content})
			continue
		}
		if msg.Content != "" {
			switch msg.Role {
			case schema.System:
				input = append(input, map[string]any{"role": "developer", "content": msg.Content})
			case schema.User:
				input = append(input, map[string]any{"role": "user", "content": []map[string]string{{"type": "input_text", "text": msg.Content}}})
			default:
				input = append(input, map[string]any{"role": msg.Role, "content": msg.Content})
			}
		}
		for _, tc := range msg.ToolCalls {
			input = append(input, map[string]any{"type": "function_call", "call_id": tc.ID, "name": tc.Function.Name, "arguments": tc.Function.Arguments})
		}
	}
	return input
}
