// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
)

func TestLibraryResponsesOrderedReasoningReplay(t *testing.T) {
	items := []string{
		`{"type":"reasoning","encrypted_content":"opaque-A","summary":[]}`,
		`{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Checking.","annotations":[]}]}`,
		`{"type":"function_call","call_id":"one","name":"lookup","arguments":"{}"}`,
		`{"type":"reasoning","encrypted_content":"opaque-B","summary":[]}`,
		`{"type":"function_call","call_id":"two","name":"lookup","arguments":"{}"}`,
	}
	var frames strings.Builder
	for i, item := range items {
		if i == 1 {
			frames.WriteString("data: {\"type\":\"response.output_text.delta\",\"delta\":\"Checking.\"}\n\n")
		}
		fmt.Fprintf(&frames, "data: {\"type\":\"response.output_item.done\",\"item\":%s}\n\n", item)
	}
	frames.WriteString("data: {\"type\":\"response.completed\"}\n\n")
	r, w := schema.Pipe[*schema.Message](16)
	defer r.Close()
	if err := readLibraryResponses(strings.NewReader(frames.String()), w); err != nil {
		t.Fatal(err)
	}
	w.Close()
	var parts []*schema.Message
	for range 16 {
		p, err := r.Recv()
		if err != nil {
			break
		}
		parts = append(parts, p)
	}
	msg, err := schema.ConcatMessages(parts)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Content != "Checking." || len(msg.ToolCalls) != 2 {
		t.Fatal("visible output or tool calls changed")
	}
	input, err := json.Marshal(libraryResponsesInput([]*schema.Message{msg}))
	if err != nil {
		t.Fatal(err)
	}
	payload := map[string]json.RawMessage{"input": input}
	if !prepareAssistantResponses(payload, "medium") {
		t.Fatal("scoped relay rejected replay")
	}
	var got, want []map[string]any
	if err := json.Unmarshal(payload["input"], &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte("["+strings.Join(items, ",")+"]"), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("reasoning, phase or call order changed")
	}
}
