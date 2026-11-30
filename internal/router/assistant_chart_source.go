// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"slices"
)

type chartRow map[string]any
type chartFields map[string]string
type chartDataset struct {
	fields chartFields
	rows   []chartRow
}

// The only source is the filtered result of the current run's aggregate read.
func chartSource(name string, source any) (chartDataset, error) {
	raw, ok := source.(json.RawMessage)
	if !ok || !slices.Contains(assistantAggregateReads, name) || len(raw) > assistantReadBytes || !json.Valid(raw) {
		return chartDataset{}, errAssistantInput
	}
	var doc struct {
		Rows []chartRow `json:"rows"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&doc) != nil || doc.Rows == nil || len(doc.Rows) > 25 {
		return chartDataset{}, errAssistantInput
	}
	fields := chartFields{"key": "category", "secondaryKey": "category", "requests": "requests", "errors": "errors", "fallbacks": "fallbacks", "inputTokens": "tokens", "outputTokens": "tokens", "totalTokens": "tokens", "costUsd": "USD", "avgLatencyMs": "ms"}
	for _, row := range doc.Rows {
		for key, kind := range fields {
			v := row[key]
			if v == nil {
				continue
			}
			if kind == "category" {
				if _, ok := v.(string); !ok {
					return chartDataset{}, errAssistantInput
				}
			} else if _, ok := chartNumber(v); !ok {
				return chartDataset{}, errAssistantInput
			}
		}
	}
	return chartDataset{fields, doc.Rows}, nil
}
