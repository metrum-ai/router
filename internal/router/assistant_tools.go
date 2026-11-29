// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"time"
)

var assistantMetrics = []string{"requests", "cost", "latency", "throughput", "cache", "cache_hit_rate", "tokens", "errors_fallbacks", "error_fallback_rates"}

// The tokens tool argument predates the provider_tokens report chart ID.
func assistantMetricChart(metric string) (id, group string) {
	if metric == "tokens" {
		return "provider_tokens", "provider"
	}
	return metric, "time"
}

// Read only the report's static chart metadata. No usage rows or instance
// configuration are needed to describe the published series.
var assistantMetricCatalog = func() string {
	charts := adminChartsFromSeries(adminReportFilters{}, "", nil, nil, false)
	var presets []string
	for _, metric := range assistantMetrics {
		id, group := assistantMetricChart(metric)
		for _, chart := range charts {
			if chart.ChartID != id {
				continue
			}
			var series []string
			for _, line := range chart.Series {
				series = append(series, line.Name+" ("+line.Unit+")")
			}
			presets = append(presets, metric+" ["+group+"]: "+strings.Join(series, ", "))
			break
		}
	}
	return strings.Join(presets, "; ")
}()

// Only the summary and its breakdown tables belong in a summary tool result.
// Chart series and individual requests have separate scoped read tools.
type assistantReportSummary struct {
	Scope      map[string]string     `json:"scope"`
	Period     adminReportPeriod     `json:"period"`
	Summary    adminReportSummary    `json:"summary"`
	ByGroup    []adminReportTableRow `json:"byGroup"`
	ByProvider []adminReportTableRow `json:"byProvider"`
}

func assistantReadToolDefinitions() []map[string]any {
	var defs []map[string]any
	for _, name := range []string{"getAdminReportSummary", "chart_metrics"} {
		props := map[string]any{}
		for key, desc := range map[string]string{"from": "Start timestamp (RFC3339). Reuse both exact report bounds when a follow-up refers to the same interval.", "to": "End timestamp (RFC3339).", "since": "Lookback duration, such as 24h."} {
			props[key] = map[string]any{"type": "string", "description": desc, "minLength": 1}
		}
		params := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		desc := "Read scoped usage totals and tables for a period. Returns summary requests, outputTokens, errors and fallbacks, byGroup request counts, and byProvider USD costs. Use this for totals and grouped tables. Pass since=24h for the last day or since=168h for the last week."
		if name == "chart_metrics" {
			desc = "Display a scoped native report chart with all its published series. When no measure is specified or established by context, show hourly requests for the requested range and offer other metrics in one line. Preserve any requested measure; if unavailable, explain the limitation. For a chart of a published metric at its native grouping, prefer its complete preset. Honor an explicitly requested subset or different encoding. Use getUsageBreakdown and render_chart for custom dimensions, transformations or chart types. Time presets combine providers; the provider preset groups by provider/model. Step 1h uses raw usage and 1d uses finalized whole UTC days."
			for key, values := range map[string][]string{"group_by": {"time", "provider"}, "step": {"1h", "1d"}} {
				props[key] = map[string]any{"type": "string", "enum": values}
			}
			props["metric"] = map[string]any{"type": "string", "enum": assistantMetrics, "default": "requests", "description": "Published presets with grouping and series units: " + assistantMetricCatalog}
			props["step"].(map[string]any)["default"] = "1h"
		}
		defs = append(defs, map[string]any{"type": "function", "function": map[string]any{"name": name, "description": desc, "parameters": params}})
	}
	return defs
}

