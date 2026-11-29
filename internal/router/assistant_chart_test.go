// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"testing"
)

func TestAssistantChartProjectedEncodings(t *testing.T) {
	source := json.RawMessage(`{"rows":[{"key":"a","secondaryKey":"p","requests":1,"errors":0},{"key":"a","secondaryKey":"p","requests":2,"errors":0},{"key":"b","secondaryKey":"q","requests":null}]}`)
	for _, kind := range assistantChartKinds {
		args := map[string]any{"source_tool_call_id": "test", "kind": kind, "title": "Requests", "x": "key", "y": "requests"}
		switch kind {
		case "scatter":
			args["x"] = "errors"
		case "heatmap":
			args["y"] = "secondaryKey"
			args["value"] = "requests"
		case "stacked_bar", "grouped_bar":
			args["series"] = "secondaryKey"
		}
		if kind != "table" && kind != "scatter" {
			args["aggregate"] = "sum"
		}
		raw, _ := json.Marshal(args)
		result, err := renderAssistantChart("requestedModels", source, raw)
		if err != nil {
			t.Fatal(kind, err)
		}
		rows := result.(assistantChartResult).Rows
		switch kind {
		case "scatter":
			if len(rows) != 2 {
				t.Fatal(kind, rows)
			}
		case "table":
			if len(rows) != 3 || rows[2]["requests"] != nil {
				t.Fatal(kind, rows)
			}
		default:
			if len(rows) != 1 || rows[0]["requests"] != float64(3) {
				t.Fatal(kind, rows)
			}
		}
	}
	for _, test := range []struct{ name, data, extra string }{
		{"requestedModels", string(source), `,"data":[999]`}, {"requestedModels", string(source), `,"filters":[{"field":"secret","op":"eq","value":1}]`},
		{"requestedModels", `{"rows":[{"requests":"3"}]}`, ""}, {"getCallerQuotaPivot", string(source), ""}, {"requestedModels", `{}`, ""},
	} {
		args := json.RawMessage(`{"source_tool_call_id":"test","kind":"bar","title":"Requests","x":"key","y":"requests"` + test.extra + "}")
		if _, err := renderAssistantChart(test.name, json.RawMessage(test.data), args); err == nil {
			t.Fatal("accepted invalid source or encoding", test.name)
		}
	}
}
