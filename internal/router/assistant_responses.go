// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
)

// Only inline text, stateless reasoning replay and local function calls can cross
// the run relay. Reconstruct the upstream request so new Pi or provider fields
// cannot opt into remote state, hosted tools, or external input resources.
func prepareAssistantResponses(p map[string]json.RawMessage, effort string) bool {
	for _, k := range []string{"previous_response_id", "conversation", "prompt", "background", "tool_choice"} {
		if _, ok := p[k]; ok {
			return false
		}
	}
	if store, ok := p["store"]; ok && string(store) != "false" {
		return false
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(p["input"], &items) != nil || len(items) == 0 {
		return false
	}
	for _, item := range items {
		var kind string
		if t, ok := item["type"]; ok && json.Unmarshal(t, &kind) != nil {
			return false
		}
		switch kind {
		case "", "message":
			if !assistantInlineText(item, "content") {
				return false
			}
			if kind == "message" && string(item["role"]) == `"assistant"` {
				keepAssistantFields(item, "type", "id", "role", "content", "phase")
			} else {
				keepAssistantFields(item, "type", "role", "content", "phase")
			}
		case "reasoning":
			var encrypted string
			if json.Unmarshal(item["encrypted_content"], &encrypted) != nil || encrypted == "" {
				return false
			}
			keepAssistantFields(item, "type", "id", "encrypted_content", "summary")
		case "function_call":
			for _, field := range []string{"name", "call_id", "arguments"} {
				var value string
				if json.Unmarshal(item[field], &value) != nil || value == "" {
					return false
				}
			}
			keepAssistantFields(item, "type", "id", "name", "call_id", "arguments")
		case "function_call_output":
			if !assistantInlineText(item, "output") {
				return false
			}
			keepAssistantFields(item, "type", "call_id", "output")
		default:
			return false
		}
	}
	if raw, ok := p["tools"]; ok {
		var tools []map[string]json.RawMessage
		if json.Unmarshal(raw, &tools) != nil {
			return false
		}
		for _, t := range tools {
			var kind string
			if json.Unmarshal(t["type"], &kind) != nil || kind != "function" {
				return false
			}
			keepAssistantFields(t, "type", "name", "description", "parameters", "strict")
		}
		p["tools"], _ = json.Marshal(tools)
		if len(tools) == 0 {
			delete(p, "tools")
		}
	}
	keepAssistantFields(p, "input", "model", "tools", "stream", "max_output_tokens")
	p["input"], _ = json.Marshal(items)
	p["store"] = json.RawMessage("false")
	p["reasoning"], _ = json.Marshal(map[string]string{"effort": effort})
	p["include"] = json.RawMessage(`["reasoning.encrypted_content"]`)
	return true
}

func keepAssistantFields(fields map[string]json.RawMessage, keys ...string) {
	for k := range fields {
		if !slices.Contains(keys, k) {
			delete(fields, k)
		}
	}
}
func assistantInlineText(item map[string]json.RawMessage, field string) bool {
	raw := item[field]
	if len(raw) > 0 && raw[0] == '"' {
		return true
	}
	var parts []map[string]json.RawMessage
	if json.Unmarshal(raw, &parts) != nil || len(parts) == 0 {
		return false
	}
	for _, part := range parts {
		var kind string
		if json.Unmarshal(part["type"], &kind) != nil || (kind != "input_text" && kind != "output_text") || len(part["text"]) == 0 || part["text"][0] != '"' {
			return false
		}
		keepAssistantFields(part, "type", "text")
		if kind == "output_text" {
			part["annotations"] = json.RawMessage("[]")
		}
	}
	item[field], _ = json.Marshal(parts)
	return true
}

var errResponsesOutputLimit = errors.New("provider reported max_output_tokens")

// Validate each complete SSE event before exposing it to Pi. Output usage
// already includes reasoning tokens. A truncated stream consumes its reservation.
func streamAssistantResponses(w http.ResponseWriter, body io.Reader, cap int) (int, int, error) {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), assistantModelBytes)
	size := 0
	var event string
	var data bytes.Buffer
	for scanner.Scan() {
		line := scanner.Text()
		size += len(line) + 1
		if size > 4*assistantModelBytes {
			return cap, cap, errAssistantLimit
		}
		if line != "" {
			if value, ok := strings.CutPrefix(line, "data:"); ok {
				if data.Len() > 0 {
					data.WriteByte('\n')
				}
				data.WriteString(strings.TrimPrefix(value, " "))
			}
			if value, ok := strings.CutPrefix(line, "event:"); ok {
				event = strings.TrimSpace(value)
			}
			continue
		}
		if data.Len() == 0 {
			event = ""
			continue
		}
		// Parse usage only from the terminal Responses event.
		var header struct {
			Type     string
			Response struct {
				IncompleteDetails struct{ Reason string } `json:"incomplete_details"`
				Usage             *struct {
					Input   *int `json:"input_tokens"`
					Output  *int `json:"output_tokens"`
					Total   *int `json:"total_tokens"`
					Details struct {
						Reasoning int `json:"reasoning_tokens"`
					} `json:"output_tokens_details"`
				} `json:"usage"`
			}
		}
		if json.Unmarshal(data.Bytes(), &header) != nil || !strings.HasPrefix(header.Type, "response.") && header.Type != "error" || strings.ContainsAny(header.Type, "\r\n") || (event != "" && event != header.Type) {
			return cap, cap, errAssistantModel
		}
		total, output := 0, 0
		switch header.Type {
		case "response.failed", "error":
			return cap, cap, errAssistantModel
		case "response.completed", "response.incomplete":
			u := header.Response.Usage
			if u == nil || u.Input == nil || u.Output == nil || u.Total == nil || *u.Input < 0 || *u.Output < 0 || *u.Output > cap || *u.Total <= 0 || *u.Total > assistantModelBytes*2 || *u.Total-*u.Output != *u.Input || u.Details.Reasoning < 0 || u.Details.Reasoning > *u.Output {
				return cap, cap, errAssistantModel
			}
			total, output = *u.Total, *u.Output
			if header.Type == "response.incomplete" {
				if header.Response.IncompleteDetails.Reason == "max_output_tokens" {
					return total, output, errResponsesOutputLimit
				}
				return total, output, errAssistantLimit
			}
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, data.Bytes()); err != nil {
			return cap, cap, errAssistantModel
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", header.Type, compact.Bytes()); err != nil {
			return cap, cap, errAssistantNetwork
		}
		if err := http.NewResponseController(w).Flush(); err != nil {
			return cap, cap, errAssistantNetwork
		}
		if total > 0 {
			return total, output, nil
		}
		event = ""
		data.Reset()
	}
	return cap, cap, errAssistantModel
}
