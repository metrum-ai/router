// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package embeddedagent

import (
	"fmt"
	"github.com/cloudwego/eino/schema"
	"github.com/metrum-ai/router/internal/stream"
	"strings"
	"testing"
)

const anthropicStart = `{"type":"message_start","message":{"usage":{"input_tokens":11,"cache_read_input_tokens":4,"cache_creation_input_tokens":2,"output_tokens":1}}}`

func anthropicFrames(events ...string) string {
	var b strings.Builder
	for _, e := range events {
		fmt.Fprintf(&b, "data: %s\n\n", e)
	}
	return b.String()
}
func TestLibraryAnthropicRejectsBrokenStreams(t *testing.T) {
	for _, events := range [][]string{
		{anthropicStart},
		{anthropicStart, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"private"}}`, `{"type":"content_block_stop","index":0}`},
		{anthropicStart, `{"type":"message_delta","delta":{"stop_reason":"max_tokens"}}`, `{"type":"message_stop"}`},
		{anthropicStart, `{"type":"content_block_stop","index":12}`},
	} {
		r, w := schema.Pipe[*schema.Message](4)
		var turn anthropicLibraryTurn
		err := stream.VisitBoundedEvents(strings.NewReader(anthropicFrames(events...)), assistantModelBytes, func(data []byte) (bool, error) { return turn.accept(data, w) })
		w.Close()
		r.Close()
		if err == nil {
			t.Fatal("accepted broken stream")
		}
	}
}
