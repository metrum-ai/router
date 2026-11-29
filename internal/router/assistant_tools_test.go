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

func TestAssistantReadTools(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, false)
	defer svc.Close()
	now := time.Now().UTC().Add(-time.Hour)
	for _, project := range []string{"local", "other"} {
		emitUsageForTest(t, svc, logRecord{TS: now.Format(time.RFC3339), RequestID: project, CallerProject: project, CallerEnvironment: "test", Status: 200, Attempts: 1, TargetProvider: project + "-provider", Usage: Usage{InputTokens: 4, OutputTokens: 3, TotalTokens: 7}})
	}
	direct := adminReportJSON(t, svc, "/admin/reports/api/summary?since=24h")
	req := httptest.NewRequest("POST", "/assistant?caller_project=other", nil)
	subject := adminAuthSubject{subject: "basic:admin", domain: "local/test", source: "basic"}
	report, err := svc.assistantReadTool(req, subject, "getAdminReportSummary", json.RawMessage(`{"since":"24h"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := report.(adminReportResponse).Summary.Requests; got != 1 {
		t.Fatalf("scoped requests = %d", got)
	}
	result, err := svc.assistantReadTool(req, subject, "chart_metrics", json.RawMessage(`{"metric":"requests","group_by":"time","step":"1h"}`))
	if err != nil {
		t.Fatal(err)
	}
	chart := result.(adminReportChart)
	raw, err := json.Marshal(chart.Series)
	if err != nil {
		t.Fatal(err)
	}
	var series []any
	if err := json.Unmarshal(raw, &series); err != nil {
		t.Fatal(err)
	}
	if want := jsonChartByID(t, direct["charts"].([]any), "requests")["series"]; !reflect.DeepEqual(series, want) {
		t.Fatalf("series = %v, want %v", series, want)
	}
	provider, err := svc.assistantReadTool(req, subject, "chart_metrics", json.RawMessage(`{"metric":"tokens","group_by":"provider","since":"24h"}`))
	if err != nil {
		t.Fatal(err)
	}
	tokenChart := provider.(adminReportChart)
	if tokenChart.ChartID != "provider_tokens" || len(tokenChart.Series) != 3 || len(tokenChart.Series[2].Points) != 1 || tokenChart.Series[2].Points[0].Y != 7 {
		t.Fatalf("unexpected scoped provider series: %+v", tokenChart.Series)
	}
	for _, args := range []string{`null`, `{}`, `{"metric":"invalid"}`, `{"metric":"requests","group_by":"provider"}`, `{"metric":"requests","step":"1m"}`, `{"metric":"requests","since":"9999h"}`, `{"metric":"requests","domain":"*"}`, `{"metric":"requests","to":null}`} {
		if _, err := svc.assistantReadTool(req, subject, "chart_metrics", json.RawMessage(args)); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
	for _, def := range assistantReadToolDefinitions() {
		name := def["function"].(map[string]any)["name"].(string)
		if _, err := svc.assistantReadTool(req, adminAuthSubject{subject: "viewer", domain: "local/test"}, name, json.RawMessage(`{}`)); err == nil || classifyAssistantToolError(err).Class != "forbidden" {
			t.Errorf("%s denial = %v", name, err)
		}
	}
}
