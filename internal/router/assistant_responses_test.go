// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestAssistantResponsesLiveEmbedded(t *testing.T) {
	if os.Getenv("ROUTER_TEST_LIVE_EMBEDDED_RESPONSES") != "1" {
		t.Skip("opt-in official OpenAI API test")
	}
	if os.Getenv("OPENAI_API_KEY") == "" {
		t.Fatal("OPENAI_API_KEY required")
	}
	requests, calls := 0, 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.openai.com/v1/responses" || r.Header.Get("Authorization") != "Bearer "+os.Getenv("OPENAI_API_KEY") {
			t.Error("unexpected live route or authentication")
			return nil, errAssistantConfig
		}
		data, err := io.ReadAll(r.Body)
		r.Body.Close()
		if err != nil {
			return nil, err
		}
		var p struct {
			Store     *bool
			Reasoning struct{ Effort string }
			Model     string
			Tools     []struct{ Type string }
		}
		if json.Unmarshal(data, &p) != nil || p.Store == nil || *p.Store || p.Model != "gpt-6-luna" || p.Reasoning.Effort != "medium" {
			t.Error("unexpected model request policy")
			return nil, errAssistantConfig
		}
		for _, tool := range p.Tools {
			if tool.Type != "function" {
				t.Error("unexpected hosted tool")
				return nil, errAssistantConfig
			}
		}
		requests++
		r.Body = io.NopCloser(bytes.NewReader(data))
		return http.DefaultTransport.RoundTrip(r)
	})}
	s := Service{httpClient: client}
	cfg := AssistantConfig{Enabled: true, Timeout: "90s", MaxTokens: 2048}
	reply, usage, err := s.runAssistantModelWithReads(t.Context(), cfg, []assistantMessage{{Role: "user", Content: "Call getFixtureCount once and answer with the count returned by the tool."}}, []any{map[string]any{"type": "function", "function": map[string]any{"name": "getFixtureCount", "description": "Read the synthetic fixture count.", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}}, func(name, args string) (string, error) {
		calls++
		if name != "getFixtureCount" {
			t.Fatal("unexpected tool")
		}
		return `{"count":7319}`, nil
	}, nil)
	if err != nil || requests < 2 || calls != 1 || usage <= 0 || !strings.Contains(reply, "7319") {
		t.Fatalf("gate error=%v upstream_requests=%d calls=%d tokens=%d", err, requests, calls, usage)
	}
	t.Logf("official Responses requests=%d tool_calls=%d usage_tokens=%d", requests, calls, usage)
}

func TestAssistantResponsesRequestBoundary(t *testing.T) {
	for _, fragment := range []string{`"previous_response_id":"resp_other"`, `"conversation":"conv_other"`, `"store":true`, `"tools":[{"type":"web_search"}]`, `"tools":[{"type":"mcp"}]`, `"input":[{"type":"item_reference","id":"msg_other"}]`, `"input":[{"role":"user","content":[{"type":"input_file","file_id":"foreign"}]}]`} {
		var p map[string]json.RawMessage
		if err := json.Unmarshal([]byte(`{"input":[{"role":"user","content":"test"}],`+fragment+`}`), &p); err != nil {
			t.Fatal(err)
		}
		if prepareAssistantResponses(p, "medium") {
			t.Errorf("accepted %s", fragment)
		}
	}
}

func TestAssistantResponsesInlineReplayIdentity(t *testing.T) {
	const input = `[{"type":"reasoning","id":"rs_a","encrypted_content":"opaque","summary":[]},{"type":"message","role":"assistant","id":"msg_a","phase":"commentary","content":[{"type":"output_text","text":"Checking.","annotations":[]}]},{"type":"function_call","id":"fc_a","call_id":"call_a","name":"fixture","arguments":"{}"},{"type":"function_call_output","call_id":"call_a","output":"{}"}]`
	p := map[string]json.RawMessage{"input": json.RawMessage(input)}
	if !prepareAssistantResponses(p, "medium") {
		t.Fatal("inline replay rejected")
	}
	var got, want []map[string]any
	if json.Unmarshal(p["input"], &got) != nil || json.Unmarshal([]byte(input), &want) != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("ordered inline replay changed")
	}
}

