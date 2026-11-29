// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"
)

func TestAssistantUsageBreakdownScope(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, false)
	defer svc.Close()
	now := time.Now().UTC().Add(-time.Hour)
	for _, project := range []string{"local", "other"} {
		emitUsageForTest(t, svc, logRecord{TS: now.Format(time.RFC3339), RequestID: project, CallerID: project + "-key", CallerProject: project, CallerEnvironment: "test", Status: 502, TargetProvider: "mock", Usage: Usage{InputTokens: 3, OutputTokens: 2, TotalTokens: 5}})
	}
	req := httptest.NewRequest("POST", "/assistant?caller_project=other", nil)
	sub := adminAuthSubject{subject: "basic:admin", domain: "local/test", source: "basic"}
	for _, tc := range []struct{ args, bucket, key string }{
		{`{"since":"24h","step":"1h"}`, now.Format("2006-01-02T15:00:00Z"), ""},
		{`{"since":"24h","step":"1d"}`, now.Format("2006-01-02T00:00:00Z"), ""},
		{`{"since":"168h","group_by":"caller"}`, "", "local-key"},
	} {
		result, err := svc.assistantUsageBreakdown(req, sub, json.RawMessage(tc.args))
		if err != nil {
			t.Fatal(err)
		}
		rows := result.(map[string]any)["rows"].([]assistantUsageBucket)
		if len(rows) != 1 || rows[0].Requests != 1 || rows[0].Errors != 1 || rows[0].Tokens != 5 || rows[0].Bucket != tc.bucket || rows[0].CallerKey != tc.key {
			t.Fatalf("%s: %+v", tc.args, rows)
		}
	}
}

func TestAssistantRememberRead(t *testing.T) {
	results := map[string]assistantChartRead{}
	input := map[string]any{"rows": []string{"original"}}
	out, err := rememberAssistantRead(results, "run-tool-1", "example", input)
	if err != nil {
		t.Fatal(err)
	}
	input["rows"] = []string{"modified"}
	if string(results["run-tool-1"].data) != `{"rows":["original"]}` || string(out.(map[string]json.RawMessage)["source_tool_call_id"]) != `"run-tool-1"` {
		t.Fatal("cached read must be an immutable snapshot with the emitted tool call id")
	}
}

func TestAssistantReadConsoleView(t *testing.T) {
	for _, tc := range []struct{ name, view string }{
		{"getCallerQuotaPivot", "table"}, {"listCallers", "table"}, {"getRequest", "table"},
		{"getAdminReportOverview", "table"}, {"chart_metrics", "chart"},
		{"getAdminReportSummary", "summary"}, {"getUsageBreakdown", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cache := map[string]assistantChartRead{}
			source := map[string]any{"rows": []string{"scoped value"}}
			out, err := rememberAssistantRead(cache, "id", tc.name, source)
			if err != nil {
				t.Fatal(err)
			}
			fields := out.(map[string]json.RawMessage)
			var view string
			if raw, ok := fields["console_view"]; ok {
				if err := json.Unmarshal(raw, &view); err != nil {
					t.Fatal(err)
				}
			}
			if view != tc.view || string(fields["rows"]) != `["scoped value"]` ||
				string(cache["id"].data) != `{"rows":["scoped value"]}` || len(source) != 1 {
				t.Fatal("incorrect model presentation or changed source data")
			}
		})
	}
}
