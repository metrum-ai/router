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
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

func partialConfigOperation(id string) bool { return id == "putProject" || id == "putRetentionPolicy" }
func partialProjectDomain(sub adminAuthSubject, id, project string) bool {
	return id != "putProject" || sub.domain == AdminGlobalDomain || sub.domain == normalizeAccountID(project)
}

func (s *Service) partialReadAllowed(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry, id string) bool {
	readID := "getConfigSet" // Retention status reports do not expose the class declarations.
	if id == "putProject" {
		if strings.Contains(sub.domain, "/") {
			return false
		}
		readID = "getProject"
	}
	op, ok := reg.Lookup(readID)
	if !ok {
		return false
	}
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true); denied {
		return false
	}
	for _, check := range op.ChecksFor(nil) {
		if _, _, denied := s.reportsAuthorize(r, sub, check.Object, check.Action, true); denied {
			return false
		}
	}
	return true
}

type partialConfigForm struct {
	project   *adminProjectWriteRequest
	retention *adminRetentionWriteRequest
}

// Work from the unexpanded document. Environment references must survive unrelated edits.
func (s *Service) partialConfigSchema(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry, op Operation, params map[string]string, names []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	if !s.partialReadAllowed(r, sub, reg, op.ID) || !partialProjectDomain(sub, op.ID, params["project"]) {
		return schema, forbiddenTool
	}
	if _, _, err := s.inputTarget(r, sub, assistantInputRequest{Operation: op.ID, Params: params}); err != nil {
		return schema, err
	}
	raw, err := LoadActiveCanonicalYAML(s.configControlPlane.WithContext(r.Context()), s.cfg.Server.ConfigSource.RuntimeScope)
	if err != nil {
		return schema, unavailableTool
	}
	var cfg Config
	if yaml.Unmarshal(raw, &cfg) != nil {
		return schema, unavailableTool
	}
	form := &partialConfigForm{}
	var prototype any
	if op.ID == "putProject" {
		materializeSyntheticAccounts(&cfg)
		i := slices.IndexFunc(cfg.Projects, func(p ProjectConfig) bool { return normalizeAccountID(p.ID) == normalizeAccountID(params["project"]) })
		if i < 0 {
			return schema, missingToolData
		}
		p := cfg.Projects[i]
		form.project = &adminProjectWriteRequest{Name: p.Name, Status: p.Status, Description: p.Description, Environments: p.Environments}
		for _, name := range names {
			if strings.HasPrefix(name, "budget.") {
				if _, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminBudgets, "write", true); denied {
					return schema, forbiddenTool
				}
				form.project.Budget = &p.Budget
			}
		}
		prototype = form.project
	} else {
		form.retention = &adminRetentionWriteRequest{Retention: cfg.Server.Retention}
		view := effectiveRetentionConfig(cfg.Server.Retention)
		prototype = &adminRetentionWriteRequest{Retention: view}
		for _, name := range names {
			if strings.HasPrefix(name, "retention.classes.") && len(form.retention.Retention.Classes) == 0 {
				form.retention.Retention.Classes = slices.Clone(view.Classes)
				// Keep implicit batch sizes tied to the global declaration.
				for i := range form.retention.Retention.Classes {
					form.retention.Retention.Classes[i].BatchSize = 0
				}
				break
			}
		}
	}
	if reflect.TypeOf(prototype).Elem() != reflect.TypeOf(op.Request) {
		return schema, unavailableTool
	}
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return schema, invalidToolArgs
		}
		seen[name] = true
		value, ok := partialConfigValue(prototype, name)
		if !ok {
			return schema, invalidToolArgs
		}
		field, ok := partialConfigField(name, value)
		if !ok {
			return schema, invalidToolArgs
		}
		if v, ok := suggestions[name]; ok {
			if _, code := field.value(v); code != "" {
				return schema, invalidToolArgs
			}
			field.Suggestion = slices.Clone(v)
		}
		schema.Fields = append(schema.Fields, field)
	}
	for name := range suggestions {
		if !seen[name] {
			return schema, invalidToolArgs
		}
	}
	schema.partial = form
	return schema, nil
}

// Resolve reviewed JSON paths on the actual registry type. Collection selectors
// identify existing records by stable ID, never by browser-provided array index.
func partialConfigValue(body any, path string) (reflect.Value, bool) {
	var none reflect.Value
	v := reflect.ValueOf(body).Elem()
	for _, part := range strings.Split(path, ".") {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return none, false
			}
			v = v.Elem()
		}
		if v.Kind() == reflect.Slice {
			index := -1
			for i := 0; i < v.Len(); i++ {
				var key string
				switch row := v.Index(i).Interface().(type) {
				case RetentionClassConfig:
					key = normalizeRetentionDataClass(row.DataClass)
				case ProjectEnvironmentConfig:
					key = normalizeAccountID(row.ID)
				default:
					return none, false
				}
				if key == part {
					index = i
					break
				}
			}
			if index < 0 {
				return none, false
			}
			v = v.Index(index)
			continue
		}
		if v.Kind() != reflect.Struct {
			return none, false
		}
		t := v.Type()
		found := false
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			tag, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if tag == part {
				v = v.Field(i)
				found = true
				break
			}
		}
		if !found {
			return none, false
		}
	}
	return v, true
}

