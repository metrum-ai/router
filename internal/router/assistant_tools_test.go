// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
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
	if got := report.(assistantReportSummary).Summary.Requests; got != 1 {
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

// Report grants and run admission are independent. An exhausted shared budget
// must be identifiable before a model turn, even for a viewer with usable reads.
func TestViewerReadGrantsWithExhaustedAssistantBudget(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, true)
	defer svc.Close()
	setSandboxTestGrants(t, svc, []string{
		"p, basic:viewer, local/test, admin:assistant, use",
		"p, basic:viewer, local/test, admin:reports, read",
	})
	viewer := adminAuthSubject{subject: "basic:viewer", domain: "local/test", source: "basic"}
	for _, project := range []string{"local", "other"} {
		emitUsageForTest(t, svc, logRecord{TS: time.Now().UTC().Add(-time.Minute).Format(time.RFC3339), RequestID: project, CallerProject: project, CallerEnvironment: "test", Status: 200, Attempts: 1})
	}
	cfg := AssistantConfig{DailyTokenBudget: 100, RequestsPerMinute: 10, MaxTokens: 10}
	finish, failure := svc.assistantLimits.reserve(cfg, 100)
	if failure.class != "" {
		t.Fatal(failure.class)
	}
	finish(100)
	req := httptest.NewRequest(http.MethodPost, "/assistant", strings.NewReader(`{"threadId":"t","runId":"r","messages":[{"role":"user","content":"Hello"}]}`))
	rr := httptest.NewRecorder()
	svc.serveAssistantRun(rr, req, viewer, cfg)
	if rr.Code != http.StatusTooManyRequests || rr.Header().Get("X-Assistant-Error-Class") != "daily-budget" || rr.Header().Get("Content-Type") == "text/event-stream" {
		t.Fatalf("unexpected admission response %d %v", rr.Code, rr.Header())
	}
	summary, err := svc.assistantReadTool(req, viewer, "getAdminReportSummary", json.RawMessage(`{"since":"24h"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := summary.(assistantReportSummary).Summary.Requests; got != 1 {
		t.Fatalf("viewer saw %d requests, want one in domain", got)
	}
	if rows, err := svc.assistantIncidentRead(req, viewer, "getSecurityEvents", json.RawMessage(`{}`)); rows != nil || !errors.Is(err, forbiddenTool) {
		t.Fatalf("expected event read denial, got %v", err)
	}
}

func TestAssistantWeeklySummaryFitsModelTransport(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, false)
	defer svc.Close()
	now := time.Now().UTC().Add(-time.Minute)
	for hour := 0; hour < 168; hour++ {
		emitUsageForTest(t, svc, logRecord{TS: now.Add(-time.Duration(hour) * time.Hour).Format(time.RFC3339), RequestID: fmt.Sprintf("request-%d", hour), CallerProject: "local", CallerEnvironment: "test", TargetProvider: "provider", Status: 200, Attempts: 1})
	}
	direct := adminReportJSON(t, svc, "/admin/reports/api/summary?since=168h")
	full, err := json.Marshal(direct)
	if err != nil || len(full) <= assistantModelBytes {
		t.Fatalf("fixture needs an oversized report, got %d bytes: %v", len(full), err)
	}
	req := httptest.NewRequest("POST", "/assistant", nil)
	subject := adminAuthSubject{subject: "basic:admin", domain: "local/test", source: "basic"}
	var wire bytes.Buffer
	err = assistantPiToolResult(&wire, "rpc", "getAdminReportSummary", json.RawMessage(`{"since":"168h"}`), true, func(name string, args json.RawMessage) (any, error) {
		return svc.assistantReadTool(req, subject, name, args)
	})
	if err != nil {
		t.Fatal(err)
	}
	var frame struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(wire.Bytes(), &frame); err != nil {
		t.Fatal(err)
	}
	if len(frame.Data) != 4 {
		t.Fatalf("unexpected summary fields: %v", reflect.ValueOf(frame.Data).MapKeys())
	}
	for _, key := range []string{"summary", "byGroup", "byProvider"} {
		if !reflect.DeepEqual(frame.Data[key], direct[key]) {
			t.Fatalf("transport changed %s", key)
		}
	}
	if frame.Data["period"] == nil || frame.Data["summary"].(map[string]any)["requests"] != float64(168) {
		t.Fatal("model did not receive the scoped weekly count")
	}
}

func TestAssistantMetricPresetCatalog(t *testing.T) {
	for _, def := range assistantReadToolDefinitions() {
		fn := def["function"].(map[string]any)
		if fn["name"] != "chart_metrics" {
			continue
		}
		props := fn["parameters"].(map[string]any)["properties"].(map[string]any)
		metric := props["metric"].(map[string]any)
		catalog := metric["description"].(string)
		for _, entry := range []string{
			"requests [time]: Requests (count), Successes (count), Errors (count)",
			"tokens [provider]: Input Tokens (tokens), Output Tokens (tokens), Total Tokens (tokens)",
		} {
			if !strings.Contains(catalog, entry) {
				t.Errorf("missing published preset %q in %q", entry, catalog)
			}
		}
		for _, name := range metric["enum"].([]string) {
			if !strings.Contains(catalog, name+" [") {
				t.Errorf("offered metric %q has no published series metadata", name)
			}
		}
		return
	}
	t.Fatal("missing chart_metrics definition")
}
