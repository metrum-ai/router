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

// Each signature lists params in parentheses followed by browser field paths.
const policySetRows = "one full row: rules.0.{subject_or_role,domain,object,action} or role_memberships.0.{subject,role,domain}"

var assistantInputHints = map[string]string{
	"issueAdminKey":                   "() expires_at (RFC3339)",
	"rotateAdminKey":                  "(id) overlap (duration, e.g. 5m)",
	"createPolicySet":                 "() id,name,version + " + policySetRows,
	"replacePolicySet":                "(set_id) " + policySetRows,
	"createPolicyRule":                "(set_id) subject_or_role,domain,object,action",
	"replacePolicyRule":               "(set_id,record_id) subject_or_role,domain,object,action",
	"createPolicyRoleMembership":      "(set_id) subject,role,domain",
	"replacePolicyRoleMembership":     "(set_id,record_id) subject,role,domain",
	"registerAdminClientCredential":   "(client) kind,id,expires_at (existing public credential)",
	"revokeAdminClientCredential":     "(client) id (registered credential)",
	"createAdminClient":               "(client) id,name",
	"updateAdminClient":               "(client) name",
	savePostureReport:                 "() report (operator observations; no suggestions)",
	"labelTrainingOutcome":            "(request_id) task_hash,task_success,schema_valid,quality; optional seed,expected_final. No captured text, calls or suggestions",
	"validateProvider":                "(provider) base_url,dialect; optional host reference api_key_env",
	"validateConfigGroupTargets":      "(group) targets",
	"putProject":                      "(project) name,description,status,budget.{daily_usd,monthly_usd,alert_thresholds},environments.<existing-id>.{name,description,status}",
	"putRetentionPolicy":              "() retention.{enabled,dry_run,default_batch_size},retention.classes.<existing-class>.{enabled,retention_days,batch_size,require_finalized_rollup}",
	"issueCaller":                     "(project,environment) owner_user,allow; optional key_slug",
	"putConfigGroup":                  "(group) strategy,attempt_timeout_ms,targets (catalog; new group)",
	"putProjectMembership":            "(project) user_id,role; optional status",
	"putProjectEnvironmentMembership": "(project,environment) user_id,role; optional status",
	"putProvider":                     "(provider) create: base_url,dialect,api_key_env; edit: api_key_env (operator enters host reference)",
	"addConfigGroupTarget":            "(group) target",
	"replaceConfigGroupTargets":       "(group) targets",
	"bulkConfigGroupTargets":          "(group) changes",
	"startConfigGroupShadow":          "(group) model_ref,sample_rate,max_requests",
	"rollbackConfigGroup":             "(group) set_id",
	"rollbackConfigSet":               "() set_id",
	"updateCaller":                    "(id) allow,labels,rate.{rpm,tpm,concurrent,remove}",
	"updateCallerQuota":               "(id) quota.day.{requests,tokens},quota.month.{requests,tokens},quota.soft_pct",
}

func assistantInputDefinition(operations []string) map[string]any {
	text := map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
	var instructions []string
	for _, operation := range operations {
		if hint := assistantInputHints[operation]; hint != "" {
			instructions = append(instructions, operation+hint)
		}
	}
	return map[string]any{"type": "function", "function": map[string]any{
		"name":        assistantInputTool,
		"description": "Open a private browser form. Signatures: operation(params) fields; () means {}. Request only needed field paths; expand braces. Router supplies choices/prefill. Never ask for credentials in chat. Await status; submitted still needs confirmation.\n" + strings.Join(instructions, "\n"),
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
