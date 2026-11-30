// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
)

func catalogInputOperation(id string) bool {
	return targetFormOperation(id) || rollbackFormOperation(id) || id == "startConfigGroupShadow"
}

func (s *Service) catalogReadAllowed(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry, id string) bool {
	readID := "listModelCatalog"
	if rollbackFormOperation(id) {
		readID = "listConfigSets"
	}
	op, ok := reg.Lookup(readID)
	if !ok {
		return false
	}
	_, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true)
	return !denied
}

func (s *Service) catalogInputSchema(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry, op Operation, params map[string]string, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	if _, _, err := s.inputTarget(r, sub, assistantInputRequest{Operation: op.ID, Params: params}); err != nil {
		return schema, err
	}
	if !s.catalogReadAllowed(r, sub, reg, op.ID) {
		return schema, forbiddenTool
	}
	required := catalogFormFields[op.ID]
	var choices []string
	if rollbackFormOperation(op.ID) {
		required = []string{"set_id"}
		if err := s.configControlPlane.WithContext(r.Context()).Model(&configSetRow{}).Where("runtime_scope = ? AND validation_status = ?", s.cfg.Server.ConfigSource.RuntimeScope, "valid").Order("created_at DESC, id DESC").Limit(200).Pluck("id", &choices).Error; err != nil {
			return schema, err
		}
	} else {
		cfg, _, err := s.assistantQuotaConfig(r)
		if err != nil {
			return schema, err
		}
		choices, err = catalogFormChoices(cfg, op.ID == "bulkConfigGroupTargets")
		if err != nil {
			return schema, err
		}
	}
	if len(fields) != len(required) || len(choices) == 0 {
		return schema, invalidToolArgs
	}
	for _, name := range required {
		if !slices.Contains(fields, name) {
			return schema, invalidToolArgs
		}
	}
	for name := range suggestions {
		if !slices.Contains(fields, name) {
			return schema, invalidToolArgs
		}
	}
	for _, name := range fields {
		t, ok := inputRequestType(op, name)
		if !ok {
			return schema, invalidToolArgs
		}
		f := assistantFormField{Name: name, Label: strings.ReplaceAll(name, "_", " "), Required: true}
		switch name {
		case "set_id":
			if t.Kind() != reflect.String {
				return schema, invalidToolArgs
			}
			f.Type, f.Choices = "single-choice", choices
		case "model_ref":
			if t.Kind() != reflect.String || len(choices) == 0 {
				return schema, invalidToolArgs
			}
			f.Type = "single-choice"
			f.Label = "Catalog provider and model"
			f.Choices = choices
		case "sample_rate", "max_requests":
			lo, hi := int64(1), int64(100000)
			if name == "sample_rate" {
				if t.Kind() != reflect.Float64 {
					return schema, invalidToolArgs
				}
				lo, hi = 0, 1
			} else if t.Kind() != reflect.Int64 {
				return schema, invalidToolArgs
			}
			f.Type = "number"
			f.Min = &lo
			f.Max = &hi
		case "target":
			if t != reflect.TypeOf(GroupTargetSpec{}) || len(choices) == 0 {
				return schema, invalidToolArgs
			}
			f.Type = "single-choice"
			f.Choices = choices
		case "changes":
			if t != reflect.TypeOf([]configAdminBulkTargetChange{}) || len(choices) == 0 {
				return schema, invalidToolArgs
			}
			f.Type = "multi-choice"
			f.Choices = choices
		case "targets":
			if t != reflect.TypeOf([]GroupTargetSpec{}) || len(choices) == 0 {
				return schema, invalidToolArgs
			}
			f.Type = "multi-choice"
			f.Choices = choices

		default:
			return schema, invalidToolArgs
		}
		if raw, ok := suggestions[name]; ok {
			if _, code := f.value(raw); code != "" {
				return schema, invalidToolArgs
			}
			f.Suggestion = slices.Clone(raw)
		}
		schema.Fields = append(schema.Fields, f)
	}
	return schema, nil
}

var catalogFormFields = map[string][]string{
	"addConfigGroupTarget":       {"target"},
	"replaceConfigGroupTargets":  {"targets"},
	"validateConfigGroupTargets": {"targets"},
	"bulkConfigGroupTargets":     {"changes"},
	"startConfigGroupShadow":     {"model_ref", "sample_rate", "max_requests"},
}

func catalogFormChoices(cfg *Config, bulk bool) ([]string, error) {
	var choices []string
	for provider, p := range cfg.Provider {
		if !validCatalogSegment(provider) {
			continue
		}
		for ref := range p.Models {
			if !validCatalogSegment(ref) {
				continue
			}
			choice := provider + "/" + ref
			if bulk {
				if len(choice) > 256-len("remove ") {
					continue
				}
				choices = append(choices, "add "+choice, "remove "+choice)
			} else if len(choice) <= 256 {
				choices = append(choices, choice)
			}
			if len(choices) > 1024 {
				return nil, unavailableTool
			}
		}
	}
	slices.Sort(choices)
	return choices, nil
}
