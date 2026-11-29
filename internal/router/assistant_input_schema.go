// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode"
)

type assistantFormField struct {
	Name       string          `json:"name"`
	Label      string          `json:"label"`
	Type       string          `json:"type"`
	Required   bool            `json:"required"`
	Choices    []string        `json:"choices,omitempty"`
	Min        *int64          `json:"min,omitempty"`
	Max        *int64          `json:"max,omitempty"`
	Unit       string          `json:"unit,omitempty"`
	Prefill    any             `json:"prefill,omitempty"`
	Suggestion json.RawMessage `json:"suggestion,omitempty"`
	Source     string          `json:"source,omitempty"`
}
type assistantFormSchema struct {
	Fields           []assistantFormField `json:"fields"`
	operation        Operation
	quota            QuotaConfig
	issueScope       map[string]string
	existingGroup    *bool
	partial          *partialConfigForm
	clientPrincipals []Principal
}

// Follow the same request prototype and JSON tags used to generate the public
// API contract. Presentation metadata can narrow the reviewed write surface.
func inputRequestType(op Operation, path string) (reflect.Type, bool) {
	t := reflect.TypeOf(op.Request)
	for _, name := range strings.Split(path, ".") {
		for t != nil && t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t == nil || t.Kind() != reflect.Struct {
			return nil, false
		}
		var next reflect.Type
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			tag, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if f.IsExported() && tag == name {
				next = f.Type
				break
			}
		}
		t = next
	}
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t, t != nil
}
func (s *Service) assistantInputSchema(r *http.Request, sub adminAuthSubject, operation string, params map[string]string, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	var schema assistantFormSchema
	if _, ok := s.consoleBinding(r, sub); !ok {
		return schema, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return schema, forbiddenTool
	}
	if operation == "putProvider" || operation == "validateProvider" {
		return s.providerInputSchema(r, sub, operation, params, fields, suggestions)
	}
	if !slices.Contains(assistantInputFormOperations, operation) {
		return schema, forbiddenTool
	}
	if !validInputParams(operation, params) || len(fields) == 0 || len(fields) > 64 {
		return schema, invalidToolArgs
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return schema, unavailableTool
	}
	op, ok := reg.Lookup(operation)
	if !ok || (!partialConfigOperation(operation) && !targetFormOperation(operation) && len(op.ExtraChecks) != 0) || assistantOperationPolicies[operation].Class != assistantPropose {
		return schema, forbiddenTool
	}
	if _, form := policyFormFields[operation]; form {
		if !s.policyProposalAllowed(r, sub, op) {
			return schema, forbiddenTool
		}
		return policyInputSchema(op, fields, suggestions)
	}
	if adminKeyForm(operation) {
		return adminKeyInputSchema(op, fields, suggestions)
	}
	if consoleClientForm(operation) {
		if !s.consoleClientAllowed(sub, op) {
			return schema, forbiddenTool
		}
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true); denied {
			return schema, forbiddenTool
		}
		if credentialForm(operation) {
			return s.clientCredentialSchema(r, op, params, fields, suggestions)
		}
		required := []string{"name"}
		if operation == "createAdminClient" {
			required = []string{"id", "name"}
		}
		if len(suggestions) != 0 || len(fields) != len(required) {
			return schema, invalidToolArgs
		}
		schema.operation = op
		for _, field := range required {
			typ, ok := inputRequestType(op, field)
			if !ok || typ.Kind() != reflect.String || !slices.Contains(fields, field) {
				return schema, invalidToolArgs
			}
			label := "Client name"
			if field == "id" {
				label = "Client ID (" + params["client"] + ")"
			}
			schema.Fields = append(schema.Fields, assistantFormField{Name: field, Label: label, Type: "text", Required: true})
		}
		return schema, nil
	}
	if operation == savePostureReport {
		return s.postureSchema(r, sub, op, fields, suggestions)
	}
	if operation == "labelTrainingOutcome" {
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true); denied {
			return schema, forbiddenTool
		}
		return trainingInputSchema(op, fields, suggestions)
	}
	if partialConfigOperation(operation) {
		return s.partialConfigSchema(r, sub, reg, op, params, fields, suggestions)
	}
	if operation == "startConfigGroupShadow" || targetFormOperation(operation) || rollbackFormOperation(operation) || operation == "putProjectEnvironmentMembership" || operation == "putProjectMembership" || operation == "putConfigGroup" {
		return s.matrixInputSchema(r, sub, reg, op, params, fields, suggestions)
	}
	if op.Domain != AdminDomainCallerTarget {
		return schema, forbiddenTool
	}
	path, ok := formWritePath(op, params)
	if !ok {
		return schema, invalidToolArgs
	}
	target, err := formTargetRequest(r, op, path, params)
	if err != nil {
		return schema, invalidToolArgs
	}

	if s.configControlPlane == nil {
		return schema, unavailableTool
	}
	domain, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, target)
	if err != nil || domain == "" || (sub.domain != AdminGlobalDomain && sub.domain != domain) {
		return schema, forbiddenTool
	}
	scoped := sub
	scoped.domain = domain
	if _, _, denied := s.reportsAuthorize(r, scoped, op.Object, op.Action, false); denied {
		return schema, forbiddenTool
	}
	read := func(id string) bool {
		resource, ok := reg.Lookup(id)
		if !ok {
			return false
		}
		_, _, denied := s.reportsAuthorize(r, scoped, resource.Object, resource.Action, resource.Domain == AdminDomainGlobal)
		return !denied
	}
	if operation == "updateCallerQuota" && !read("getCallerQuota") {
		return schema, forbiddenTool
	}
	if slices.Contains(fields, "allow") && !read("listConfigGroups") {
		return schema, forbiddenTool
	}
	cfg, _, err := s.assistantQuotaConfig(r)
	if err != nil {
		return schema, unavailableTool
	}
	var caller *CallerConfig
	for i := range cfg.Callers {
		c := &cfg.Callers[i]
		if c.ID == params["id"] && authzDomainForProjectEnvironment(c.Project, c.Environment) == domain {
			caller = c
			break
		}
	}
	if operation == "issueCaller" {
		if !slices.Contains(fields, "owner_user") || !slices.Contains(fields, "allow") {
			return schema, invalidToolArgs
		}
		schema.issueScope = params
	} else if caller == nil {
		return schema, forbiddenTool
	}
	var policy ResolvedCallerQuota
	if operation == "updateCallerQuota" {
		policy, err = cfg.ResolveCallerQuota(*caller)
		if err != nil {
			return schema, unavailableTool
		}
		schema.quota = policy.Quota
	}
	schema.operation = op
	seen := map[string]bool{}
	for _, path := range fields {
		t, ok := inputRequestType(op, path)
		if !ok || seen[path] {
			return assistantFormSchema{}, invalidToolArgs
		}
		seen[path] = true
		field := assistantFormField{Name: path, Required: true}
		if operation == "updateCallerQuota" {
			if !field.quotaField(t, policy) {
				return assistantFormSchema{}, invalidToolArgs
			}
		} else if operation == "issueCaller" {
			switch path {
			case "owner_user", "key_slug":
				if t.Kind() != reflect.String {
					return schema, invalidToolArgs
				}
				field.Type = "text"
				field.Label = map[string]string{"owner_user": "Owner user", "key_slug": "Key slug"}[path]
			case "allow":
				if !field.callerField(t, cfg, CallerConfig{}, false, true) {
					return schema, invalidToolArgs
				}
			default:
				return schema, invalidToolArgs
			}
		} else {
			if caller.Honeytoken != nil && path != "labels" {
				return assistantFormSchema{}, forbiddenTool
			}
			if !field.callerField(t, cfg, *caller, read("listCallers"), read("listConfigGroups")) {
				return assistantFormSchema{}, invalidToolArgs
			}
		}
		if v, ok := suggestions[path]; ok {
			if _, code := field.value(v); field.Type == "secret" || code != "" {
				return assistantFormSchema{}, invalidToolArgs
			}
			field.Suggestion = slices.Clone(v)
		}
		schema.Fields = append(schema.Fields, field)
	}
	for k := range suggestions {
		if !seen[k] {
			return assistantFormSchema{}, invalidToolArgs
		}
	}
	return schema, nil
}

