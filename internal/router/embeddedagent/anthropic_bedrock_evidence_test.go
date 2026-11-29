// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package embeddedagent

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cloudwego/eino/schema"
	"github.com/metrum-ai/router/internal/stream"
)

func TestBedrockArchivedMessagesPrefixes(t *testing.T) {
	for _, tc := range []struct {
		file, block string
		calls       int
	}{
		{"messages-stream.txt", "text", 0},
		{"anthropic-tools-stream.json", "tool_use", 1},
	} {
		t.Run(tc.block, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join("../../../docs/evidence/bedrock/2026-10-23", tc.file))
			if err != nil {
				t.Fatal(err)
			}
			payload := string(raw)
			if filepath.Ext(tc.file) == ".json" {
				var capture struct {
					Status   int
					Response string
				}
				if json.Unmarshal(raw, &capture) != nil || capture.Status != 200 {
					t.Fatal("invalid recorded response envelope")
				}
				payload = capture.Response
			}
			reader, writer := schema.Pipe[*schema.Message](8)
			defer reader.Close()
			defer writer.Close()
			var turn anthropicLibraryTurn
			err = stream.VisitBoundedEvents(strings.NewReader(payload), assistantModelBytes, func(data []byte) (bool, error) { return turn.accept(data, writer) })
			if !errors.Is(err, io.ErrUnexpectedEOF) || !turn.started || turn.open || turn.stop != "" || len(turn.blocks) != 1 || turn.blocks[0]["type"] != tc.block || len(turn.calls) != tc.calls {
				t.Fatal("recorded prefix did not terminate after its expected complete block")
			}
		})
	}
}
