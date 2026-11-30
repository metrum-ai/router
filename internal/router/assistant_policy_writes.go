// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

var policyFormFields = map[string][]string{
	"createPolicySet":             {"id", "name", "version"},
	"replacePolicySet":            {},
	"createPolicyRule":            {"subject_or_role", "domain", "object", "action"},
	"replacePolicyRule":           {"subject_or_role", "domain", "object", "action"},
	"createPolicyRoleMembership":  {"subject", "role", "domain"},
	"replacePolicyRoleMembership": {"subject", "role", "domain"},
}

func policyWriteOperation(id string) bool {
	switch id {
	case "activatePolicySet", "rollbackPolicySet", "deletePolicySet", "deletePolicyRule", "deletePolicyRoleMembership":
		return true
	}
	_, ok := policyFormFields[id]
	return ok
}

func (s *Service) policyProposalAllowed(r *http.Request, sub adminAuthSubject, op Operation) bool {
	if !policyWriteOperation(op.ID) {
		return true
	}
	sub.domain = AdminGlobalDomain
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true); denied {
		return false
	}
	ctx := sub.authContext
	if ctx == nil {
		ctx = r.Context()
	}
	sub.authContext = context.WithValue(ctx, authorizationGuardKey{}, true)
	return s.authorizeLegacy(sub, securityAdministratorCapability, "administer", "direct")
}

func validPolicyParams(id string, params map[string]string) bool {
	if id == "createPolicySet" {
		return len(params) == 0
	}
	if !validCatalogSegment(params["set_id"]) {
		return false
	}
	if strings.HasSuffix(id, "Set") || strings.HasPrefix(id, "create") {
		return len(params) == 1
	}
	n, err := strconv.ParseUint(params["record_id"], 10, strconv.IntSize)
	return len(params) == 2 && err == nil && n > 0 && strconv.FormatUint(n, 10) == params["record_id"]
}

// An indexed row is a bounded set of individually typed browser controls.
func policyRowField(name string) (string, int, string, bool) {
	parts := strings.Split(name, ".")
	if len(parts) != 3 {
		return "", 0, "", false
	}
	var keys []string
	switch parts[0] {
	case "rules":
		keys = policyFormFields["createPolicyRule"]
	case "role_memberships":
		keys = policyFormFields["createPolicyRoleMembership"]
	default:
		return "", 0, "", false
	}
	i, err := strconv.Atoi(parts[1])
	return parts[0], i, parts[2], err == nil && i >= 0 && i < 16 && strconv.Itoa(i) == parts[1] && slices.Contains(keys, parts[2])
}

func policyInputSchema(op Operation, names []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	required := policyFormFields[op.ID]
	isSet := op.ID == "createPolicySet" || op.ID == "replacePolicySet"
	seen := map[string]bool{}
	rows := map[string]map[int]int{"rules": {}, "role_memberships": {}}
	for _, name := range names {
		if seen[name] {
			return schema, invalidToolArgs
		}
		seen[name] = true
		f := assistantFormField{Name: name, Label: strings.ReplaceAll(name, "_", " "), Required: true, Type: "text"}
		switch {
		case slices.Contains(required, name):
			if name == "version" {
				min, max := int64(1), int64(2147483647)
				f.Type, f.Min, f.Max = "number", &min, &max
			}
		case isSet:
			group, index, _, ok := policyRowField(name)
			if !ok {
				return schema, invalidToolArgs
			}
			rows[group][index]++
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
	for _, name := range required {
		if !seen[name] {
			return schema, invalidToolArgs
		}
	}
	if isSet && len(rows["rules"])+len(rows["role_memberships"]) == 0 {
		return schema, invalidToolArgs
	}
	for group, counts := range rows {
		width := 4
		if group == "role_memberships" {
			width = 3
		}
		for i := 0; i < len(counts); i++ {
			if counts[i] != width {
				return schema, invalidToolArgs
			}
		}
	}
	return schema, nil
}

func (schema assistantFormSchema) policyFormBody(values map[string]json.RawMessage) (json.RawMessage, map[string]string) {
	body := map[string]any{}
	if len(values) != len(schema.Fields) {
		return nil, map[string]string{"form": "incorrect-fields"}
	}
	groups := map[string][]map[string]any{}
	for _, f := range schema.Fields {
		v, code := f.value(values[f.Name])
		if code != "" {
			return nil, map[string]string{f.Name: code}
		}
		if group, index, key, ok := policyRowField(f.Name); ok {
			rows := groups[group]
			for len(rows) <= index {
				rows = append(rows, map[string]any{})
			}
			rows[index][key] = v
			groups[group] = rows
		} else {
			body[f.Name] = v
		}
	}
	for group, rows := range groups {
		body[group] = rows
	}
	if strings.HasSuffix(schema.operation.ID, "Set") {
		for _, group := range []string{"rules", "role_memberships"} {
			if body[group] == nil {
				body[group] = []any{}
			}
		}
	}
	raw, err := json.Marshal(body)
	canonical, ok := canonicalPolicyBody(schema.operation, raw)
	if err != nil || !ok {
		return nil, map[string]string{"form": "invalid-policy-fields"}
	}
	return canonical, nil
}

func canonicalPolicyBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 || len(raw) > 16384 || raw[0] != '{' {
		return nil, false
	}
	v := reflect.New(reflect.TypeOf(op.Request)).Interface()
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(&struct{}{}) != io.EOF {
		return nil, false
	}
	var rules []policyRuleInput
	var memberships []policyMembershipInput
	switch p := v.(type) {
	case *policySetCreateRequest:
		if !validCatalogSegment(p.ID) || strings.TrimSpace(p.Name) == "" || len(p.Name) > 128 || p.Version < 1 || p.Version > 2147483647 {
			return nil, false
		}
		rules, memberships = p.Rules, p.RoleMemberships
	case *policySetReplaceRequest:
		rules, memberships = p.Rules, p.RoleMemberships
	case *policyRuleInput:
		rules = []policyRuleInput{*p}
	case *policyMembershipInput:
		memberships = []policyMembershipInput{*p}
	default:
		return nil, false
	}
	if len(rules) > 16 || len(memberships) > 16 {
		return nil, false
	}
	lines, err := policyRequestLines(rules, memberships)
	if err != nil {
		return nil, false
	}
	if _, err := policyViewFromLines(authzPolicySetRecord{}, lines); err != nil {
		return nil, false
	}
	out, err := json.Marshal(v)
	filtered, e := assistantFilterText(string(out))
	return out, err == nil && e == nil && filtered == string(out)
}