func (f *assistantFormField) quotaField(t reflect.Type, p ResolvedCallerQuota) bool {
	dim := strings.TrimPrefix(f.Name, "quota.")
	var value int64
	switch dim {
	case "day.requests":
		value = p.Quota.Day.Requests
		f.Label = "Daily request limit"
		f.Unit = "requests"
	case "day.tokens":
		value = p.Quota.Day.Tokens
		f.Label = "Daily token limit"
		f.Unit = "tokens"
	case "month.requests":
		value = p.Quota.Month.Requests
		f.Label = "Monthly request limit"
		f.Unit = "requests"
	case "month.tokens":
		value = p.Quota.Month.Tokens
		f.Label = "Monthly token limit"
		f.Unit = "tokens"
	case "soft_pct":
		value = int64(p.Quota.SoftPct)
		f.Label = "Soft threshold"
		f.Unit = "%"
	default:
		return false
	}
	if t.Kind() != reflect.Int64 && t.Kind() != reflect.Int {
		return false
	}
	low, high := int64(0), int64(1<<53-1)
	if dim == "soft_pct" {
		high = 100
	}
	if value > high {
		return false
	}
	f.Type = "number"
	f.Min = &low
	f.Max = &high
	f.Prefill = value
	origin := p.Origins[dim]
	if origin.Source != "" {
		f.Source = origin.Source + " (" + origin.Scope + ")"
	} else if p.Quota.Unlimited {
		f.Source = "Unlimited (explicit), " + p.Source + " (" + p.Scope + ")"
	}
	if value == 0 && dim != "soft_pct" {
		f.Prefill = nil
		if !p.Quota.Unlimited {
			f.Source = "No " + strings.ToLower(f.Label)
		}
	}
	return true
}

