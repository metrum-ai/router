// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
)

const assistantRegistryProposalTool = "propose_change"

// These operations accept identifiers only from the model. Their body, method, path,
// confirmation phrase and revision are all resolved by the router.
func (s *Service) assistantRegistryProposals(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry) []string {
	if _, ok := s.consoleBinding(r, sub); !ok {
		return nil
	}
	var ids []string
	for _, op := range reg.Operations() {
		if consoleClientForm(op.ID) || !s.policyProposalAllowed(r, sub, op) || assistantOperationPolicies[op.ID].Class != assistantPropose || !consoleProposalContract(op) ||
			(op.Request != nil && !fixedConsoleBody(op) && op.ID != "containCaller") || op.SensitiveResponse != (op.ID == "rotateCaller") || (strings.Contains(op.Path, "...}") && op.ID != "removeConfigGroupTarget") {
			continue
		}
		switch op.Domain {
		case AdminDomainCredential:
			if op.ID != consoleDeleteAuditEvent {
				continue
			}
		case AdminDomainCapturedRow, AdminDomainGlobal, AdminDomainGlobalWildcard, AdminDomainCallerTarget, AdminDomainProject, AdminDomainProjectEnvironment:
		default:
			continue
		}
		if op.Domain == AdminDomainProject && strings.Contains(sub.domain, "/") {
			continue
		}
		if consoleClientOperation(op.ID) && !s.consoleClientAllowed(sub, op) {
			continue
		}
		global := op.Domain == AdminDomainGlobal || op.Domain == AdminDomainGlobalWildcard
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, global); denied {
			continue
		}
		permitted := true
		for _, check := range op.ChecksFor(nil) {
			if _, _, denied := s.reportsAuthorize(r, sub, check.Object, check.Action, global); denied {
				permitted = false
				break
			}
		}
		if permitted {
			ids = append(ids, op.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func assistantRegistryProposalDefinition(ids []string, reg *AdminV1Registry) map[string]any {
	var routes []string
	for _, id := range ids {
		op, _ := reg.Lookup(id)
		routes = append(routes, id+" "+op.Path)
	}
	return map[string]any{"type": "function", "function": map[string]any{
		"name":        assistantRegistryProposalTool,
		"description": "Prepare an operation for console confirmation. Supply only the named resource identifiers in params. For containCaller supply id and action (suspend or resume). For removeConfigGroupTarget use group and target_id (provider/model reference). Available routes: " + strings.Join(routes, "; "),
		"parameters": map[string]any{"type": "object", "required": []string{"operation", "params"}, "additionalProperties": false,
			"properties": map[string]any{"operation": map[string]any{"type": "string", "enum": ids}, "params": map[string]any{"type": "object", "maxProperties": 8, "additionalProperties": map[string]any{"type": "string", "maxLength": 128}}}},
	}}
}

func (s *Service) prepareRegistryProposal(r *http.Request, sub adminAuthSubject, ids []string, raw json.RawMessage) (consoleWriteProposal, error) {
	var in struct {
		Operation string            `json:"operation"`
		Params    map[string]string `json:"params"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 4096 || d.Decode(&in) != nil || d.Decode(&struct{}{}) != io.EOF || in.Params == nil || len(in.Params) > 8 {
		return consoleWriteProposal{}, invalidToolArgs
	}
	if !slices.Contains(ids, in.Operation) {
		return consoleWriteProposal{}, forbiddenTool
	}
	return s.proposeConsoleWrite(r, sub, in.Operation, in.Params, nil)
}
