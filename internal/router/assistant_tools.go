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
)

var assistantMetrics = []string{"requests", "cost", "latency", "throughput", "cache", "cache_hit_rate", "tokens", "errors_fallbacks", "error_fallback_rates"}

// Only the summary and its breakdown tables belong in a summary tool result.
// Chart series and individual requests have separate scoped read tools.
type assistantReportSummary struct {
	Period     adminReportPeriod     `json:"period"`
	Summary    adminReportSummary    `json:"summary"`
	ByGroup    []adminReportTableRow `json:"byGroup"`
	ByProvider []adminReportTableRow `json:"byProvider"`
}

func assistantReadToolDefinitions() []map[string]any {
	var defs []map[string]any
	for _, name := range []string{"getAdminReportSummary", "chart_metrics"} {
		props := map[string]any{}
		for key, desc := range map[string]string{"from": "Start timestamp (RFC3339).", "to": "End timestamp (RFC3339).", "since": "Lookback duration, such as 24h."} {
			props[key] = map[string]any{"type": "string", "description": desc, "minLength": 1}
		}
		params := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		desc := "Read scoped usage totals and tables for a period. Returns summary requests, outputTokens, errors and fallbacks, byGroup request counts, and byProvider USD costs. Use this for totals and grouped tables. Pass since=24h for the last day or since=168h for the last week."
		if name == "chart_metrics" {
			desc = "Calling this tool immediately displays a usage chart in the console. Call it only when its metric and grouping match the requested data. For token throughput over time use metric=throughput and group_by=time; the series measures tokens per second. For a token inventory by provider use metric=tokens and group_by=provider. The report returns input, output and total tokens by provider/model. Other metrics use group_by=time and combine all providers. For provider-by-time charts of errors, requests or spend, use getUsageBreakdown and render_chart. Step 1h uses raw usage and 1d uses finalized whole UTC days."
			for key, values := range map[string][]string{"metric": assistantMetrics, "group_by": {"time", "provider"}, "step": {"1h", "1d"}} {
				props[key] = map[string]any{"type": "string", "enum": values}
			}
			params["required"] = []string{"metric"}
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
		if !slices.Contains(assistantMetrics, metric) {
			return nil, invalidToolArgs
		}
		group := "time"
		if metric == "tokens" {
			metric = "provider_tokens"
			group = "provider"
		}
		if v := fields["group_by"]; v != "" && v != group {
			return nil, invalidToolArgs
		}
		switch fields["step"] {
		case "", "1h":
		case "1d":
			q.Set("history_source", "rollup")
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
		return result, nil
	}
	var report adminReportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		return nil, err
	}
	for _, chart := range report.Charts {
		if chart.ChartID == metric {
			return chart, nil
		}
	}
	return nil, missingToolData
}