func (f *assistantFormField) callerField(t reflect.Type, cfg *Config, c CallerConfig, canReadCaller, canReadConfig bool) bool {
	switch f.Name {
	case "allow", "rate.remove":
		if t.Kind() != reflect.Slice || t.Elem().Kind() != reflect.String {
			return false
		}
		f.Type = "multi-choice"
		if f.Name == "rate.remove" {
			f.Label = "Rate limits to remove"
			f.Choices = []string{"rpm", "tpm", "concurrent"}
			return true
		}
		f.Label = "Allowed model groups"
		f.Choices = sortedGroupNames(cfg.Models)
		if len(f.Choices) > 1024 {
			return false
		}
		if canReadCaller {
			f.Prefill = slices.Clone(c.Allow)
		}
	case "rate.rpm", "rate.tpm", "rate.concurrent":
		if t.Kind() != reflect.Int {
			return false
		}
		low, high := int64(1), int64(1<<53-1)
		f.Min = &low
		f.Max = &high
		f.Type = "number"
		var current int
		switch f.Name {
		case "rate.rpm":
			f.Label = "Requests per minute"
			current = c.Rate.RPM
		case "rate.tpm":
			f.Label = "Tokens per minute"
			current = c.Rate.TPM
		default:
			f.Label = "Concurrent requests"
			current = c.Rate.Concurrent
		}
		if canReadCaller && current > 0 {
			if int64(current) > high {
				return false
			}
			f.Prefill = current
		}
	case "labels":
		if t.Kind() != reflect.Map || t.Key().Kind() != reflect.String || t.Elem().Kind() != reflect.String {
			return false
		}
		f.Type = "key-value"
		f.Label = "Caller labels"
		if canReadConfig && len(c.Labels) > 0 {
			b, err := json.Marshal(c.Labels)
			if err != nil {
				return false
			}
			if _, code := f.value(b); code != "" {
				return false
			}
			f.Prefill = maps.Clone(c.Labels)
		}
	default:
		return false
	}
	return true
}

