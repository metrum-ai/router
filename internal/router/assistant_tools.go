// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
)

var assistantMetrics = []string{"requests", "cost", "latency", "throughput", "cache", "cache_hit_rate", "tokens", "errors_fallbacks", "error_fallback_rates"}

func assistantReadToolDefinitions() []map[string]any {
	var defs []map[string]any
	for _, name := range []string{"getAdminReportSummary", "chart_metrics"} {
		props := map[string]any{}
		for key, desc := range map[string]string{"from": "Start timestamp (RFC3339).", "to": "End timestamp (RFC3339).", "since": "Lookback duration, such as 24h."} {
			props[key] = map[string]any{"type": "string", "description": desc, "minLength": 1}
		}
		params := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		desc := "Read the scoped admin usage report."
		if name == "chart_metrics" {
			desc = "Read one usage chart. Tokens are grouped by provider/model, other metrics by time. Step 1h uses raw usage and 1d uses finalized whole UTC days."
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
		return nil, errors.New("unknown read tool")
	}
	if !s.cfg.Server.AdminReports.Enabled {
		return nil, errors.New("reports disabled")
	}
	if _, code, denied := s.reportsAuthorize(r, subject, authzObjectAdminReports, authzActionRead, false); denied {
		return nil, errors.New(code)
	}
	var fields map[string]string
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return nil, errors.New("expected an object with string arguments")
	}
	q := url.Values{}
	for key, value := range fields {
		if strings.TrimSpace(value) == "" {
			return nil, errors.New("empty argument")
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
			return nil, errors.New("unknown argument")
		}
	}
	if q.Has("from") && q.Has("since") {
		return nil, errors.New("choose from or since")
	}
	metric := fields["metric"]
	if name == "chart_metrics" {
		if !slices.Contains(assistantMetrics, metric) {
			return nil, errors.New("unsupported metric")
		}
		group := "time"
		if metric == "tokens" {
			metric = "provider_tokens"
			group = "provider"
		}
		if v := fields["group_by"]; v != "" && v != group {
			return nil, errors.New("unsupported grouping for metric")
		}
		switch fields["step"] {
		case "", "1h":
		case "1d":
			q.Set("history_source", "rollup")
		default:
			return nil, errors.New("unsupported step")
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
		return nil, fmt.Errorf("report request failed (HTTP %d)", w.Code)
	}
	var report adminReportResponse
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		return nil, err
	}
	if name == "getAdminReportSummary" {
		return report, nil
	}
	for _, chart := range report.Charts {
		if chart.ChartID == metric {
			return chart, nil
		}
	}
	return nil, errors.New("metric unavailable")
}
