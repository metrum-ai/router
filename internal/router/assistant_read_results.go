// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import "encoding/json"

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
	}
	fields["source_tool_call_id"] = ref
	results[id] = assistantChartRead{name, json.RawMessage(safe)}
	return fields, nil
}
