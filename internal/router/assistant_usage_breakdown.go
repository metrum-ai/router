// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"
)

// Read only aggregate columns. Per-request content, addresses and credential
// fields are never part of the projection.
type assistantUsageBucket struct {
	Bucket        string  `json:"bucket,omitempty"`
	Provider      string  `json:"provider,omitempty"`
	UpstreamModel string  `json:"upstreamModel,omitempty"`
	ModelGroup    string  `json:"modelGroup,omitempty"`
	CallerKey     string  `json:"callerKey,omitempty"`
	Requests      int64   `json:"requests"`
	Errors        int64   `json:"errors"`
	Fallbacks     int64   `json:"fallbacks"`
	InputTokens   int64   `json:"inputTokens"`
	OutputTokens  int64   `json:"outputTokens"`
	Tokens        int64   `json:"tokens"`
	SpendUSD      float64 `json:"spendUsd"`
}

func assistantUsageDefinition() map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name": "getUsageBreakdown", "description": "Read scoped request and HTTP error counts, fallback counts, input/output/total tokens and USD spend grouped by selected dimensions. Errors count responses with status 400 or above. Choose the categorical dimension and time bucket together in one read. The result identifies the enforced scope, included population and actual period. Reuse from and to for an exact interval. For a published report chart, chart_metrics displays the complete preset directly.",
		"parameters": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"since":    map[string]any{"type": "string", "description": "Relative range. When the user gives no period, omit since and from to use the configured report window."},
			"from":     map[string]any{"type": "string", "format": "date-time", "description": "Inclusive RFC3339 start, exclusive with since."},
			"to":       map[string]any{"type": "string", "format": "date-time", "description": "Exclusive RFC3339 end, defaults to now."},
			"step":     map[string]any{"type": "string", "enum": []string{"1h", "1d", "total"}, "description": "Adds a UTC bucket column independently of group_by. Use 1h for hours, 1d for days, or total for the whole interval."},
			"group_by": map[string]any{"type": "string", "enum": []string{"provider", "model_group", "caller", "provider_model_group", "provider_upstream_model", "time"}, "description": "Choose the requested category even when also bucketing by time. The time option returns no categorical column. Model groups are router routing groups. Upstream models are the models served by the selected provider. Caller identifies an inference key."},
		}}}}
}

func (s *Service) assistantUsageBreakdown(r *http.Request, sub adminAuthSubject, args json.RawMessage) (any, error) {
	if _, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminReports, authzActionRead, false); denied {
		return nil, forbiddenTool
	}
	var values map[string]string
	if json.Unmarshal(args, &values) != nil || values == nil {
		return nil, invalidToolArgs
	}
	req := r.Clone(r.Context())
	q := url.Values{}
	for key, value := range values {
		switch key {
		case "since", "from", "to":
			if strings.TrimSpace(value) == "" {
				return nil, invalidToolArgs
			}
			q.Set(key, value)
		case "group_by", "step":
			if value == "" {
				return nil, invalidToolArgs
			}
		default:
			return nil, invalidToolArgs
		}
	}
	if q.Has("since") && q.Has("from") {
		return nil, invalidToolArgs
	}
	req.URL.RawQuery = q.Encode()
	_, _, deniedGlobal := s.reportsAuthorize(req, sub, authzObjectAdminReports, authzActionRead, true)
	w := httptest.NewRecorder()
	filters, ok := s.parseAdminReportFilters(w, req, false, sub, !deniedGlobal)
	if !ok {
		return nil, invalidToolArgs
	}
	scope := map[string]string{"kind": "global"}
	if deniedGlobal {
		if filters.CallerProject == "" && filters.CallerEnvironment == "" {
			return nil, forbiddenTool
		}
		scope = map[string]string{"kind": "domain"}
		if filters.CallerProject != "" {
			scope["project"] = filters.CallerProject
		}
		if filters.CallerEnvironment != "" {
			scope["environment"] = filters.CallerEnvironment
		}
	}
	if !s.requireAdminReportUsageStore(w) {
		return nil, unavailableTool
	}

	// Both identifiers and group expressions below come only from these enums.
	groupBy := defaultString(values["group_by"], "provider_model")
	step := defaultString(values["step"], "total")
	var groups, columns []string
	dimension := func(column, alias string) {
		groups = append(groups, column)
		columns = append(columns, column+" AS "+alias)
	}
	switch step {
	case "1h":
		dimension("substr(ts, 1, 13)", "bucket")
	case "1d":
		dimension("substr(ts, 1, 10)", "bucket")
	case "total":
	default:
		return nil, invalidToolArgs
	}
	switch groupBy {
	case "provider_upstream_model":
		dimension("target_provider", "provider")
		dimension("target_model", "upstream_model")
	case "provider_model_group", "provider_model":
		dimension("target_provider", "provider")
		dimension("resolved_group", "model_group")
	case "provider":
		dimension("target_provider", "provider")
	case "model_group":
		dimension("resolved_group", "model_group")
	case "caller":
		dimension("caller_id", "caller_key")
	case "time":
		// No categorical dimension. With step=total this is one period total.
	default:
		return nil, invalidToolArgs
	}
	const metrics = "COUNT(*) AS requests, COALESCE(SUM(CASE WHEN status >= 400 THEN 1 ELSE 0 END),0) AS errors, COALESCE(SUM(CASE WHEN fallback_used THEN 1 ELSE 0 END),0) AS fallbacks, COALESCE(SUM(input_tokens),0) AS input_tokens, COALESCE(SUM(output_tokens),0) AS output_tokens, COALESCE(SUM(total_tokens),0) AS tokens, COALESCE(SUM(total_cost_usd),0) AS spend_usd"
	rows := make([]assistantUsageBucket, 0)
	limit := min(filters.Limit, assistantKeyMaxRows)
	population := "all_requests"
	query := s.usage.usageRowsQuery(filters.UsageReportOptions).WithContext(r.Context())
	if groupBy == "provider_upstream_model" {
		population = "requests_with_provider_and_upstream_model"
		query = query.Where("target_model <> ?", "")
	}
	if groupBy == "provider" {
		population = "requests_with_provider"
	}
	if groupBy == "provider" || groupBy == "provider_upstream_model" {
		query = query.Where("target_provider <> ?", "")
	}
	group := strings.Join(groups, ", ")
	if group != "" {
		query = query.Group(group).Order(group)
	}
	query = query.Select(strings.Join(append(columns, metrics), ", ")).Limit(limit + 1)
	if err := query.Scan(&rows).Error; err != nil {
		return nil, unavailableTool
	}
	if len(rows) > limit {
		return nil, assistantToolError{"unavailable", "This breakdown exceeds the row limit. Use a shorter range or larger time bucket."}
	}
	for i := range rows {
		switch values["step"] {
		case "1h":
			rows[i].Bucket += ":00:00Z"
		case "1d":
			rows[i].Bucket += "T00:00:00Z"
		}
	}
	return map[string]any{"scope": scope, "population": population, "rows": rows, "from": filters.From.UTC().Format(time.RFC3339Nano), "to": filters.To.UTC().Format(time.RFC3339Nano), "step": step, "group_by": groupBy}, nil
}
