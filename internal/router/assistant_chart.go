// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"math"
	"slices"
	"sort"
	"strings"
)

var assistantChartKinds = []string{"bar", "grouped_bar", "stacked_bar", "line", "area", "pie", "donut", "scatter", "heatmap", "table"}
var chartAggregates = []string{"none", "count", "sum", "avg", "min", "max"}
var chartComparisons = []string{"eq", "ne", "gt", "gte", "lt", "lte"}

type chartFilter struct {
	Field string `json:"field"`
	Op    string `json:"op"`
	Value any    `json:"value"`
}
type chartEncoding struct {
	Ref       string        `json:"source_tool_call_id"`
	Kind      string        `json:"kind"`
	Title     string        `json:"title"`
	X         string        `json:"x"`
	Y         string        `json:"y"`
	Series    string        `json:"series,omitempty"`
	Value     string        `json:"value,omitempty"`
	Table     string        `json:"source_table,omitempty"`
	Aggregate string        `json:"aggregate,omitempty"`
	Filters   []chartFilter `json:"filters,omitempty"`
	Sort      string        `json:"sort,omitempty"`
	SortBy    string        `json:"sort_by,omitempty"`
	TopN      *int          `json:"topN,omitempty"`
	Columns   []string      `json:"columns,omitempty"`
}
type chartColumn struct {
	Key   string `json:"key"`
	Label string `json:"label"`
}
type assistantChartResult struct {
	Notes   []string      `json:"notes,omitempty"`
	Kind    string        `json:"kind"`
	Title   string        `json:"title"`
	Columns []chartColumn `json:"columns"`
	Rows    []chartRow    `json:"rows"`
	X       string        `json:"x"`
	Y       string        `json:"y"`
	Series  string        `json:"series,omitempty"`
	Value   string        `json:"value,omitempty"`
}

func assistantChartDefinition() map[string]any {
	str := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	enum := func(values []string) any { return map[string]any{"type": "string", "enum": values} }
	props := map[string]any{"source_tool_call_id": str, "kind": enum(assistantChartKinds), "title": str, "x": str, "y": str, "series": str, "value": str, "source_table": enum([]string{"byProvider", "byGroup"}), "aggregate": enum(chartAggregates), "sort": enum([]string{"asc", "desc"}), "topN": map[string]any{"type": "integer", "minimum": 1, "maximum": 500}, "columns": map[string]any{"type": "array", "items": str, "maxItems": 16, "uniqueItems": true}}
	props["sort_by"] = enum([]string{"x", "measure"})
	props["filters"] = map[string]any{"type": "array", "maxItems": 8, "items": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"field", "op", "value"}, "properties": map[string]any{"field": str, "op": enum(chartComparisons), "value": map[string]any{"type": []string{"string", "number", "boolean"}}}}}
	for field, description := range map[string]string{
		"source_tool_call_id": "Reference returned by the successful source read in this run.",
		"x":                   "Category or time field. For a numeric scatter plot, the horizontal measure.",
		"y":                   "Numeric measure, or the second category for a heatmap.",
		"value":               "Numeric cell measure for a heatmap.",
		"series":              "Optional category within the x grouping.",
		"aggregate":           "Reduction within each x/series group. With none, each source record is one point.",
		"source_table":        "Named row set when a report has multiple tables.",
		"sort":                "Direction for ranking by numeric measure. Omit to preserve source order, including chronological usage buckets.",
		"sort_by":             "Use x for categories or UTC buckets and measure for numeric values. Set sort to asc or desc when specifying sort_by, or omit both to preserve source order. With topN, sort defaults to desc.",
		"topN":                "Maximum number of output points after sorting. Omit for the whole population.",
	} {
		// Copy the schema: string fields share a template.
		property := maps.Clone(props[field].(map[string]any))
		property["description"] = description
		props[field] = property
	}
	return map[string]any{"type": "function", "function": map[string]any{"name": "render_chart", "description": "Draw a chart or table from a previous authorized read. Encodings use source field names. Supply filters only for a requested subset. Quota bars label unlimited keys alongside finite balances. The host supplies all data.", "parameters": map[string]any{"type": "object", "properties": props, "required": []string{"source_tool_call_id", "kind", "title", "x", "y"}, "additionalProperties": false}}}
}