func (s *Service) assistantReadTool(r *http.Request, subject adminAuthSubject, name string, args json.RawMessage) (any, error) {
	if name != "chart_metrics" && name != "getAdminReportSummary" {
		return nil, missingToolData
	}
	if !s.cfg.Server.AdminReports.Enabled {
		return nil, unavailableTool
	}
	if _, _, denied := s.reportsAuthorize(r, subject, authzObjectAdminReports, authzActionRead, false); denied {
		return nil, forbiddenTool
	}
	var fields map[string]string
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return nil, invalidToolArgs
	}
	q := url.Values{}
	for key, value := range fields {
		if strings.TrimSpace(value) == "" {
			return nil, invalidToolArgs
		}
		switch key {
		case "from", "to", "since":
			q.Set(key, value)
		case "metric", "group_by", "step":
			if name == "chart_metrics" {
				continue
			}
			fallthrough
		default:
			return nil, invalidToolArgs
		}
	}
	if q.Has("from") && q.Has("since") {
		return nil, invalidToolArgs
	}
	metric := fields["metric"]
	if name == "chart_metrics" {
		if _, specified := fields["metric"]; !specified {
			metric = "requests"
		}
		if !slices.Contains(assistantMetrics, metric) {
			return nil, invalidToolArgs
		}
		var group string
		metric, group = assistantMetricChart(metric)
		if v := fields["group_by"]; v != "" && v != group {
			return nil, invalidToolArgs
		}
		switch fields["step"] {
		case "", "1h", "1d":
		default:
			return nil, invalidToolArgs
		}
	}
	req := r.Clone(r.Context())
	req.Method = http.MethodGet
	req.URL.Path = cleanAdminReportsPrefix(s.cfg.Server.AdminReports.PathPrefix) + "/api/summary"
	req.URL.RawQuery = q.Encode()
	_, _, deniedGlobal := s.reportsAuthorize(req, subject, authzObjectAdminReports, authzActionRead, true)
	w := httptest.NewRecorder()
	if fields["step"] == "1d" {
		filters, ok := s.parseAdminReportFilters(w, req, false, subject, !deniedGlobal)
		if !ok {
			return nil, assistantToolHTTPError(w.Code)
		}
		if !filters.From.Equal(filters.From.Truncate(24*time.Hour)) || !filters.To.Equal(filters.To.Truncate(24*time.Hour)) {
			return nil, assistantToolError{"unavailable", "Finalized daily charts require whole UTC days. For raw daily counts, tokens or spend, use getUsageBreakdown with group_by=time, step=1d and exact bounds from=" + filters.From.Format(time.RFC3339Nano) + " and to=" + filters.To.Format(time.RFC3339Nano) + "."}
		}
		q.Del("since")
		q.Set("from", filters.From.Format(time.RFC3339Nano))
		q.Set("to", filters.To.Format(time.RFC3339Nano))
		q.Set("history_source", "rollup")
		req.URL.RawQuery = q.Encode()
	}

	if s.requireAdminReportUsageStore(w) {
		s.handleAdminReportSummary(w, req, subject, !deniedGlobal)
	}
	if w.Code != http.StatusOK {
		return nil, assistantToolHTTPError(w.Code)
	}
	if name == "getAdminReportSummary" {
		var result assistantReportSummary
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			return nil, err
		}
		result.Scope = map[string]string{"kind": "global"}
		if deniedGlobal {
			project, environment := splitAuthzDomain(subject.domain)
			if project == "" && environment == "" {
				return nil, forbiddenTool
			}
			result.Scope = map[string]string{"kind": "domain"}
			if project != "" {
				result.Scope["project"] = project
			}
			if environment != "" {
				result.Scope["environment"] = environment
			}
		}
		return result, nil
	}
	var report adminReportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		return nil, err
	}
	for _, chart := range report.Charts {
		if chart.ChartID == metric {
			if metric == "requests" && fields["step"] != "1d" {
				chart.AlternativePresets = assistantChartAlternatives(report.Charts, metric)
			}
			if fields["step"] == "1d" {
				if !slices.ContainsFunc(chart.Series, func(series adminReportChartSeries) bool { return len(series.Points) > 0 }) {
					return nil, assistantToolError{"unavailable", "No finalized daily data points are available for this report scope and interval."}
				}
				if chart.XAxis.Type == "time" {
					chart.XAxis.Unit = "UTC day"
				}
			}
			return chart, nil
		}
	}
	return nil, missingToolData
}

// Only offer presets the tool supports and this authorized report returned.
func assistantChartAlternatives(charts []adminReportChart, current string) []string {
	var titles []string
	for _, preset := range assistantMetrics {
		id, _ := assistantMetricChart(preset)
		if id == current {
			continue
		}
		for _, chart := range charts {
			if chart.ChartID == id && chart.Title != "" {
				titles = append(titles, chart.Title)
				break
			}
		}
		if len(titles) == 2 {
			break
		}
	}
	return titles
}
