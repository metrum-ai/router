// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package structuredfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

var invalidExport = errors.New("invalid structured export")

// Export projects a machine API report summary or provider list into its
// output-only file schema. Source errors and field values stay private.
func Export(kind string, data []byte) ([]byte, error) {
	s := definitions[kind]
	v, err := exportJSON(s, data)
	if err != nil {
		return nil, err
	}
	source, _ := v.(map[string]any)
	var records []any
	switch kind {
	case "ReportSummary":
		summary, _ := source["summary"].(map[string]any)
		body := map[string]any{}
		for field := range s.Properties["records"].Items.Properties["body"].Properties {
			if count, ok := summary[field]; ok {
				body[field] = count
			}
		}
		records = []any{exportRecord("summary", body)}
	case "ProviderConfiguration":
		providers, ok := source["providers"].([]any)
		if !ok || len(providers) > MaxRecords {
			return nil, invalidExport
		}
		records = make([]any, 0, len(providers))
		seen := map[string]bool{}
		for _, row := range providers {
			entry, _ := row.(map[string]any)
			id, ok := entry["id"].(string)
			if !ok || seen[id] {
				return nil, invalidExport
			}
			seen[id] = true
			provider, _ := entry["provider"].(map[string]any)
			rawModels, exists := provider["models"]
			models, ok := rawModels.(map[string]any)
			// A nil model map from listProviders is encoded as JSON null.
			if !exists || (rawModels != nil && !ok) {
				return nil, invalidExport
			}
			records = append(records, exportRecord(id, map[string]any{"dialect": provider["dialect"], "model_count": int64(len(models))}))
		}
	default:
		return nil, invalidExport
	}
	envelope := map[string]any{"apiVersion": "metrum.ai/router/v1", "kind": kind, "records": records}
	if err := s.validate(envelope, "document"); err != nil {
		return nil, invalidExport
	}
	output, err := json.Marshal(envelope)
	if err != nil || len(output) > MaxFileBytes {
		return nil, invalidExport
	}
	return output, nil
}

func exportRecord(id string, body map[string]any) map[string]any {
	return map[string]any{"id": id, "action": "export", "body": body}
}

// ValidateExport checks an already projected JSON download against its output schema.
func ValidateExport(kind string, data []byte) error {
	s := definitions[kind]
	v, err := exportJSON(s, data)
	if err != nil {
		return err
	}
	if s.validate(v, "document") != nil {
		return invalidExport
	}
	return nil
}

func exportJSON(s *schema, data []byte) (any, error) {
	if s == nil || !s.ReadOnly || len(data) > MaxFileBytes || !utf8.Valid(data) || !json.Valid(data) {
		return nil, invalidExport
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	v, err := jsonValue(d, 0)
	if err != nil {
		return nil, invalidExport
	}
	return v, nil
}
