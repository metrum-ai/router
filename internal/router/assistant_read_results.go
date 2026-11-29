// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"maps"
	"slices"
)

type assistantChartRead struct {
	name string
	data json.RawMessage
}

// A run owns its result map. Only successfully projected and filtered reads
// enter the map, and each reference names the corresponding AG-UI tool call.
func rememberAssistantRead(results map[string]assistantChartRead, id, name string, result any) (map[string]json.RawMessage, error) {
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > assistantModelBytes {
		return nil, internalToolError
	}
	safe, err := assistantFilterText(string(raw))
	if err != nil || !json.Valid([]byte(safe)) {
		return nil, internalToolError
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(safe), &fields) != nil || fields == nil {
		fields = map[string]json.RawMessage{"rows": json.RawMessage(safe)}
	}
	ref, err := json.Marshal(id)
	if err != nil {
		return nil, internalToolError
	}
	// Describe the host presentation to the model without adding fields to
	// the strict browser DTO or to the cached source used for later charts.
	switch {
	case name == "getAdminReportSummary":
		fields["console_view"] = json.RawMessage(`"summary"`)
	case name == "chart_metrics":
		fields["console_view"] = json.RawMessage(`"chart"`)
	case name == "getCallerQuotaPivot" || assistantKeyOperation(name) || assistantIncidentOperation(name) || assistantRegistryReadOperation(name):
		fields["console_view"] = json.RawMessage(`"table"`)
		compactAssistantTable(fields)
	}
	fields["source_tool_call_id"] = ref
	results[id] = assistantChartRead{name, json.RawMessage(safe)}
	return fields, nil
}

// Encode consecutive rows with identical keys as a header and positional cells.
// Separate blocks preserve absent fields, explicit nulls, and source row order.
func compactAssistantTable(fields map[string]json.RawMessage) {
	raw := fields["rows"]
	if len(raw) < 1024 || fields["table_blocks"] != nil {
		return
	}
	var rows []map[string]json.RawMessage
	if json.Unmarshal(raw, &rows) != nil {
		return
	}
	type block struct {
		Columns []string            `json:"columns"`
		Rows    [][]json.RawMessage `json:"rows"`
	}
	var blocks []block
	for _, row := range rows {
		if row == nil {
			return
		}
		columns := slices.Sorted(maps.Keys(row))
		if len(blocks) == 0 || !slices.Equal(blocks[len(blocks)-1].Columns, columns) {
			blocks = append(blocks, block{Columns: columns})
		}
		cells := make([]json.RawMessage, len(columns))
		for i, key := range columns {
			cells[i] = row[key]
		}
		b := &blocks[len(blocks)-1]
		b.Rows = append(b.Rows, cells)
	}
	encoded, err := json.Marshal(blocks)
	if err == nil && len(encoded)+len("table_blocks") < len(raw)+len("rows") {
		delete(fields, "rows")
		fields["table_blocks"] = encoded
	}
}
