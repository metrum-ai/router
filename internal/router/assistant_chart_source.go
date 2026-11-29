// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
)

var chartFieldName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]{0,63}$`)

type chartRow map[string]any
type chartFields map[string]string // category, numeric unit, or dynamic (chart_metrics).
type chartDataset struct {
	fields chartFields
	rows   []chartRow
}

func chartSource(name string, source any, table string) (chartDataset, error) {
	var d chartDataset
	raw, err := json.Marshal(source)
	if err != nil || len(raw) > 2<<20 {
		return d, invalidToolArgs
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if dec.Decode(&doc) != nil {
		return d, invalidToolArgs
	}
	key := "rows"
	categories := ""
	d.fields = chartFields{}
	switch name {
	case "getUsageBreakdown":
		categories = "bucket provider modelGroup callerKey"
		d.fields = chartFields{"requests": "requests", "errors": "errors", "spendUsd": "USD", "tokens": "tokens"}
	case "getCallerQuotaPivot":
		categories = "user callerKey status source scope unlimited"
		d.fields = chartFields{"dailyRequestLimit": "requests/day", "remainingRequests": "requests/day", "dailyTokenLimit": "tokens/day", "monthlyRequestLimit": "requests/month", "monthlyTokenLimit": "tokens/month", "lifetimeTokenLimit": "tokens"}
	case "listPolicySets":
		categories = "id name status"
		d.fields = chartFields{"version": "version"}
	case "getSecurityEvents":
		key = "events"
		categories = "timeUtc status outcome"
	case "listRequests", "getRequest":
		key = "requests"
		categories = "timeUtc status requestId"
		d.fields = chartFields{"latencyMs": "ms", "tokens": "tokens"}
	case "listCallers", "listAdminClients", "getAdminClient", "getAdminClientAccessReview", "getCallerQuota":
		categories = "id kind owner project environment status created expiry lastUsed groups honeytoken"
	case "getAdminReportSummary":
		if table != "byProvider" && table != "byGroup" {
			return d, invalidToolArgs
		}
		key = table
		categories = "key"
		d.fields = chartFields{"requests": "requests", "errors": "errors", "tokens": "tokens", "inputTokens": "tokens", "outputTokens": "tokens", "totalTokens": "tokens", "costUsd": "USD", "totalCostUsd": "USD", "fallbacks": "fallbacks"}
	case "chart_metrics":
		categories = "x series unit"
		d.fields = chartFields{"y": "dynamic"}
	default:
		if assistantOperationPolicies[name].Class != assistantRead {
			return d, invalidToolArgs
		}
		// The registry projection supplies this schema alongside already-redacted rows.
		// Never infer chartable columns from arbitrary keys in a row or tool arguments.
		columns, ok := doc["schema"].([]any)
		if !ok || len(columns) == 0 || len(columns) > 64 {
			return d, invalidToolArgs
		}
		for _, c := range columns {
			column, _ := c.(map[string]any)
			key, _ := column["key"].(string)
			if !chartFieldName.MatchString(key) || d.fields[key] != "" || key == "count" {
				return d, invalidToolArgs
			}
			switch column["type"] {
			case "string", "boolean", "category":
				d.fields[key] = "category"
			case "number", "integer":
				unit, _ := column["unit"].(string)
				if unit == "" {
					unit = key
				}
				d.fields[key] = unit
			default:
				return d, invalidToolArgs
			}
		}
	}
	if table != "" && name != "getAdminReportSummary" {
		return d, invalidToolArgs
	}
	for _, k := range strings.Fields(categories) {
		d.fields[k] = "category"
	}
	if name == "chart_metrics" {
		series, ok := doc["series"].([]any)
		if !ok {
			return d, invalidToolArgs
		}
		for _, s := range series {
			obj, _ := s.(map[string]any)
			points, ok := obj["points"].([]any)
			if !ok {
				return d, invalidToolArgs
			}
			for _, p := range points {
				point, _ := p.(map[string]any)
				d.rows = append(d.rows, chartRow{"x": point["x"], "y": point["y"], "series": obj["name"], "unit": obj["unit"]})
			}
		}
		return d, nil
	}
	rows, ok := doc[key].([]any)
	if name == "getRequest" {
		rows = []any{doc}
		ok = true
	}
	if !ok && doc[key] != nil {
		return d, invalidToolArgs
	}
	if _, present := doc[key]; !present && name != "getRequest" {
		return d, invalidToolArgs
	}
	for _, item := range rows {
		obj, ok := item.(map[string]any)
		if !ok {
			return d, invalidToolArgs
		}
		row := chartRow{}
		for k := range d.fields {
			row[k] = obj[k]
		}
		if name == "getCallerQuotaPivot" {
			bounds, _ := obj["bounds"].([]any)
			for _, b := range bounds {
				bound, _ := b.(map[string]any)
				dim, _ := bound["dimension"].(string)
				k := map[string]string{"day.tokens": "dailyTokenLimit", "month.requests": "monthlyRequestLimit", "month.tokens": "monthlyTokenLimit", "lifetime_tokens": "lifetimeTokenLimit"}[dim]
				if k != "" {
					row[k] = bound["amount"]
				}
			}
			if row["unlimited"] == true {
				for k, unit := range d.fields {
					if unit != "category" {
						row[k] = nil
					}
				}
			}
		}
		d.rows = append(d.rows, row)
	}
	return d, nil
}