func renderAssistantChart(sourceName string, source any, args json.RawMessage) (any, error) {
	var e chartEncoding
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if len(args) > 8192 || dec.Decode(&e) != nil || dec.Decode(new(any)) != io.EOF || strings.TrimSpace(e.Ref) == "" || len(e.Ref) > 128 || strings.TrimSpace(e.Title) == "" || len([]rune(e.Title)) > 128 || !slices.Contains(assistantChartKinds, e.Kind) {
		return nil, invalidToolArgs
	}
	d, err := chartSource(sourceName, source, e.Table)
	if err != nil {
		return nil, err
	}
	// List only fields declared by the reviewed source schema. Row values and
	// model-supplied field names must never enter a diagnostic.
	for _, field := range []string{e.X, e.Y, e.Series, e.Value} {
		if field != "" && d.fields[field] == "" && !(e.Aggregate == "count" && field == "count") {
			return nil, assistantToolError{"invalid-arguments", "Use fields from this source: " + strings.Join(slices.Sorted(maps.Keys(d.fields)), ", ") + ". Keep the requested measure and grouping."}
		}
	}
	if e.Aggregate == "" {
		e.Aggregate = "none"
	}
	if !slices.Contains(chartAggregates, e.Aggregate) || len(e.Filters) > 8 || len(e.Columns) > 16 || len(d.rows) > 10000 || (e.TopN != nil && (*e.TopN < 1 || *e.TopN > 500)) || (e.Sort != "" && e.Sort != "asc" && e.Sort != "desc") {
		return nil, invalidToolArgs
	}
	if e.TopN != nil && e.Sort == "" {
		e.Sort = "desc"
	}
	if e.SortBy != "" && e.SortBy != "measure" && e.SortBy != "x" {
		return nil, invalidToolArgs
	}
	if e.SortBy != "" && e.Sort == "" {
		return nil, assistantToolError{"invalid-arguments", "Set sort to asc or desc with sort_by, or omit both to preserve source order. Retry render_chart with the same source reference."}
	}
	measure := e.Y
	dims := []string{e.X}
	if e.Kind == "heatmap" {
		measure = e.Value
		dims = append(dims, e.Y)
	} else if e.Value != "" {
		return nil, invalidToolArgs
	}
	if e.Series != "" {
		if !slices.Contains([]string{"bar", "line", "area", "grouped_bar", "stacked_bar", "scatter", "table"}, e.Kind) {
			return nil, invalidToolArgs
		}
		dims = append(dims, e.Series)
	}
	if (e.Kind == "grouped_bar" || e.Kind == "stacked_bar") && e.Series == "" {
		return nil, invalidToolArgs
	}
	if e.Aggregate == "count" {
		if measure != "count" {
			return nil, invalidToolArgs
		}
		d.fields["count"] = "rows"
	}
	numeric := func(k string) bool { return d.fields[k] != "" && d.fields[k] != "category" }
	if e.Kind == "scatter" && (!numeric(e.X) || e.Aggregate != "none") {
		return nil, invalidToolArgs
	}
	if e.Kind == "heatmap" && (numeric(e.X) || numeric(e.Y)) {
		return nil, invalidToolArgs
	}
	if e.Series != "" && numeric(e.Series) {
		return nil, invalidToolArgs
	}
	if !numeric(measure) && !(e.Kind == "table" && e.Aggregate == "none") {
		return nil, invalidToolArgs
	}
	keys := append(slices.Clone(dims), measure)
	if len(e.Columns) > 0 {
		if e.Kind != "table" || e.Aggregate != "none" {
			return nil, invalidToolArgs
		}
		for _, k := range e.Columns {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	seen := map[string]bool{}
	out := assistantChartResult{Kind: e.Kind, Title: e.Title, X: e.X, Y: e.Y, Series: e.Series, Value: e.Value, Rows: []chartRow{}}
	for _, k := range keys {
		if d.fields[k] == "" || seen[k] {
			return nil, invalidToolArgs
		}
		seen[k] = true
		label := k
		if sourceName == "getCallerQuotaPivot" && k == "remainingRequests" {
			label = "Daily requests remaining"
			switch e.Aggregate {
			case "sum":
				label = "Sum of finite daily requests remaining"
			case "avg":
				label = "Mean finite daily requests remaining"
			case "min":
				label = "Minimum finite daily requests remaining"
			case "max":
				label = "Maximum finite daily requests remaining"
			}
		}
		out.Columns = append(out.Columns, chartColumn{k, label})
	}
	for _, f := range e.Filters {
		if d.fields[f.Field] == "" || f.Field == "count" || !slices.Contains(chartComparisons, f.Op) || !chartPrimitive(f.Value) {
			return nil, invalidToolArgs
		}
		if f.Op != "eq" && f.Op != "ne" && !numeric(f.Field) {
			return nil, invalidToolArgs
		}
		if numeric(f.Field) {
			if _, ok := chartNumber(f.Value); !ok {
				return nil, invalidToolArgs
			}
		}
	}
	type group struct {
		index, n int
		value    float64
	}
	groups := map[string]*group{}
	unit := ""
	for _, row := range d.rows {
		matches := true
		for _, f := range e.Filters {
			if !chartMatches(row[f.Field], f) {
				matches = false
				break
			}
		}
		if !matches {
			continue
		}
		// Preserve non-numeric quota states beside the plot, even when a user
		// has both finite and unlimited keys. Only label matching scoped rows.
		if sourceName == "getCallerQuotaPivot" && measure == "remainingRequests" {
			user, _ := row["user"].(string)
			key, _ := row["callerKey"].(string)
			if key != "" {
				identity := key
				if user != "" {
					identity = user + " / " + key
				}
				switch {
				case row["unlimited"] == true:
					out.Notes = append(out.Notes, identity+" — Unlimited")
				case row[measure] == nil:
					out.Notes = append(out.Notes, identity+" — No daily request limit")
				default:
					if n, ok := chartNumber(row[measure]); ok && n == 0 {
						out.Notes = append(out.Notes, identity+" — 0 daily requests remaining")
					}
				}
			}
		}
		projected := chartRow{}
		for _, k := range keys {
			v := row[k]
			if v != nil && !chartPrimitive(v) {
				return nil, invalidToolArgs
			}
			projected[k] = v
		}
		if e.Aggregate == "count" {
			projected[measure] = json.Number("1")
		}
		if e.Kind != "table" {
			missing := false
			for _, k := range dims {
				if projected[k] == nil {
					missing = true
				}
			}
			if missing {
				continue
			}
		}
		v, ok := chartNumber(projected[measure])
		if numeric(measure) && !ok {
			if projected[measure] != nil {
				return nil, invalidToolArgs
			}
			if e.Kind != "table" || e.Aggregate != "none" {
				continue
			}
		}
		if e.Kind == "scatter" {
			if _, ok := chartNumber(row[e.X]); !ok {
				continue
			}
		}
		if (e.Kind == "pie" || e.Kind == "donut") && v < 0 {
			return nil, invalidToolArgs
		}
		if d.fields[measure] == "dynamic" && (e.Kind != "table" || e.Aggregate != "none") {
			u, ok := row["unit"].(string)
			if !ok || u == "" || unit != "" && u != unit {
				return nil, invalidToolArgs
			}
			unit = u
		}
		if e.Aggregate == "none" {
			out.Rows = append(out.Rows, projected)
			continue
		}
		groupKey := make([]any, len(dims))
		for i, k := range dims {
			groupKey[i] = row[k]
		}
		encoded, _ := json.Marshal(groupKey)
		key := string(encoded)
		g := groups[key]
		if g == nil {
			groups[key] = &group{len(out.Rows), 1, v}
			out.Rows = append(out.Rows, projected)
			continue
		}
		g.n++
		switch e.Aggregate {
		case "count", "sum", "avg":
			g.value += v
		case "min":
			g.value = min(g.value, v)
		case "max":
			g.value = max(g.value, v)
		}
	}
	for _, g := range groups {
		v := g.value
		if e.Aggregate == "avg" {
			v /= float64(g.n)
		}
		if math.IsInf(v, 0) {
			return nil, invalidToolArgs
		}
		out.Rows[g.index][measure] = v
	}
	if e.Sort != "" {
		field := measure
		if e.SortBy == "x" {
			field = e.X
		}
		sort.SliceStable(out.Rows, func(i, j int) bool {
			a, b := out.Rows[i][field], out.Rows[j][field]
			if a == nil || b == nil {
				return b == nil && a != nil
			}
			cmp := chartCompare(a, b)
			if e.Sort == "desc" {
				return cmp > 0
			}
			return cmp < 0
		})
	}
	if e.TopN != nil && len(out.Rows) > *e.TopN {
		out.Rows = out.Rows[:*e.TopN]
	}
	if len(out.Rows) > 500 {
		return nil, invalidToolArgs
	}
	return out, nil
}
func chartPrimitive(v any) bool {
	switch v.(type) {
	case json.Number, string, bool:
		return true
	}
	return false
}
func chartNumber(v any) (float64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		f, ok := v.(float64)
		return f, ok
	}
	f, err := n.Float64()
	return f, err == nil && !math.IsInf(f, 0)
}
func chartCompare(a, b any) int {
	if x, ok := chartNumber(a); ok {
		if y, ok := chartNumber(b); ok {
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
			return 0
		}
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return bytes.Compare(x, y)
}
func chartMatches(v any, f chartFilter) bool {
	if v == nil {
		return false
	}
	cmp := chartCompare(v, f.Value)
	switch f.Op {
	case "eq":
		return cmp == 0
	case "ne":
		return cmp != 0
	case "lt":
		return cmp < 0
	case "lte":
		return cmp <= 0
	case "gt":
		return cmp > 0
	default:
		return cmp >= 0
	}
}