func TestAssistantResponsesUsage(t *testing.T) {
	for _, tc := range []struct {
		event, usage  string
		total, output int
		err           error
	}{
		{"response.completed", `{"input_tokens":9,"output_tokens":7,"total_tokens":16,"output_tokens_details":{"reasoning_tokens":6}}`, 16, 7, nil},
		{"response.incomplete", `{"input_tokens":9,"output_tokens":8,"total_tokens":17}`, 17, 8, errAssistantLimit},
		{"response.completed", `{"input_tokens":0,"output_tokens":2,"total_tokens":2,"output_tokens_details":{"reasoning_tokens":3}}`, 8, 8, errAssistantModel},
		{"response.completed", `null`, 8, 8, errAssistantModel},
	} {
		data := "data: " + `{"type":"` + tc.event + `","response":{"usage":` + tc.usage + `}}` + "\n\n"
		total, out, err := streamAssistantResponses(httptest.NewRecorder(), strings.NewReader(data), 8)
		if total != tc.total || out != tc.output || err != tc.err {
			t.Errorf("usage %d,%d,%v", total, out, err)
		}
	}
}

func TestAssistantResponsesStreamingBounds(t *testing.T) {
	for _, body := range []string{"data: {broken}\n\n", "data: [DONE]\n\n", "data: {\"type\":\"response.created\"}\n\n", strings.Repeat(": heartbeat\n", 4*assistantModelBytes/12+1)} {
		_, charge, err := streamAssistantResponses(httptest.NewRecorder(), strings.NewReader(body), 8)
		if err == nil || charge != 8 {
			t.Errorf("invalid stream accepted or reservation lost")
		}
	}
}

func TestAssistantResponsesRelayBudget(t *testing.T) {
	caps := []int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer fixture-provider" {
			t.Error("unexpected upstream request")
		}
		var body struct {
			Max       int `json:"max_output_tokens"`
			Reasoning struct{ Effort string }
			Store     *bool
			Input     []struct{ ID string }
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Store == nil || *body.Store || body.Reasoning.Effort != "medium" || len(body.Input) != 1 || body.Input[0].ID != "" {
			t.Error("unexpected forwarded parameters")
		}
		caps = append(caps, body.Max)
		io.WriteString(w, "data: "+`{"type":"response.completed","response":{"usage":{"input_tokens":20,"output_tokens":8,"total_tokens":28,"output_tokens_details":{"reasoning_tokens":7}}}}`+"\n\n")
	}))
	defer upstream.Close()
	t.Setenv("FIXTURE_API_KEY", "fixture-provider")
	relay, err := (&Service{httpClient: upstream.Client()}).startAssistantResponsesRelay(t.Context(), AssistantConfig{Enabled: true, BaseURL: upstream.URL + "/v1", APIKeyEnv: "FIXTURE_API_KEY", MaxTokens: 16, API: "openai-responses"})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	for i, want := range []int{200, 200, 429} {
		body := `{"model":"gpt-6-luna","input":[{"type":"message","role":"user","id":"foreign","content":"test"}],"stream":true,"max_output_tokens":99}`
		if i == 0 {
			body = strings.TrimSuffix(body, "}") + `,"tools":[{"type":"function","name":"fixture","parameters":{"type":"object"}}]}`
		}
		req, err := http.NewRequest("POST", relay.URL+"/responses", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+relay.Token)
		res, err := (&http.Client{Transport: relay.embeddedTransport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("round %d status %d", i, res.StatusCode)
		}
	}
	if len(caps) != 2 || caps[0] != 12 || caps[1] != 8 || relay.Usage() != 56 {
		t.Fatalf("caps %v total usage %d", caps, relay.Usage())
	}
}

func TestEmbeddedResponsesSelection(t *testing.T) {
	for _, tc := range []struct {
		name   string
		config AssistantConfig
		api    string
		valid  bool
	}{
		{"official", AssistantConfig{}, "openai-responses", true},
		{"openrouter", AssistantConfig{Provider: "openrouter"}, "", true},
		{"compatible", AssistantConfig{BaseURL: "https://example.org/v1", APIKeyEnv: "COMPATIBLE_KEY"}, "", true},
		{"compatible responses", AssistantConfig{BaseURL: "https://example.org/v1", API: "openai-responses", APIKeyEnv: "COMPATIBLE_KEY"}, "openai-responses", true},
		{"official key on other origin", AssistantConfig{BaseURL: "https://example.org/v1", API: "openai-responses"}, "openai-responses", false},
		{"unsupported effort", AssistantConfig{ReasoningEffort: "typo"}, "openai-responses", false},
		{"effort on completions", AssistantConfig{API: "openai-completions", ReasoningEffort: "medium"}, "openai-completions", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.config
			cfg.Enabled = true
			cfg.defaults()
			if cfg.API != tc.api || (cfg.validate() == nil) != tc.valid {
				t.Fatalf("API=%q valid=%v", cfg.API, cfg.validate() == nil)
			}
		})
	}
}
