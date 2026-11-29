// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
)

func validTrainingHash(v string) bool {
	if len(v) != 64 {
		return false
	}
	_, err := hex.DecodeString(v)
	return err == nil
}

func trainingInputSchema(op Operation, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	if len(suggestions) != 0 || len(fields) > 6 {
		return schema, invalidToolArgs
	}
	for _, name := range []string{"task_hash", "task_success", "schema_valid", "quality"} {
		if !slices.Contains(fields, name) {
			return schema, invalidToolArgs
		}
	}
	seen := map[string]bool{}
	for _, name := range fields {
		if _, ok := inputRequestType(op, name); !ok || seen[name] {
			return schema, invalidToolArgs
		}
		seen[name] = true
		f := assistantFormField{Name: name, Required: true}
		switch name {
		case "task_hash":
			f.Type, f.Label = "text", "Task SHA-256"
		case "task_success":
			f.Type, f.Label = "boolean", "Task succeeded"
		case "schema_valid":
			f.Type, f.Label = "boolean", "Schema valid"
		case "quality", "seed":
			low, high := int64(0), int64(1)
			f.Type, f.Label = "number", "Quality"
			if name == "seed" {
				high = (1 << 53) - 1
				low = -high
				f.Label = "Seed"
			}
			f.Min, f.Max = &low, &high
		case "expected_final":
			f.Type, f.Label = "single-choice", "Expected final choice"
			f.Choices = []string{"A", "B", "C", "D", "E", "F", "G", "H", "I", "J"}
		default:
			return schema, invalidToolArgs
		}
		schema.Fields = append(schema.Fields, f)
	}
	return schema, nil
}

// Decode the same bounded scalar subset at proposal creation and approval restore.
// Expected tool calls can carry arbitrary content and have no form representation.
func trainingFormBody(raw json.RawMessage) (json.RawMessage, bool) {
	var v struct {
		Version string   `json:"version"`
		Backend string   `json:"backend"`
		Hash    string   `json:"task_hash"`
		Success *bool    `json:"task_success"`
		Valid   *bool    `json:"schema_valid"`
		Quality *float64 `json:"quality"`
		Seed    int64    `json:"seed,omitempty"`
		Final   string   `json:"expected_final,omitempty"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 1024 || d.Decode(&v) != nil || d.Decode(&struct{}{}) != io.EOF ||
		v.Version != "router-outcome-v1" || v.Backend != "acme-support-v1" || !validTrainingHash(v.Hash) ||
		v.Success == nil || v.Valid == nil || v.Quality == nil || *v.Quality < 0 || *v.Quality > 1 ||
		v.Seed <= -(1<<53) || v.Seed >= 1<<53 || (v.Final != "" && (len(v.Final) != 1 || v.Final[0] < 'A' || v.Final[0] > 'J')) {
		return nil, false
	}
	b, err := json.Marshal(v)
	return b, err == nil
}
