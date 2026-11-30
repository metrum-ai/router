// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
)

const assistantInputTool = "request_input"

var assistantInputFormOperations = []string{"createPolicySet", "replacePolicySet", "createPolicyRule", "replacePolicyRule", "createPolicyRoleMembership", "replacePolicyRoleMembership", "addConfigGroupTarget", "replaceConfigGroupTargets", "bulkConfigGroupTargets", "startConfigGroupShadow", "rollbackConfigGroup", "rollbackConfigSet", "issueCaller", "putProject", "putProjectEnvironmentMembership", "putProvider", "putRetentionPolicy", "updateCaller", "updateCallerQuota", "validateConfigGroupTargets", "validateProvider"}

type assistantInputRequest struct {
	Operation   string                     `json:"operation"`
	Params      map[string]string          `json:"params"`
	Fields      []string                   `json:"fields"`
	Suggestions map[string]json.RawMessage `json:"suggestions,omitempty"`
}

func (s *Service) assistantInputOperations(r *http.Request, sub adminAuthSubject, registry *AdminV1Registry) []string {
	if _, err := s.inputOwner(r, sub); err != nil {
		return nil
	}
	var allowed []string
	for _, id := range assistantInputFormOperations {
		op, ok := registry.Lookup(id)
		if !ok || !s.policyProposalAllowed(r, sub, op) || assistantOperationPolicies[id].Class != assistantPropose {
			continue
		}
		if catalogInputOperation(id) && !s.catalogReadAllowed(r, sub, registry, id) {
			continue
		}
		if partialConfigOperation(id) && !s.partialReadAllowed(r, sub, registry, id) {
			continue
		}
		if id == "issueCaller" {
			groups, ok := registry.Lookup("listConfigGroups")
			if !ok {
				continue
			}
			if _, _, denied := s.reportsAuthorize(r, sub, groups.Object, groups.Action, true); denied {
				continue
			}
		}
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, op.Domain == AdminDomainGlobal); !denied {
			allowed = append(allowed, id)
		}
	}
	return allowed
}

func assistantInputDefinition(operations []string) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	operationHints := ""
	params := map[string]any{"id": text}
	if slices.Contains(operations, "issueCaller") {
		operationHints = "For issueCaller supply project and environment in params and request owner_user, allow and optionally key_slug. "
		params["project"], params["environment"] = text, text
	}
	if slices.Contains(operations, "putProjectEnvironmentMembership") {
		operationHints += "For an environment membership supply project and environment in params and request user_id, role and optionally status. "
		params["project"], params["environment"] = text, text
	}
	if slices.Contains(operations, "validateProvider") {
		params["provider"] = text
		operationHints += "For validateProvider supply provider and request base_url and dialect. api_key_env is optional. "
	}
	if slices.Contains(operations, "validateConfigGroupTargets") {
		params["group"] = text
		operationHints += "For validateConfigGroupTargets supply group and request targets. "
	}
	for _, operation := range operations {
		if catalogInputOperation(operation) && operation != "validateConfigGroupTargets" {
			fields := catalogFormFields[operation]
			if rollbackFormOperation(operation) {
				fields = []string{"set_id"}
			}
			scope := "supply group in params"
			if operation == "rollbackConfigSet" {
				scope = "supply empty params"
			} else {
				params["group"] = text
			}
			operationHints += "For " + operation + " " + scope + " and request " + strings.Join(fields, ", ") + ". "
		}
	}
	for _, op := range operations {
		if fields, ok := policyFormFields[op]; ok {
			params["set_id"], params["record_id"] = text, text
			operationHints += "For " + op + " use the exact reviewed policy target and request " + strings.Join(fields, ", ") + ". "
		}
	}
	if slices.Contains(operations, "putProject") {
		operationHints += "For putProject supply project and request name, description, status, budget fields or an existing environment field. "
		params["project"] = text
	}
	if slices.Contains(operations, "putRetentionPolicy") {
		operationHints += "For putRetentionPolicy supply empty params and request retention fields or a class field by data class. "
	}
	if slices.Contains(operations, "putProvider") {
		operationHints += "For putProvider supply provider in params. Request base_url, dialect and api_key_env to create a provider, or api_key_env to edit its credential reference. The operator enters the host reference name in the form. "
		params["provider"] = text
	}
	return map[string]any{"type": "function", "function": map[string]any{
		"name":        assistantInputTool,
		"description": "Open a trusted console form when a supported change needs operator input. " + operationHints + "For edits use the exact target resource ID in params and requested request-body field paths in fields. Do not ask for credentials in chat or suggest secrets. The router supplies fields, choices and current values. Wait for the status. Submitted means the operator may review a proposal; it does not mean the change was applied.",
		"parameters": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"operation", "params", "fields"}, "properties": map[string]any{
			"operation":   map[string]any{"type": "string", "enum": operations},
			"params":      map[string]any{"type": "object", "properties": params, "additionalProperties": false},
			"fields":      map[string]any{"type": "array", "items": text, "minItems": 1, "maxItems": 64, "uniqueItems": true},
			"suggestions": map[string]any{"type": "object", "description": "Optional non-secret suggestions for requested fields only."},
		}},
	}}
}

// Reserve time for observing atomic expiry and the model's continuation.
func assistantInputExpiry(ctx context.Context, now time.Time) (time.Time, error) {
	if err := ctx.Err(); err != nil {
		return time.Time{}, err
	}
	expires := now.Add(5 * time.Minute)
	if deadline, ok := ctx.Deadline(); ok {
		latest := deadline.Add(-5 * time.Second)
		if !latest.After(now) {
			return time.Time{}, unavailableTool
		}
		if latest.Before(expires) {
			expires = latest
		}
	}
	return expires, nil
}

func (s *Service) assistantRequestInput(r *http.Request, sub adminAuthSubject, allowed []string, args json.RawMessage, event func(string, map[string]any)) (any, error) {
	var in assistantInputRequest
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if len(args) > 8192 || d.Decode(&in) != nil || d.Decode(&struct{}{}) != io.EOF || !validInputParams(in.Operation, in.Params) || len(in.Fields) == 0 || len(in.Fields) > 64 {
		return nil, invalidToolArgs
	}
	if !slices.Contains(allowed, in.Operation) {
		return nil, forbiddenTool
	}
	seen := map[string]bool{}
	for _, field := range in.Fields {
		if field == "" || len(field) > 128 || seen[field] {
			return nil, invalidToolArgs
		}
		seen[field] = true
	}
	for field := range in.Suggestions {
		if !seen[field] {
			return nil, invalidToolArgs
		}
	}
	id, err := s.openAssistantInputForm(r, sub, in)
	if err != nil {
		return nil, err
	}
	event("CUSTOM", map[string]any{"name": assistantInputTool, "value": map[string]string{"form_id": id}})
	return waitAssistantInput(r.Context(), time.Second, func() (string, error) { return s.assistantInputOutcome(r, sub, id) })
}

func waitAssistantInput(ctx context.Context, interval time.Duration, outcome func() (string, error)) (any, error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		state, err := outcome()
		if err != nil {
			return nil, err
		}
		switch state {
		case "submitted", "cancelled", "expired", "valid", "invalid", "stale", "unavailable":
			return map[string]string{"status": state}, nil
		case "":
		default:
			return nil, unavailableTool
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}
