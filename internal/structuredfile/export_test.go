// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package structuredfile

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestExportProjection(t *testing.T) {
	cases := []struct{ kind, input, want string }{
		{"ReportSummary", `{"period":{"from":"PRIVATE"},"summary":{"requests":9007199254740993,"errors":1,"inputTokens":2,"outputTokens":3,"totalTokens":5,"tokens":5,"attempts":7,"fallbacks":1,"streams":2,"estimatedRequests":1,"estimatedInputTokens":1,"estimatedOutputTokens":2,"historySource":"PRIVATE","costUsd":1.75,"newMetric":789},"requests":[{"caller":"PRIVATE"}],"byToken":[{"token":"PRIVATE"}]}`,
			`[{"id":"summary","action":"export","body":{"requests":9007199254740993,"errors":1,"inputTokens":2,"outputTokens":3,"totalTokens":5,"tokens":5,"attempts":7,"fallbacks":1,"streams":2,"estimatedRequests":1,"estimatedInputTokens":1,"estimatedOutputTokens":2}}]`},
		{"ProviderConfiguration", `{"set_id":"PRIVATE","revision":15,"providers":[{"id":"alpha","provider":{"dialect":"openai-chat","base_url":"https://PRIVATE","headers":{"Authorization":"PRIVATE"},"api_key":"PRIVATE","key_id":"PRIVATE","models":{"PRIVATE":{"cost":1.25},"another-private-model":{}}}},{"id":"empty","provider":{"dialect":"openai","models":null}}]}`,
			`[{"id":"alpha","action":"export","body":{"dialect":"openai-chat","model_count":2}},{"id":"empty","action":"export","body":{"dialect":"openai","model_count":0}}]`},
		{"ProviderConfiguration", `{"providers":[]}`, `[]`},
	}
	for _, c := range cases {
		t.Run(c.kind, func(t *testing.T) {
			out, err := Export(c.kind, []byte(c.input))
			if err != nil {
				t.Fatal(err)
			}
			want := `{"apiVersion":"metrum.ai/router/v1","kind":"` + c.kind + `","records":` + c.want + `}`
			decode := func(data []byte) any {
				d := json.NewDecoder(bytes.NewReader(data))
				d.UseNumber()
				var v any
				if err := d.Decode(&v); err != nil {
					t.Fatal(err)
				}
				return v
			}
			if !reflect.DeepEqual(decode(out), decode([]byte(want))) {
				t.Fatal("export differs from exact allowlist")
			}
			if Schemas()[c.kind] == nil {
				t.Fatal("missing published schema")
			}
			if _, err := Template(c.kind); err == nil {
				t.Fatal("output-only upload template")
			}
			for _, format := range []string{"json", "yaml"} {
				reject(t, string(out), format)
			}
		})
	}
}

func TestInvalidExports(t *testing.T) {
	bad := func(kind, input string) {
		t.Helper()
		data, err := Export(kind, []byte(input))
		if data != nil || err == nil || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatal("expected redacted failure")
		}
	}
	for _, input := range []string{`{"totals":{"requests":2}}`, `{"summary":{}}`, `{"summary":{"requests":null}}`, `{"summary":{"requests":"PRIVATE"}}`, `{"summary":{"requests":-1}}`, `{"summary":{"requests":1.5}}`, `{"summary":{"requests":9223372036854775808}}`, `{"summary":{"requests":1,"requests":2}}`, `{"summary":{"requests":1}}{}`, strings.Repeat(" ", MaxFileBytes+1)} {
		bad("ReportSummary", input)
	}
	for _, input := range []string{`{"providers":null}`, `{"providers":[{"id":"a","provider":{"models":[],"dialect":"x"}}]}`, `{"providers":[{"id":"a","provider":{"models":{},"dialect":"PRIVATE/address"}}]}`} {
		bad("ProviderConfiguration", input)
	}
	const row = `{"id":"same","provider":{"models":{},"dialect":"test"}}`
	bad("ProviderConfiguration", `{"providers":[`+row+","+row+`]}`)
	bad("ProviderConfiguration", `{"providers":[`+strings.Repeat(row+",", MaxRecords)+row+`]}`)
	// The input fits exactly but the file envelope adds more bytes.
	prefix, suffix := `{"providers":[{"id":"`, `","provider":{"models":{},"dialect":"test"}}]}`
	bad("ProviderConfiguration", prefix+strings.Repeat("a", MaxFileBytes-len(prefix)-len(suffix))+suffix)
	bad("CallerKeys", `{}`)
	bad("PRIVATE", `{}`)
}
