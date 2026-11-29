// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const chartUsageFixture = `{"rows":[{"bucket":"day1","provider":"A","modelGroup":"large","requests":2,"errors":0,"spendUsd":0.25},{"bucket":"day1","provider":"B","modelGroup":"small","requests":3,"errors":1,"spendUsd":0.75},{"bucket":"day2","provider":"A","modelGroup":"large","requests":5,"errors":1,"spendUsd":0.5}]}`

func chartArgs(t *testing.T, patch map[string]any) json.RawMessage {
	t.Helper()
	args := map[string]any{"kind": "bar", "title": "Usage", "x": "provider", "y": "requests", "source_tool_call_id": "tool1"}
	for k, v := range patch {
		args[k] = v
	}
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func mustChart(t *testing.T, name, source string, patch map[string]any) assistantChartResult {
	t.Helper()
	got, err := renderAssistantChart(name, json.RawMessage(source), chartArgs(t, patch))
	if err != nil {
		t.Fatal(err)
	}
	return got.(assistantChartResult)
}
func TestAssistantChartEncodings(t *testing.T) {
	for _, kind := range assistantChartKinds {
		t.Run(kind, func(t *testing.T) {
			args := map[string]any{"kind": kind, "aggregate": "sum"}
			switch kind {
			case "grouped_bar", "stacked_bar":
				args["x"] = "bucket"
				args["series"] = "provider"
			case "heatmap":
				args["x"] = "bucket"
				args["y"] = "provider"
				args["value"] = "requests"
			case "scatter":
				args["aggregate"] = "none"
				args["x"] = "spendUsd"
			}
			got := mustChart(t, "getUsageBreakdown", chartUsageFixture, args)
			if got.Kind != kind || len(got.Rows) < 2 || got.Columns[0].Key != got.X {
				t.Fatalf("wrong encoding: %+v", got)
			}
			if kind == "heatmap" && (got.Value != "requests" || got.Rows[2]["requests"] != float64(5)) {
				t.Fatal("lost heatmap cell")
			}
		})
	}
}
func TestAssistantChartFilterSortAggregate(t *testing.T) {
	for agg, expected := range map[string]float64{"count": 2, "sum": 7, "avg": 3.5, "min": 2, "max": 5} {
		measure := "requests"
		if agg == "count" {
			measure = "count"
		}
		got := mustChart(t, "getUsageBreakdown", chartUsageFixture, map[string]any{"aggregate": agg, "y": measure, "filters": []any{map[string]any{"field": "modelGroup", "op": "eq", "value": "large"}}})
		if len(got.Rows) != 1 || got.Rows[0][measure] != expected {
			t.Errorf("%s: %+v", agg, got.Rows)
		}
	}
	got := mustChart(t, "getUsageBreakdown", chartUsageFixture, map[string]any{"aggregate": "sum", "y": "spendUsd", "x": "modelGroup", "sort": "desc", "topN": 1})
	if len(got.Rows) != 1 || got.Rows[0]["modelGroup"] != "large" || got.Rows[0]["spendUsd"] != 0.75 {
		t.Fatal(got.Rows)
	}
	got = mustChart(t, "getUsageBreakdown", chartUsageFixture, map[string]any{"aggregate": "sum", "sort": "desc", "topN": 1})
	if got.Rows[0]["provider"] != "A" || got.Rows[0]["requests"] != float64(7) {
		t.Fatal(got.Rows)
	}
}
func TestAssistantChartTemporalOrder(t *testing.T) {
	const usage = `{"rows":[{"bucket":"2026-11-29T09:00:00Z","requests":1},{"bucket":"2026-11-29T08:00:00Z","requests":5}]}`
	byTime := mustChart(t, "getUsageBreakdown", usage, map[string]any{"x": "bucket", "sort_by": "x", "sort": "asc"})
	if byTime.Rows[0]["bucket"] != "2026-11-29T08:00:00Z" {
		t.Fatal(byTime.Rows)
	}
	byCount := mustChart(t, "getUsageBreakdown", usage, map[string]any{"x": "bucket", "sort": "asc"})
	if byCount.Rows[0]["bucket"] != "2026-11-29T09:00:00Z" {
		t.Fatal(byCount.Rows)
	}
}

func TestAssistantChartSortRecovery(t *testing.T) {
	encoding := map[string]any{"kind": "stacked_bar", "x": "bucket", "y": "requests", "series": "provider", "aggregate": "sum", "sort_by": "x"}
	got, err := renderAssistantChart("getUsageBreakdown", json.RawMessage(chartUsageFixture), chartArgs(t, encoding))
	if got != nil || err == nil {
		t.Fatal("missing sort direction accepted")
	}
	issue := classifyAssistantToolError(err)
	if issue.Class != "invalid-arguments" || !strings.Contains(issue.Message, "asc or desc") || !strings.Contains(issue.Message, "same source reference") {
		t.Fatal(issue)
	}
	encoding["sort"] = "asc"
	chart := mustChart(t, "getUsageBreakdown", chartUsageFixture, encoding)
	if len(chart.Rows) != 3 || chart.Rows[0]["bucket"] != "day1" {
		t.Fatal(chart.Rows)
	}
}

func TestAssistantChartQuotaTruth(t *testing.T) {
	const quota = `{"rows":[{"callerKey":"unlimited","unlimited":true,"dailyRequestLimit":0},{"callerKey":"monthly","dailyRequestLimit":null,"bounds":[{"dimension":"month.requests","amount":4500}]},{"callerKey":"spent","dailyRequestLimit":50,"remainingRequests":0,"status":"active"}]}`
	chart := mustChart(t, "getCallerQuotaPivot", quota, map[string]any{"x": "callerKey", "y": "remainingRequests"})
	if len(chart.Rows) != 1 || chart.Rows[0]["remainingRequests"] != json.Number("0") {
		t.Fatal(chart.Rows)
	}
	byKey := mustChart(t, "getCallerQuotaPivot", `{"rows":[{"user":"demo","callerKey":"spent","status":"active","dailyRequestLimit":50}]}`, map[string]any{"x": "user", "y": "dailyRequestLimit", "series": "callerKey", "sort": "desc", "filters": []any{map[string]any{"field": "status", "op": "eq", "value": "active"}}})
	if len(byKey.Rows) != 1 || byKey.Rows[0]["callerKey"] != "spent" {
		t.Fatal(byKey.Rows)
	}
	table := mustChart(t, "getCallerQuotaPivot", quota, map[string]any{"kind": "table", "x": "callerKey", "y": "dailyRequestLimit", "columns": []string{"unlimited", "monthlyRequestLimit"}})
	if table.Rows[0]["dailyRequestLimit"] != nil || table.Rows[1]["monthlyRequestLimit"] != json.Number("4500") {
		t.Fatal(table.Rows)
	}
}
func TestAssistantChartRejectsInvalidEncoding(t *testing.T) {
	for _, patch := range []map[string]any{{"source_tool_call_id": ""}, {"x": "private"}, {"y": "provider"}, {"data": []int{1}}, {"kind": "html"}, {"aggregate": "eval"}, {"topN": 0}, {"sort_by": "private", "sort": "asc"}, {"sort_by": "x"}, {"kind": "heatmap"}, {"kind": "stacked_bar"}, {"kind": "scatter"}, {"series": "requests"}, {"filters": []any{map[string]any{"field": "private", "op": "eq", "value": "a"}}}} {
		if _, err := renderAssistantChart("getUsageBreakdown", json.RawMessage(chartUsageFixture), chartArgs(t, patch)); err == nil {
			t.Errorf("accepted %+v", patch)
		}
	}
	const series = `{"series":[{"name":"input","unit":"tokens","points":[{"x":"now","y":10}]},{"name":"cost","unit":"USD","points":[{"x":"now","y":2}]}]}`
	if _, err := renderAssistantChart("chart_metrics", json.RawMessage(series), chartArgs(t, map[string]any{"x": "x", "y": "y", "aggregate": "sum"})); err == nil {
		t.Fatal("added tokens to dollars")
	}
	chart := mustChart(t, "chart_metrics", series, map[string]any{"x": "x", "y": "y", "filters": []any{map[string]any{"field": "unit", "op": "eq", "value": "USD"}}})
	if len(chart.Rows) != 1 {
		t.Fatal(chart.Rows)
	}
}
func TestAssistantChartRegistryProjection(t *testing.T) {
	const src = `{"schema":[{"key":"hidden","type":"string"}],"rows":[{"provider":"local","inputPricePerMillionUsd":2,"hidden":"unprojected"}]}`
	patch := map[string]any{"x": "provider", "y": "inputPricePerMillionUsd"}
	got := mustChart(t, "listModelCatalog", src, patch)
	if !reflect.DeepEqual(got.Rows[0], chartRow{"provider": "local", "inputPricePerMillionUsd": json.Number("2")}) {
		t.Fatal(got.Rows)
	}
	patch["x"] = "hidden"
	if _, err := renderAssistantChart("listModelCatalog", json.RawMessage(src), chartArgs(t, patch)); err == nil {
		t.Fatal("accepted undeclared field")
	}
	patch["x"] = "provider"
	if _, err := renderAssistantChart("issueCaller", json.RawMessage(src), chartArgs(t, patch)); err == nil {
		t.Fatal("accepted write source")
	}
}

func TestRemainingQuotaChart(t *testing.T) {
	const source = `{"rows":[{"user":"one","callerKey":"spent","remainingRequests":0},{"user":"one","callerKey":"available","remainingRequests":12},{"user":"one","callerKey":"open","unlimited":true},{"user":"two","callerKey":"other","unlimited":true},{"user":"two","callerKey":"monthly","remainingRequests":null}]}`
	args := map[string]any{"x": "user", "y": "remainingRequests", "series": "callerKey", "kind": "grouped_bar"}
	chart := mustChart(t, "getCallerQuotaPivot", source, args)
	want := []string{"one / spent — 0 daily requests remaining", "one / open — Unlimited", "two / other — Unlimited", "two / monthly — No daily request limit"}
	if !reflect.DeepEqual(chart.Notes, want) || len(chart.Rows) != 2 || chart.Rows[0]["remainingRequests"] != json.Number("0") || chart.Columns[2].Label != "Daily requests remaining" {
		t.Fatal(chart)
	}
	delete(args, "series")
	args["kind"] = "bar"
	args["aggregate"] = "sum"
	chart = mustChart(t, "getCallerQuotaPivot", source, args)
	if !reflect.DeepEqual(chart.Notes, want) || len(chart.Rows) != 1 || chart.Rows[0]["remainingRequests"] != float64(12) || chart.Columns[1].Label != "Sum of finite daily requests remaining" {
		t.Fatal(chart)
	}
	args["filters"] = []chartFilter{{Field: "user", Op: "eq", Value: "two"}}
	chart = mustChart(t, "getCallerQuotaPivot", source, args)
	if len(chart.Rows) != 0 || !reflect.DeepEqual(chart.Notes, want[2:]) {
		t.Fatal(chart)
	}
}