func (f assistantFormField) value(raw json.RawMessage) (any, string) {
	if len(raw) == 0 || len(raw) > 8192 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, "invalid"
	}
	switch f.Type {
	case "boolean":
		var v bool
		if json.Unmarshal(raw, &v) != nil {
			return nil, "invalid"
		}
		return v, ""
	case "text", "single-choice", "date", "duration", "secret":
		var v string
		if json.Unmarshal(raw, &v) != nil || v == "" || len(v) > 4096 {
			return nil, "invalid"
		}
		if (f.Name == "user_id" || f.Name == "set_id") && !consoleResourceID.MatchString(v) {
			return nil, "invalid"
		}
		if f.Name == "task_hash" && !validTrainingHash(v) {
			return nil, "invalid-hash"
		}
		if f.Name == "api_key_env" && (!validEnvName(v) || len(v) > 128 || jsonContainsSecretShape(v)) {
			return nil, "invalid-reference"
		}
		if f.Name == "base_url" && !providerFormURL(v) {
			return nil, "invalid-url"
		}
		if (f.Name == "key_slug" || f.Name == "owner_user") && !validIssueSlug(v) {
			return nil, "invalid"
		}
		if f.Type == "secret" {
			return v, ""
		}
		if strings.IndexFunc(v, unicode.IsControl) >= 0 {
			return nil, "invalid"
		}
		if f.Type == "single-choice" && !slices.Contains(f.Choices, v) {
			return nil, "invalid-choice"
		}
		if f.Type == "date" {
			if _, err := time.Parse(time.DateOnly, v); err != nil {
				return nil, "invalid-date"
			}
		}
		if f.Type == "duration" {
			if _, err := time.ParseDuration(v); err != nil {
				return nil, "invalid-duration"
			}
		}
		safe, err := assistantFilterText(v)
		if err != nil || safe != v {
			return nil, "invalid"
		}
		if f.Name == "target" {
			provider, ref, ok := strings.Cut(v, "/")
			if !ok {
				return nil, "invalid-choice"
			}
			return GroupTargetSpec{Provider: provider, ModelRef: ref}, ""
		}
		return v, ""
	case "number":
		if f.Name == "quality" || strings.HasPrefix(f.Name, "budget.") {
			var v float64
			if json.Unmarshal(raw, &v) != nil || v < 0 || v > float64(*f.Max) {
				return nil, "invalid-number"
			}
			return v, ""
		}
		if f.Name == "sample_rate" {
			var v float64
			if json.Unmarshal(raw, &v) != nil || v <= 0 || v > maxShadowSampleRate {
				return nil, "invalid-number"
			}
			return v, ""
		}
		var n int64
		if json.Unmarshal(raw, &n) != nil || f.Min != nil && n < *f.Min || f.Max != nil && n > *f.Max {
			return nil, "invalid-number"
		}
		return n, ""
	case "multi-choice":
		var values []string
		if json.Unmarshal(raw, &values) != nil || (len(values) == 0 && f.Name != "budget.alert_thresholds") || len(values) > 256 {
			return nil, "invalid-choice"
		}
		seen := map[string]bool{}
		for _, v := range values {
			if !slices.Contains(f.Choices, v) || seen[v] {
				return nil, "invalid-choice"
			}
			seen[v] = true
		}
		if f.Name == "changes" {
			if len(values) > maxAdminGroupTargets {
				return nil, "invalid-choice"
			}
			changes := make([]configAdminBulkTargetChange, 0, len(values))
			for _, value := range values {
				action, identity, _ := strings.Cut(value, " ")
				provider, ref, _ := strings.Cut(identity, "/")
				if seen[identity] {
					return nil, "invalid-choice"
				}
				seen[identity] = true
				changes = append(changes, configAdminBulkTargetChange{Action: action, Target: GroupTargetSpec{Provider: provider, ModelRef: ref}})
			}
			return changes, ""
		}
		if f.Name == "targets" {
			if len(values) > maxAdminGroupTargets {
				return nil, "invalid-choice"
			}
			specs := make([]GroupTargetSpec, 0, len(values))
			for _, v := range values {
				provider, ref, _ := strings.Cut(v, "/")
				specs = append(specs, GroupTargetSpec{Provider: provider, ModelRef: ref})
			}
			return specs, ""
		}
		return values, ""
	case "key-value":
		var input map[string]*string
		if json.Unmarshal(raw, &input) != nil || input == nil {
			return nil, "invalid"
		}
		labels := make(map[string]string, len(input))
		for key, v := range input {
			if v == nil || authzPolicyFieldLooksSensitive(key) {
				return nil, "invalid"
			}
			labels[key] = *v
		}
		patch := adminCallerUpdateRequest{Labels: &labels}
		if patch.apply(&Config{}, &CallerConfig{}) != nil {
			return nil, "invalid"
		}
		canonical, err := json.Marshal(labels)
		if err != nil {
			return nil, "invalid"
		}
		var obj any
		if json.Unmarshal(canonical, &obj) != nil || jsonContainsSecretShape(obj) {
			return nil, "invalid"
		}
		safe, err := assistantFilterText(string(canonical))
		if err != nil || safe != string(canonical) {
			return nil, "invalid"
		}
		return labels, ""
	default:
		return nil, "invalid"
	}
}

