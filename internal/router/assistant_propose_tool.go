// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
)

// Pi can prepare a change. Applying it requires the trusted browser session.
const proposeCallerEdit = "proposeCallerEdit"
const proposeCallerQuota = "proposeCallerQuota"
const proposeCallerRevocation = "proposeCallerRevocation"

func assistantProposalOperation(name string) string {
	switch name {
	case proposeCallerEdit:
		return "updateCaller"
	case proposeCallerQuota:
		return "updateCallerQuota"
	case proposeCallerRevocation:
		return "revokeCaller"
	default:
		return ""
	}
}

func assistantProposalDefinition(name string) map[string]any {
	props := map[string]any{"id": map[string]any{"type": "string", "description": "Caller resource ID from the caller inventory."}}
	required := []string{"id"}
	desc := "Prepare revocation of a caller key. The operator must confirm in the console."
	if name == proposeCallerEdit {
		names := map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
		rate := map[string]any{"remove": map[string]any{"type": "array", "items": map[string]any{"type": "string", "enum": []string{"rpm", "tpm", "concurrent"}}}}
		for _, field := range []string{"rpm", "tpm", "concurrent"} {
			rate[field] = map[string]any{"type": "integer", "minimum": 1}
		}
		props["patch"] = map[string]any{"type": "object", "additionalProperties": false, "minProperties": 1, "properties": map[string]any{
			"allow": names, "rate": map[string]any{"type": "object", "properties": rate, "additionalProperties": false},
			"labels": map[string]any{"type": "object", "additionalProperties": map[string]any{"type": "string"}},
		}}
		required = append(required, "patch")
		desc = "Prepare a caller edit for operator confirmation. Supply only requested fields. allow and labels replace their entire collections. Positive rpm, tpm and concurrent set rate limits; rate.remove explicitly clears named limits. Use only non-secret descriptive labels."
	}
	if name == proposeCallerQuota {
		number := map[string]any{"type": "integer", "minimum": 0}
		budget := map[string]any{"type": "object", "properties": map[string]any{"requests": number, "tokens": number}, "additionalProperties": false, "required": []string{"requests", "tokens"}}
		props["quota"] = map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{"day": budget, "month": budget, "soft_pct": map[string]any{"type": "integer", "minimum": 0, "maximum": 100}}, "required": []string{"day", "month", "soft_pct"}}
		required = append(required, "quota")
		desc = "Prepare a replacement caller quota for confirmation. Read the current quota first and preserve limits the operator did not ask to change."
	}
	return map[string]any{"type": "function", "function": map[string]any{"name": name, "description": desc, "parameters": map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}}}
}

func (s *Service) assistantPrepareProposal(r *http.Request, sub adminAuthSubject, name string, args json.RawMessage) (consoleWriteProposal, error) {
	var input struct {
		ID    string          `json:"id"`
		Patch json.RawMessage `json:"patch"`
		Quota json.RawMessage `json:"quota"`
	}
	var empty consoleWriteProposal
	d := json.NewDecoder(bytes.NewReader(args))
	d.DisallowUnknownFields()
	if len(args) > 4096 || d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || !consoleResourceID.MatchString(input.ID) {
		return empty, invalidToolArgs
	}
	var body json.RawMessage
	switch name {
	case proposeCallerEdit:
		if len(input.Patch) == 0 || len(input.Quota) != 0 {
			return empty, invalidToolArgs
		}
		body = input.Patch
	case proposeCallerQuota:
		if len(input.Quota) == 0 || len(input.Patch) != 0 {
			return empty, invalidToolArgs
		}
		body, _ = json.Marshal(map[string]json.RawMessage{"quota": input.Quota})
	case proposeCallerRevocation:
		if len(input.Quota) != 0 || len(input.Patch) != 0 {
			return empty, invalidToolArgs
		}
	default:
		return empty, missingToolData
	}
	return s.proposeConsoleWrite(r, sub, assistantProposalOperation(name), map[string]string{"id": input.ID}, body)
}

// Only these host-defined messages may cross the tool boundary.
type assistantToolError struct {
	Class   string `json:"class"`
	Message string `json:"message"`
}

func (e assistantToolError) Error() string { return e.Message }

var (
	invalidToolArgs = assistantToolError{"invalid-arguments", "Check the tool schema and retry with valid arguments."}
	forbiddenTool   = assistantToolError{"forbidden", "This session cannot access the requested data."}
	missingToolData = assistantToolError{"not-found", "The requested operation or report data was not found."}
	unavailableTool = assistantToolError{"unavailable", "The report service is unavailable."}
)

