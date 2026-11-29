// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package embeddedagent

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
		`{"type":"reasoning","id":"rs_a","encrypted_content":"opaque-A","summary":[]}`,
		`{"type":"message","id":"msg_a","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"Checking.","annotations":[]}]}`,
		`{"type":"function_call","id":"fc_a","call_id":"one","name":"lookup","arguments":"{}"}`,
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
	input, err := json.Marshal(libraryResponsesInput([]*schema.Message{schema.SystemMessage("Trusted"), schema.UserMessage("Question"), msg}))
	if err != nil {
		t.Fatal(err)
	}
	var got, want []map[string]any
	if err := json.Unmarshal(input, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(`[{"role":"developer","content":"Trusted"},{"role":"user","content":[{"type":"input_text","text":"Question"}]},`+strings.Join(items, ",")+"]"), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("reasoning, phase or call order changed")
	}
}
