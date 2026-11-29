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

var assistantInputFormOperations = []string{"issueAdminKey", "rotateAdminKey", "labelTrainingOutcome", savePostureReport, "registerAdminClientCredential", "revokeAdminClientCredential", "createAdminClient", "updateAdminClient", "createPolicySet", "replacePolicySet", "createPolicyRule", "replacePolicyRule", "createPolicyRoleMembership", "replacePolicyRoleMembership", "validateProvider", "validateConfigGroupTargets", "issueCaller", "putProject", "putRetentionPolicy", "putConfigGroup", "putProvider", "putProjectMembership", "putProjectEnvironmentMembership", "bulkConfigGroupTargets", "startConfigGroupShadow", "addConfigGroupTarget", "replaceConfigGroupTargets", "rollbackConfigGroup", "rollbackConfigSet", "updateCaller", "updateCallerQuota"}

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
		if id == "labelTrainingOutcome" && !s.securityReportsEnabled() {
			continue
		}
		op, ok := registry.Lookup(id)
		if !ok || !s.policyProposalAllowed(r, sub, op) || assistantOperationPolicies[id].Class != assistantPropose {
			continue
		}
		if consoleClientForm(id) && !s.consoleClientAllowed(sub, op) {
			continue
		}
		if op.Domain == AdminDomainProject && strings.Contains(sub.domain, "/") {
			continue
		}
		if partialConfigOperation(id) && !s.partialReadAllowed(r, sub, registry, id) {
			continue
		}
		if id == savePostureReport && !s.cfg.Server.AdminReports.Security.Enabled {
			continue
		}
		readID := ""
		switch {
		case rollbackFormOperation(id):
			readID = "listConfigSets"
		case id == "updateCallerQuota":
			readID = "getCallerQuota"
		case id == "issueCaller":
			readID = "listConfigGroups"
		case targetFormOperation(id) || id == "startConfigGroupShadow":
			readID = "listModelCatalog"
		}
		if readID != "" {
			resource, ok := registry.Lookup(readID)
			if !ok {
				continue
			}
			if _, _, denied := s.reportsAuthorize(r, sub, resource.Object, resource.Action, resource.Domain == AdminDomainGlobal); denied {
				continue
			}
		}
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, op.Domain == AdminDomainGlobal); !denied {
			allowed = append(allowed, id)
		}
	}
	return allowed
}

var assistantInputHints = map[string]string{
	"issueAdminKey": "Supply empty params and request expires_at (RFC 3339).", "rotateAdminKey": "Supply id and request overlap (a duration such as 0s or 5m).",
	"createPolicySet":                 "Supply empty params; request id,name,version and at least one complete indexed row: rules.0.subject_or_role, rules.0.domain, rules.0.object, rules.0.action or role_memberships.0.subject, role_memberships.0.role, role_memberships.0.domain.",
	"createPolicyRule":                "Supply set_id. Request subject_or_role, domain, object, action.",
	"createPolicyRoleMembership":      "Supply set_id. Request subject, role, domain.",
	"replacePolicySet":                "Supply set_id; request at least one complete indexed row: rules.0.subject_or_role, rules.0.domain, rules.0.object, rules.0.action or role_memberships.0.subject, role_memberships.0.role, role_memberships.0.domain.",
	"replacePolicyRule":               "Supply set_id, record_id. Request subject_or_role, domain, object, action.",
	"replacePolicyRoleMembership":     "Supply set_id, record_id. Request subject, role, domain.",
	"registerAdminClientCredential":   "Supply only client. Request kind, id and expires_at. The operator identifies an existing public credential in the trusted form.",
	"revokeAdminClientCredential":     "Supply only client and request id. The operator selects its registered credential.",
	"createAdminClient":               "Supply the new client ID and request id and name. The operator enters both fields.",
	"updateAdminClient":               "Supply the existing client ID and request name. The operator enters the name.",
	savePostureReport:                 "Supply empty params and request report. The operator enters observed check outcomes. Never suggest results.",
	"labelTrainingOutcome":            "Supply request_id. Request task_hash, task_success, schema_valid and quality. seed and expected_final are optional. The operator enters label metadata privately. Never request captured text, tool calls or suggestions.",
	"validateProvider":                "Supply provider. Request base_url and dialect. api_key_env is an optional host reference.",
	"validateConfigGroupTargets":      "Supply group and request targets.",
	"putProject":                      "Supply project. Request name, description, status, budget.daily_usd, budget.monthly_usd, budget.alert_thresholds or environments.<existing-id>.name, description or status.",
	"putRetentionPolicy":              "Supply empty params. Request retention.enabled, retention.dry_run, retention.default_batch_size or retention.classes.<existing-data-class>.<enabled,retention_days,batch_size,require_finalized_rollup>.",
	"issueCaller":                     "Supply project and environment. Request owner_user and allow. key_slug is optional.",
	"putConfigGroup":                  "Supply group. Request strategy, attempt_timeout_ms or initial catalog targets for a new group.",
	"putProjectMembership":            "Supply project. Request user_id and role. status is optional.",
	"putProjectEnvironmentMembership": "Supply project and environment. Request user_id and role. status is optional.",
	"putProvider":                     "Supply provider. Request base_url, dialect and api_key_env for creation, or api_key_env for a credential reference edit. The operator enters the host reference name in the form.",
	"addConfigGroupTarget":            "Supply group and request target.",
	"replaceConfigGroupTargets":       "Supply group and request targets.",
	"bulkConfigGroupTargets":          "Supply group and request changes.",
	"startConfigGroupShadow":          "Supply group and request model_ref, sample_rate and max_requests.",
	"rollbackConfigGroup":             "Supply group and request set_id.",
	"rollbackConfigSet":               "Supply empty params and request set_id.",
	"updateCaller":                    "Supply the caller id.",
	"updateCallerQuota":               "Supply the caller id. Request the quota fields the operator wants to change.",
}

func assistantInputDefinition(operations []string) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	var instructions []string
	for _, operation := range operations {
		if hint := assistantInputHints[operation]; hint != "" {
			instructions = append(instructions, operation+": "+hint)
		}
	}
	return map[string]any{"type": "function", "function": map[string]any{
		"name":        assistantInputTool,
		"description": "Open a trusted browser form for the requested change. Supply resource identifiers in params and request-body field paths in fields. " + strings.Join(instructions, " ") + " The router supplies choices and current values. Never ask for credentials in chat. Wait for the status. Submitted means the operator can review the proposal. Applying it requires a separate confirmation.",
		"parameters": map[string]any{"type": "object", "additionalProperties": false, "required": []string{"operation", "params", "fields"}, "properties": map[string]any{
			"operation":   map[string]any{"type": "string", "enum": operations},
			"params":      map[string]any{"type": "object", "properties": map[string]any{"client": text, "request_id": text, "set_id": text, "record_id": text, "group": text, "provider": text, "id": text, "project": text, "environment": text}, "additionalProperties": false},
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
