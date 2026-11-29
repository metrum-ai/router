// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAssistantRPCProcessRecentHistory(t *testing.T) {
	requireAssistantIntegration(t)
	dir := t.TempDir()
	t.Setenv("DATA_DIR", dir)
	const key = "private-provider-fixture"
	t.Setenv("ASSISTANT_RPC_PROVIDER_KEY", key)
	t.Setenv("NODE_OPTIONS", "--require=/nonexistent-inherited-module")
	history := []assistantMessage{{"user", "Prior question"}, {"assistant", "Earlier answer"}, {"user", "Follow up"}}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("missing parent-side provider authorization")
		}
		var req struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.Messages) < 4 {
			t.Error("native session lost history")
		} else {
			last := req.Messages[len(req.Messages)-3:]
			for i, m := range last {
				if m.Role != history[i].Role || !strings.Contains(string(m.Content), history[i].Content) {
					t.Errorf("incorrect history at %d", i)
				}
			}
			if !strings.Contains(string(req.Messages[0].Content), "Use tool-backed tables and charts for report numbers.") {
				t.Error("missing report instructions")
			}
		}
		files, _ := filepath.Glob(filepath.Join(dir, "rpc-*", "agent", "models.json"))
		if len(files) != 1 {
			t.Error("expected private model configuration")
		} else {
			data, err := os.ReadFile(files[0])
			info, statErr := os.Stat(files[0])
			if err != nil || statErr != nil || info.Mode().Perm() != 0600 || !strings.Contains(string(data), `"apiKey":"$ROUTER_MODEL_TOKEN"`) || strings.Contains(string(data), key) {
				t.Error("unsafe model configuration")
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+`{"id":"fixture","choices":[{"index":0,"delta":{"role":"assistant","content":"Answered"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":1,"total_tokens":11}}`+"\n\ndata: [DONE]\n\n")
	}))
	defer upstream.Close()
	cfg := AssistantConfig{Enabled: true, BaseURL: upstream.URL, APIKeyEnv: "ASSISTANT_RPC_PROVIDER_KEY"}
	var text strings.Builder
	used, err := (&Service{httpClient: upstream.Client()}).runAssistantPi(context.Background(), cfg, history, nil, nil, func(delta string) { text.WriteString(delta) })
	if err != nil || used != 11 || text.String() != "Answered" {
		t.Fatalf("history turn usage=%d err=%v", used, err)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "rpc-*"))
	if len(files) != 0 {
		t.Fatal("run directory survived completion")
	}
}
