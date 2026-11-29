// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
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