func partialConfigField(path string, v reflect.Value) (assistantFormField, bool) {
	f := assistantFormField{Name: path, Label: strings.ReplaceAll(path, "_", " "), Required: true}
	key := path
	parts := strings.Split(path, ".")
	if len(parts) == 3 && parts[0] == "environments" {
		key = parts[2]
	}
	if len(parts) == 4 && parts[0] == "retention" && parts[1] == "classes" {
		key = "class." + parts[3]
	}
	switch key {
	case "name", "description":
		if v.Kind() != reflect.String {
			return f, false
		}
		f.Type = "text"
	case "status":
		f.Type = "single-choice"
		f.Choices = []string{accountStatusActive, accountStatusDisabled, accountStatusSuspended, accountStatusRemoved, accountStatusArchived}
	case "retention.enabled", "retention.dry_run", "class.enabled", "class.require_finalized_rollup":
		f.Type = "boolean"
	case "budget.alert_thresholds":
		f.Type = "multi-choice"
		f.Required = false
		f.Unit = "%"
		for i := 1; i <= 100; i++ {
			f.Choices = append(f.Choices, strconv.Itoa(i))
		}
	case "budget.daily_usd", "budget.monthly_usd":
		f.Type = "number"
		lo, hi := int64(0), int64(1<<53-1)
		f.Min, f.Max = &lo, &hi
		f.Unit = "USD"
	case "class.retention_days", "class.batch_size", "retention.default_batch_size":
		f.Type = "number"
		lo, hi := int64(1), int64(2147483647)
		if key == "class.retention_days" {
			hi = 36500
			f.Unit = "days"
		}
		f.Min, f.Max = &lo, &hi
	default:
		return f, false
	}
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			f.Prefill = true
			return f, true
		}
		v = v.Elem()
	}
	f.Prefill = v.Interface()
	if f.Type == "single-choice" {
		f.Prefill = normalizeStatusDefault(v.String())
	}
	if f.Type == "text" && v.String() != "" {
		raw, _ := json.Marshal(v.String())
		if _, code := f.value(raw); code != "" {
			return f, false
		}
	}
	return f, true
}

func (p *partialConfigForm) validate(schema assistantFormSchema, values map[string]json.RawMessage) (json.RawMessage, map[string]string) {
	var base, dest any
	if p.project != nil {
		base = p.project
		dest = &adminProjectWriteRequest{}
	} else {
		base = p.retention
		dest = &adminRetentionWriteRequest{}
	}
	raw, err := json.Marshal(base)
	if err != nil || json.Unmarshal(raw, dest) != nil {
		return nil, map[string]string{"form": "invalid"}
	}
	invalid := map[string]string{}
	for _, field := range schema.Fields {
		value, ok := values[field.Name]
		if !ok {
			invalid[field.Name] = "required"
			continue
		}
		validated, code := field.value(value)
		if code != "" {
			invalid[field.Name] = code
			continue
		}
		if field.Name == "budget.alert_thresholds" {
			choices := validated.([]string)
			thresholds := make([]int, len(choices))
			for i, choice := range choices {
				thresholds[i], _ = strconv.Atoi(choice)
			}
			value, _ = json.Marshal(thresholds)
		}
		if field.Name == "retention.classes.usage_detail.require_finalized_rollup" && string(bytes.TrimSpace(value)) == "false" {
			invalid[field.Name] = "invalid"
			continue
		}
		v, ok := partialConfigValue(dest, field.Name)
		if !ok || json.Unmarshal(value, v.Addr().Interface()) != nil {
			invalid[field.Name] = "invalid"
		}
	}
	if len(values) > len(schema.Fields) {
		invalid["form"] = "unknown-field"
	}
	if len(invalid) > 0 {
		return nil, invalid
	}
	if after, ok := dest.(*adminRetentionWriteRequest); ok {
		before := effectiveRetentionConfig(p.retention.Retention)
		effective := effectiveRetentionConfig(after.Retention)
		if validateRetentionUpdate(p.retention.Retention, after.Retention) != nil {
			return nil, map[string]string{"form": "invalid"}
		}
		after.Force = retentionPolicyShortened(before, effective)
	}
	raw, err = json.Marshal(dest)
	if err != nil {
		return nil, map[string]string{"form": "invalid"}
	}
	canonical, ok := partialRequestBody(schema.operation, raw)
	if !ok {
		return nil, map[string]string{"form": "invalid"}
	}
	return canonical, nil
}

func partialRequestBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	if op.Request == nil || len(raw) == 0 || len(raw) > 16384 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	dest := reflect.New(reflect.TypeOf(op.Request)).Interface()
	if d.Decode(dest) != nil || d.Decode(&struct{}{}) != io.EOF {
		return nil, false
	}
	data, err := json.Marshal(dest)
	safe, e := assistantFilterText(string(data))
	return data, err == nil && e == nil && safe == string(data)
}

func partialTypedConfirmation(id string, raw json.RawMessage) bool {
	switch id {
	case "putRetentionPolicy":
		var r adminRetentionWriteRequest
		return json.Unmarshal(raw, &r) != nil || r.Force
	case "putProject":
		var p adminProjectWriteRequest
		if json.Unmarshal(raw, &p) != nil || p.Budget != nil || normalizeStatusDefault(p.Status) != accountStatusActive {
			return true
		}
		for _, env := range p.Environments {
			if normalizeStatusDefault(env.Status) != accountStatusActive {
				return true
			}
		}
	}
	return false
}