// Durable proposals may contain public configuration values and references only.
func (schema assistantFormSchema) hasSecretField() bool {
	for _, field := range schema.Fields {
		if field.Type == "secret" {
			return true
		}
	}
	return false
}

func (schema assistantFormSchema) validate(values map[string]json.RawMessage) (json.RawMessage, map[string]string) {
	if schema.operation.ID == savePostureReport {
		return postureFormBody(values)
	}
	if schema.hasSecretField() {
		return nil, map[string]string{"form": "private-input-required"}
	}
	if _, form := policyFormFields[schema.operation.ID]; form {
		return schema.policyFormBody(values)
	}
	if schema.partial != nil {
		return schema.partial.validate(schema, values)
	}
	if schema.existingGroup != nil {
		_, targets := values["targets"]
		if !*schema.existingGroup && !targets {
			return nil, map[string]string{"targets": "required"}
		}
		if *schema.existingGroup && targets {
			return nil, map[string]string{"targets": "invalid"}
		}
	}
	body := map[string]any{}
	if schema.operation.ID == "labelTrainingOutcome" {
		body["version"] = "router-outcome-v1"
		body["backend"] = "acme-support-v1"
	}
	for k, v := range schema.issueScope {
		body[k] = v
	}
	if schema.operation.ID == "updateCallerQuota" {
		q := schema.quota
		body["quota"] = map[string]any{"day": map[string]any{"requests": q.Day.Requests, "tokens": q.Day.Tokens}, "month": map[string]any{"requests": q.Month.Requests, "tokens": q.Month.Tokens}, "soft_pct": q.SoftPct}
	}
	errors := map[string]string{}
	seen := map[string]bool{}
	for _, field := range schema.Fields {
		seen[field.Name] = true
		raw, ok := values[field.Name]
		if !ok {
			errors[field.Name] = "required"
			continue
		}
		v, code := field.value(raw)
		if code != "" {
			errors[field.Name] = code
			continue
		}
		node := body
		parts := strings.Split(field.Name, ".")
		for _, part := range parts[:len(parts)-1] {
			next, ok := node[part].(map[string]any)
			if !ok {
				next = map[string]any{}
				node[part] = next
			}
			node = next
		}
		node[parts[len(parts)-1]] = v
	}
	for k := range values {
		if !seen[k] {
			errors["form"] = "unknown-field"
			break
		}
	}
	if len(errors) > 0 {
		return nil, errors
	}
	if rate, ok := body["rate"].(map[string]any); ok {
		if remove, ok := rate["remove"].([]string); ok {
			for _, key := range remove {
				if _, set := rate[key]; set {
					return nil, map[string]string{"rate.remove": "conflict"}
				}
			}
		}
	}
	if schema.operation.ID == "startConfigGroupShadow" {
		selected, ok := body["model_ref"].(string)
		provider, ref, matched := strings.Cut(selected, "/")
		if !ok || !matched {
			return nil, map[string]string{"model_ref": "invalid-choice"}
		}
		body["provider"] = provider
		body["model_ref"] = ref
	}
	if schema.operation.ID == "revokeAdminClientCredential" {
		return nil, nil
	}
	if schema.operation.ID == "registerAdminClientCredential" {
		b, ok := resolveClientRegistration(schema.clientPrincipals, body)
		if !ok {
			return nil, map[string]string{"form": "invalid-credential-reference"}
		}
		return b, nil
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, map[string]string{"form": "invalid"}
	}
	canonical, valid := consoleWriteBody(schema.operation, raw)
	if !valid {
		return nil, map[string]string{"form": "invalid"}
	}
	return canonical, nil
}
