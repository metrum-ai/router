// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
)

// Read only aggregate columns. Per-request content, addresses and credential
// fields are never part of the projection.
type assistantUsageBucket struct {
	Bucket     string  `json:"bucket,omitempty"`
	Provider   string  `json:"provider,omitempty"`
	ModelGroup string  `json:"modelGroup,omitempty"`
	CallerKey  string  `json:"callerKey,omitempty"`
	Requests   int64   `json:"requests"`
	Errors     int64   `json:"errors"`
	Tokens     int64   `json:"tokens"`
	SpendUSD   float64 `json:"spendUsd"`
}

func assistantUsageDefinition() map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name": "getUsageBreakdown", "description": "Read authorized request counts, error counts, token totals and spend in USD. Use provider_model for model group and provider totals over time, or caller for total usage by caller key. Use the returned source_tool_call_id with render_chart.",
		"parameters": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"since":    map[string]any{"type": "string", "description": "Relative range, for example 24h or 168h."},
			"step":     map[string]any{"type": "string", "enum": []string{"1h", "1d", "total"}},
			"group_by": map[string]any{"type": "string", "enum": []string{"provider_model", "caller"}},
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
	for k := range values {
		if k != "since" && k != "step" && k != "group_by" {
			return nil, invalidToolArgs
		}
	}
	req := r.Clone(r.Context())
	q := url.Values{}
	if since, ok := values["since"]; ok {
		if since == "" {
			return nil, invalidToolArgs
		}
		q.Set("since", since)
	}
	req.URL.RawQuery = q.Encode()
	_, _, deniedGlobal := s.reportsAuthorize(req, sub, authzObjectAdminReports, authzActionRead, true)
	w := httptest.NewRecorder()
	filters, ok := s.parseAdminReportFilters(w, req, false, sub, !deniedGlobal)
	if !ok {
		return nil, invalidToolArgs
	}
	if !s.requireAdminReportUsageStore(w) {
		return nil, unavailableTool
	}

	// Both identifiers and group expressions below come only from these enums.
	group, projection := "", ""
	switch values["group_by"] {
	case "", "provider_model":
		group = "target_provider, resolved_group"
		projection = "target_provider AS provider, resolved_group AS model_group"
	case "caller":
		group = "caller_id"
		projection = "caller_id AS caller_key"
	default:
		return nil, invalidToolArgs
	}
	switch values["step"] {
	case "1h":
		group = "substr(ts, 1, 13), " + group
		projection = "substr(ts, 1, 13) AS bucket, " + projection
	case "1d":
		group = "substr(ts, 1, 10), " + group
		projection = "substr(ts, 1, 10) AS bucket, " + projection
	case "", "total":
	default:
		return nil, invalidToolArgs
	}
	const metrics = ", COUNT(*) AS requests, SUM(CASE WHEN status >= 400 THEN 1 ELSE 0 END) AS errors, COALESCE(SUM(total_tokens),0) AS tokens, COALESCE(SUM(total_cost_usd),0) AS spend_usd"
	rows := make([]assistantUsageBucket, 0)
	limit := min(filters.Limit, assistantKeyMaxRows)
	query := s.usage.usageRowsQuery(filters.UsageReportOptions).WithContext(r.Context()).Select(projection + metrics).Group(group).Order(group).Limit(limit + 1)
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
	return map[string]any{"rows": rows}, nil
}