// consoleProposalTurn keeps discovery and dispatch tied to the same authenticated run.
type consoleProposalTurn struct {
	registryOps []string
	inputOps    []string
	event       func(string, map[string]any)
	service     *Service
	request     *http.Request
	subject     adminAuthSubject
	tools       map[string]bool
	quotaCaller string
	emit        func(consoleWriteProposal)
}

func (s *Service) newConsoleProposalTurn(r *http.Request, sub adminAuthSubject) (*consoleProposalTurn, []any) {
	if _, ok := s.consoleBinding(r, sub); !ok || s.consoleWrites.mux == nil {
		return nil, nil
	}
	registry, err := s.adminV1ProductionRegistry()
	if err != nil {
		return nil, nil
	}
	turn := &consoleProposalTurn{service: s, request: r, subject: sub, tools: make(map[string]bool)}
	var defs []any
	turn.registryOps = s.assistantRegistryProposals(r, sub, registry)
	if len(turn.registryOps) > 0 {
		defs = append(defs, assistantRegistryProposalDefinition(turn.registryOps, registry))
		turn.tools[assistantRegistryProposalTool] = true
	}
	turn.inputOps = s.assistantInputOperations(r, sub, registry)
	if len(turn.inputOps) > 0 {
		defs = append(defs, assistantInputDefinition(turn.inputOps))
		turn.tools[assistantInputTool] = true
	}
	for _, name := range []string{proposeCallerEdit, proposeCallerQuota, proposeCallerRevocation} {
		op, ok := registry.Lookup(assistantProposalOperation(name))
		if !ok {
			continue
		}
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, false); denied {
			continue
		}
		if name == proposeCallerQuota {
			if _, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminQuotas, authzActionRead, false); denied {
				continue
			}
			turn.tools["getCallerQuota"] = true
			defs = append(defs, map[string]any{"type": "function", "function": map[string]any{"name": "getCallerQuota", "description": "Read the effective quota before preparing an edit for this caller.", "parameters": map[string]any{"type": "object", "properties": map[string]any{"id": map[string]any{"type": "string", "maxLength": 128}}, "required": []string{"id"}, "additionalProperties": false}}})
		}
		turn.tools[name] = true
		defs = append(defs, assistantProposalDefinition(name))
	}
	if len(defs) == 0 {
		return nil, nil
	}
	return turn, defs
}

func (t *consoleProposalTurn) readQuota(raw string) (string, error) {
	var input struct {
		ID string `json:"id"`
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 4096 || d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || !consoleResourceID.MatchString(input.ID) {
		return "", invalidToolArgs
	}
	cfg, _, err := t.service.assistantQuotaConfig(t.request)
	if err != nil {
		return "", err
	}
	for _, caller := range cfg.Callers {
		if caller.ID != input.ID {
			continue
		}
		sub := t.subject
		domain := authzDomainForProjectEnvironment(caller.Project, caller.Environment)
		if sub.domain != AdminGlobalDomain && sub.domain != domain {
			break
		}
		sub.domain = domain
		if _, _, denied := t.service.reportsAuthorize(t.request, sub, authzObjectAdminQuotas, authzActionRead, false); denied {
			break
		}
		resolved, err := cfg.ResolveCallerQuota(caller)
		if err != nil {
			return "", unavailableTool
		}
		b, err := json.Marshal(map[string]any{"caller_id": input.ID, "effective_quota": resolved})
		if err == nil {
			t.quotaCaller = input.ID
		}
		return string(b), err
	}
	return "", missingToolData
}

func (t *consoleProposalTurn) prepare(name, raw string) error {
	if !t.tools[name] {
		return forbiddenTool
	}
	if name == proposeCallerQuota && t.quotaCaller != "" {
		var args struct {
			ID string `json:"id"`
		}
		if json.Unmarshal([]byte(raw), &args) != nil || args.ID != t.quotaCaller {
			return invalidToolArgs
		}
	}
	var proposal consoleWriteProposal
	var err error
	if name == assistantRegistryProposalTool {
		proposal, err = t.service.prepareRegistryProposal(t.request, t.subject, t.registryOps, []byte(raw))
	} else {
		proposal, err = t.service.assistantPrepareProposal(t.request, t.subject, name, []byte(raw))
	}
	if err == nil {
		t.emit(proposal)
	}
	return err
}
