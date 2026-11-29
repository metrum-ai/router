// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
)

const maxFormTimeoutMS = 2147483647

func matrixFormBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) > 8192 {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var body any
	if op.ID == "putProjectMembership" || op.ID == "putProjectEnvironmentMembership" {
		var m adminMembershipWriteRequest
		if d.Decode(&m) != nil || !consoleResourceID.MatchString(m.UserID) || !knownProjectMembershipRole(m.Role) || (m.Status != "" && !validAccountStatus(m.Status)) {
			return nil, false
		}
		body = m
	} else {
		var g configGroupPut
		if d.Decode(&g) != nil || len(g.Targets) > maxAdminGroupTargets {
			return nil, false
		}
		if g.Strategy == nil && g.AttemptTimeoutMS == nil && len(g.Targets) == 0 {
			return nil, false
		}
		if g.Strategy != nil && !slices.Contains(supportedModelStrategies[:], *g.Strategy) {
			return nil, false
		}
		if g.AttemptTimeoutMS != nil && (*g.AttemptTimeoutMS < 0 || *g.AttemptTimeoutMS > maxFormTimeoutMS) {
			return nil, false
		}
		for _, t := range g.Targets {
			if !consoleResourceID.MatchString(t.Provider) || !consoleResourceID.MatchString(t.ModelRef) || !reflect.DeepEqual(t, GroupTargetSpec{Provider: t.Provider, ModelRef: t.ModelRef}) {
				return nil, false
			}
		}
		body = g
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return nil, false
	}
	data, err := json.Marshal(body)
	safe, e := assistantFilterText(string(data))
	return data, err == nil && e == nil && safe == string(data)
}

func (s *Service) matrixInputSchema(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry, op Operation, params map[string]string, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	_, _, err := s.inputTarget(r, sub, assistantInputRequest{Operation: op.ID, Params: params})
	if err != nil {
		return schema, err
	}
	var group ModelGroup
	var exists, canReadGroup bool
	var choices []string
	read := func(id string) bool {
		resource, ok := reg.Lookup(id)
		if !ok {
			return false
		}
		_, _, denied := s.reportsAuthorize(r, sub, resource.Object, resource.Action, true)
		return !denied
	}
	if op.ID == "putConfigGroup" || targetFormOperation(op.ID) || op.ID == "startConfigGroupShadow" {
		canReadGroup = read("getConfigGroup")
		cfg, _, err := s.assistantQuotaConfig(r)
		if err != nil {
			return schema, err
		}
		group, exists = cfg.Models[params["group"]]
		required := catalogFormFields[op.ID]
		if len(required) > 0 {
			if len(required) != len(fields) {
				return schema, invalidToolArgs
			}
			for _, name := range required {
				if !slices.Contains(fields, name) {
					return schema, invalidToolArgs
				}
			}
		}
		if len(required) > 0 || slices.Contains(fields, "targets") {
			if !read("listModelCatalog") {
				return schema, forbiddenTool
			}
			choices, err = catalogFormChoices(cfg, op.ID == "bulkConfigGroupTargets")
			if err != nil {
				return schema, err
			}
		}
		if canReadGroup && op.ID == "putConfigGroup" {
			schema.existingGroup = &exists
		}
	} else if rollbackFormOperation(op.ID) {
		if !read("listConfigSets") {
			return schema, forbiddenTool
		}
		if s.configControlPlane == nil {
			return schema, unavailableTool
		}
		if err := s.configControlPlane.WithContext(r.Context()).Model(&configSetRow{}).Where("runtime_scope = ? AND validation_status = ?", s.cfg.Server.ConfigSource.RuntimeScope, "valid").Order("created_at DESC, id DESC").Limit(200).Pluck("id", &choices).Error; err != nil {
			return schema, unavailableTool
		}
		if len(choices) == 0 {
			return schema, unavailableTool
		}
		if !slices.Equal(fields, []string{"set_id"}) {
			return schema, invalidToolArgs
		}
	} else if !slices.Contains(fields, "user_id") || !slices.Contains(fields, "role") {
		return schema, invalidToolArgs
	}
	seen := map[string]bool{}
	for _, name := range fields {
		t, ok := inputRequestType(op, name)
		if !ok || seen[name] {
			return schema, invalidToolArgs
		}
		seen[name] = true
		f := assistantFormField{Name: name, Required: true, Label: strings.ReplaceAll(name, "_", " ")}
		switch name {
		case "role", "status", "strategy":
			if t.Kind() != reflect.String {
				return schema, invalidToolArgs
			}
			f.Type = "single-choice"
			switch name {
			case "role":
				f.Choices = slices.Clone(projectMembershipRoles)
			case "status":
				f.Choices = []string{accountStatusActive, accountStatusDisabled, accountStatusSuspended, accountStatusRemoved, accountStatusArchived}
			case "strategy":
				f.Choices = supportedModelStrategies[:]
				if canReadGroup && exists {
					f.Prefill = group.Strategy
				}
			}
		case "set_id":
			if t.Kind() != reflect.String {
				return schema, invalidToolArgs
			}
			f.Type = "single-choice"
			f.Choices = choices
		case "user_id":
			if t.Kind() != reflect.String {
				return schema, invalidToolArgs
			}
			f.Type = "text"
		case "attempt_timeout_ms":
			if t.Kind() != reflect.Int {
				return schema, invalidToolArgs
			}
			lo, hi := int64(0), int64(maxFormTimeoutMS)
			f.Type = "number"
			f.Min = &lo
			f.Max = &hi
			f.Unit = "ms"
			if canReadGroup && exists {
				f.Prefill = group.AttemptTimeoutMS
			}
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
			f.Suggestion = raw
		}
		schema.Fields = append(schema.Fields, f)
	}
	for name := range suggestions {
		if !seen[name] {
			return schema, invalidToolArgs
		}
	}
	return schema, nil
}

// catalogFormFields defines the complete browser input for operations that
// require a catalog selection. Field types are checked against op.Request.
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
		if !validConsoleSegment(provider) {
			continue
		}
		for ref := range p.Models {
			if !validConsoleSegment(ref) {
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
