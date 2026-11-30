// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
)

const assistantChangeTool = "console_change"

func assistantChangeDefinition() map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{
		"name": assistantChangeTool, "description": "For an operator-requested administrative change or its follow-up, call with {} to discover authorized form and proposal tools. Then call again with tool and arguments from the returned definition. Discover only when the operator asks to open a form or prepare a change, including a continuation. Use read and rendering tools for reports and visuals. Explain how a change works without opening a form unless requested. This tool cannot confirm or apply a proposal.",
		"parameters": map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"tool": map[string]any{"type": "string"}, "arguments": map[string]any{"type": "object", "additionalProperties": true},
		}},
	}}
}

type assistantChangeManifest struct {
	inputOps, registryProposals []string
	definitions                 []map[string]any
	offered                     map[string]bool
}

// Both runners bind tools once per run. Resolve nested calls only against
// this turn's discovery result and pass them to the normal named dispatcher.
func (m *assistantChangeManifest) resolve(raw json.RawMessage) (string, json.RawMessage, error) {
	var in struct {
		Tool      *string
		Arguments json.RawMessage
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if len(bytes.TrimSpace(raw)) == 0 || bytes.TrimSpace(raw)[0] != '{' || dec.Decode(&in) != nil || dec.Decode(new(any)) != io.EOF {
		return "", nil, invalidToolArgs
	}
	if in.Tool == nil && in.Arguments == nil {
		m.offered = make(map[string]bool, len(m.definitions))
		for _, def := range m.definitions {
			m.offered[def["function"].(map[string]any)["name"].(string)] = true
		}
		return "", nil, nil
	}
	if in.Tool == nil || len(in.Arguments) == 0 || in.Arguments[0] != '{' {
		return "", nil, invalidToolArgs
	}
	if m.offered[*in.Tool] {
		for _, def := range m.definitions {
			if def["function"].(map[string]any)["name"] == *in.Tool {
				return *in.Tool, in.Arguments, nil
			}
		}
	}
	return "", nil, forbiddenTool
}

// Refresh uses the current policy revision even if the original request pinned
// an earlier one. Discovery state belongs only to this run.
func (m *assistantChangeManifest) refresh(s *Service, r *http.Request, sub adminAuthSubject) error {
	fresh, err := s.freshInputSubject(r, sub)
	if err != nil || !s.assistantReportGrant(r, fresh, "admin:assistant", "use") {
		return forbiddenTool
	}
	current := s.consoleChangeManifest(r, fresh)
	current.offered = m.offered
	*m = current
	return nil
}

func (s *Service) consoleChangeManifest(r *http.Request, sub adminAuthSubject) assistantChangeManifest {
	var changes assistantChangeManifest
	if _, ok := s.consoleBinding(r, sub); !ok || s.consoleWrites.mux == nil {
		return changes
	}
	registry, err := s.adminV1ProductionRegistry()
	if err != nil {
		return changes
	}
	changes.registryProposals = s.assistantRegistryProposals(r, sub, registry)
	if len(changes.registryProposals) > 0 {
		changes.definitions = append(changes.definitions, assistantRegistryProposalDefinition(changes.registryProposals, registry))
	}
	changes.inputOps = s.assistantInputOperations(r, sub, registry)
	if len(changes.inputOps) > 0 {
		changes.definitions = append(changes.definitions, assistantInputDefinition(changes.inputOps))
	}
	for _, name := range []string{proposeCallerEdit, proposeCallerQuota, proposeCallerRevocation} {
		op, ok := registry.Lookup(assistantProposalOperation(name))
		if !ok {
			continue
		}
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, op.Domain == AdminDomainGlobal); !denied {
			changes.definitions = append(changes.definitions, assistantProposalDefinition(name))
		}
	}
	return changes
}
