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
	if op.ID == "putProjectMembership" {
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
	if op.ID == "putConfigGroup" {
		read := func(id string) bool {
			resource, ok := reg.Lookup(id)
			if !ok {
				return false
			}
			_, _, denied := s.reportsAuthorize(r, sub, resource.Object, resource.Action, true)
			return !denied
		}
		canReadGroup = read("getConfigGroup")
		cfg, _, err := s.assistantQuotaConfig(r)
		if err != nil {
			return schema, err
		}
		group, exists = cfg.Models[params["group"]]
		if slices.Contains(fields, "targets") {
			if !read("listModelCatalog") {
				return schema, forbiddenTool
			}
			for provider, p := range cfg.Provider {
				for ref := range p.Models {
					if consoleResourceID.MatchString(provider) && consoleResourceID.MatchString(ref) {
						choice := provider + "/" + ref
						if len(choice) > 256 {
							continue
						}
						if len(choices) == 1024 {
							return schema, unavailableTool
						}
						choices = append(choices, choice)
					}
				}
			}
			slices.Sort(choices)
		}
		if canReadGroup {
			schema.existingGroup = &exists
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
