// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"
)

func TestScopedUsageBreakdownWindowAndDimensions(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, false)
	defer svc.Close()
	start := time.Date(2026, 1, 1, 23, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	for _, event := range []struct {
		id, project, env, provider, model string
		offset                            time.Duration
		status                            int
	}{
		{"before", "local", "test", "p", "a", -time.Second, 500},
		{"one", "local", "test", "p", "a", 0, 200},
		{"two", "local", "test", "p", "b", time.Minute, 503},
		{"three", "local", "test", "q", "a", time.Hour, 200},
		{"denied", "local", "test", "", "", time.Hour, 403},
		{"foreign", "other", "test", "foreign", "a", time.Minute, 500},
		{"wrong-env", "local", "prod", "foreign", "a", time.Minute, 500},
		{"after", "local", "test", "p", "a", 2 * time.Hour, 500},
	} {
		emitUsageForTest(t, svc, logRecord{TS: start.Add(event.offset).Format(time.RFC3339), RequestID: event.id, CallerID: "key", CallerProject: event.project, CallerEnvironment: event.env, TargetProvider: event.provider, ResolvedGroup: event.model, TargetModel: "upstream-" + event.model, Status: event.status, FallbackUsed: event.id == "two", Usage: Usage{InputTokens: 2, OutputTokens: 1, TotalTokens: 3}})
	}
	req := httptest.NewRequest("POST", "/assistant?caller_project=other", nil)
	sub := adminAuthSubject{subject: "basic:admin", domain: "local/test", source: "basic"}
	from := start.In(time.FixedZone("east", 3600)).Format(time.RFC3339)
	read := func(dim, step string) map[string]any {
		t.Helper()
		args, _ := json.Marshal(map[string]string{"group_by": dim, "step": step, "from": from, "to": end.Format(time.RFC3339)})
		out, err := svc.assistantUsageBreakdown(req, sub, args)
		if err != nil {
			t.Fatal(err)
		}
		result := out.(map[string]any)
		if !reflect.DeepEqual(result["scope"], map[string]string{"kind": "domain", "project": "local", "environment": "test"}) {
			t.Fatalf("incorrect enforced scope: %v", result["scope"])
		}
		if result["from"] != start.Format(time.RFC3339) || result["to"] != end.Format(time.RFC3339) {
			t.Fatalf("wrong interval: %v", result)
		}
		return result
	}
	upstreams := read("provider_upstream_model", "total")["rows"].([]assistantUsageBucket)
	if len(upstreams) != 3 || upstreams[0].ModelGroup != "" || upstreams[0].UpstreamModel != "upstream-a" || upstreams[0].Provider != "p" {
		t.Fatalf("upstream identity: %+v", upstreams)
	}
	provider := read("provider", "1h")
	want := []assistantUsageBucket{{Bucket: "2026-01-01T23:00:00Z", Provider: "p", Requests: 2, Errors: 1, Fallbacks: 1, InputTokens: 4, OutputTokens: 2, Tokens: 6}, {Bucket: "2026-01-02T00:00:00Z", Provider: "q", Requests: 1, InputTokens: 2, OutputTokens: 1, Tokens: 3}}
	total := read("time", "total")
	if total["population"] != "all_requests" || provider["population"] != "requests_with_provider" || read("provider_upstream_model", "total")["population"] != "requests_with_provider_and_upstream_model" {
		t.Fatal("incorrect population")
	}
	scoped := total["rows"].([]assistantUsageBucket)[0]
	if scoped.Requests != 4 || scoped.InputTokens != 8 || scoped.OutputTokens != 4 || scoped.Fallbacks != 1 {
		t.Fatalf("incorrect scoped measures: %+v", scoped)
	}
	if !reflect.DeepEqual(provider["rows"], want) {
		t.Fatalf("provider census: %+v", provider["rows"])
	}
	// An unspecified period uses report configuration even for reads with both axes.
	svc.cfg.Server.AdminReports.DefaultSince = "2h"
	args, _ := json.Marshal(map[string]string{"to": end.Format(time.RFC3339), "step": "1h", "group_by": "provider"})
	defaultWindow, err := svc.assistantUsageBreakdown(req, sub, args)
	if err != nil || !reflect.DeepEqual(defaultWindow, provider) {
		t.Fatalf("default window and explicit window differ: %v", err)
	}
	// A raw summary may contain traffic even when no daily rollup has been finalized.
	chartArgs, _ := json.Marshal(map[string]string{"metric": "requests", "step": "1d", "from": start.Format(time.RFC3339), "to": end.Format(time.RFC3339)})
	if chart, err := svc.assistantReadTool(req, sub, "chart_metrics", chartArgs); err == nil || chart != nil {
		t.Fatal("empty daily rollup presented as an observed chart")
	}
	cache := map[string]assistantChartRead{}
	if _, err := rememberAssistantRead(cache, "usage", "getUsageBreakdown", provider); err != nil {
		t.Fatal(err)
	}
	chart, err := renderAssistantChart(cache["usage"].name, cache["usage"].data, json.RawMessage(`{"source_tool_call_id":"usage","kind":"heatmap","title":"Errors","x":"bucket","y":"provider","value":"errors"}`))
	if err != nil {
		t.Fatal(err)
	}
	cells := chart.(assistantChartResult).Rows
	if len(cells) != 2 || cells[0]["errors"] != json.Number("1") || cells[1]["errors"] != json.Number("0") {
		t.Fatalf("heatmap cells: %v", cells)
	}
	for _, tc := range []struct {
		dim, step string
		n         int
	}{{"provider_model", "1h", 4}, {"model_group", "total", 3}, {"time", "1d", 2}, {"time", "total", 1}, {"caller", "total", 1}} {
		rows := read(tc.dim, tc.step)["rows"].([]assistantUsageBucket)
		var requests, errors, tokens int64
		for _, row := range rows {
			requests += row.Requests
			errors += row.Errors
			tokens += row.Tokens
		}
		if len(rows) != tc.n || requests != 4 || errors != 2 || tokens != 12 {
			t.Errorf("%+v: %v", tc, rows)
		}
	}
	for _, bad := range []string{`{"group_by":"caller_project;"}`, `{"from":"bad"}`, `{"from":"2026-01-01T00:00:00Z","since":"1d"}`, `{"step":"weekly"}`, `{"since":"99999h"}`, `{"to":null}`} {
		if _, err := svc.assistantUsageBreakdown(req, sub, json.RawMessage(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if _, err := svc.assistantUsageBreakdown(req, adminAuthSubject{subject: "viewer", domain: "local/test"}, json.RawMessage("{}")); err != forbiddenTool {
		t.Fatalf("denied read: %v", err)
	}
}
