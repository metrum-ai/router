// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
)

func policyPreviewRead(op Operation) bool {
	return (op.ID == "simulatePolicySet" || op.ID == "validatePolicySet") && op.Method == http.MethodPost && op.NoSideEffect && op.Domain == AdminDomainGlobal && op.Object == "admin:policy" && op.Action == "read"
}

func (s *Service) assistantPolicyPreview(r *http.Request, sub adminAuthSubject, op Operation, args map[string]string) (any, error) {
	if s.consoleAdminMux == nil {
		return nil, unavailableTool
	}
	fresh, err := s.freshConsoleSubject(r, sub)
	if err != nil {
		return nil, err
	}
	if _, _, denied := s.reportsAuthorize(r, fresh, "admin:assistant", "use", false); denied || !s.policyPreviewAllowed(r, fresh, op) {
		return nil, forbiddenTool
	}
	body := []byte("{}")
	if op.ID == "simulatePolicySet" {
		body, _ = json.Marshal(policySimulationRequest{Object: args["object"], Action: args["action"]})
	}
	path := strings.Replace(op.Path, "{set_id}", args["set_id"], 1)
	actor := Principal{Kind: "console", Subject: fresh.subject, Issuer: fresh.source, CredentialID: fresh.credentialID, consoleDomain: fresh.domain}
	ctx := context.WithValue(fresh.authContext, consoleDispatchKey{}, consoleDispatch{s, actor, op.Method, path, AdminGlobalDomain})
	req, err := http.NewRequestWithContext(ctx, op.Method, path, bytes.NewReader(body))
	if err != nil {
		return nil, invalidToolArgs
	}
	req.RemoteAddr = r.RemoteAddr
	req.Header.Set("Content-Type", "application/json")
	discard := httptest.NewRecorder()
	discard.Body = nil
	out := newAdminCaptureWriter(discard, nil, 4096)
	s.consoleAdminMux.ServeHTTP(out, req)
	if out.Status() != 200 {
		if out.Status() == 403 {
			return nil, forbiddenTool
		}
		return nil, unavailableTool
	}
	if out.Overflowed() {
		return nil, unavailableTool
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(out.buffer.Bytes(), &doc) != nil {
		return nil, unavailableTool
	}
	var revision int64
	if doc["revision"] == nil || json.Unmarshal(doc["revision"], &revision) != nil {
		return nil, unavailableTool
	}
	row := map[string]any{"revision": revision}
	keys := []string{"allowed"}
	if op.ID == "validatePolicySet" {
		keys = []string{"valid", "can_activate"}
	}
	for _, k := range keys {
		var value *bool
		if json.Unmarshal(doc[k], &value) != nil || value == nil {
			return nil, unavailableTool
		}
		row[k] = *value
	}
	return assistantRegistryRows{Rows: []map[string]any{row}}, nil
}

type assistantRegistryRows struct {
	Rows []map[string]any `json:"rows"`
}

var policyPreviewOperations = []string{"validatePolicySet", "simulatePolicySet"}

func (s *Service) policyPreviewAllowed(r *http.Request, sub adminAuthSubject, op Operation) bool {
	if !policyPreviewRead(op) || op.SensitiveResponse || assistantOperationPolicies[op.ID].Class != assistantRead || len(op.ExtraChecks) != 0 {
		return false
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return false
	}
	_, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true)
	return !denied
}

func (reader assistantReportReader) policyDefinitions() []any {
	s := reader.service
	reg, err := s.adminV1ProductionRegistry()
	if err != nil || s.consoleAdminMux == nil {
		return nil
	}
	var defs []any
	for _, id := range policyPreviewOperations {
		op, ok := reg.Lookup(id)
		if !ok || !s.policyPreviewAllowed(reader.request, reader.subject, op) {
			continue
		}
		keys := []string{"set_id"}
		if id == "simulatePolicySet" {
			keys = append(keys, "object", "action")
		}
		props := map[string]any{}
		for _, k := range keys {
			props[k] = map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
		}
		defs = append(defs, map[string]any{"type": "function", "function": map[string]any{"name": id, "description": op.Summary, "parameters": map[string]any{"type": "object", "properties": props, "required": keys, "additionalProperties": false}}})
	}
	return defs
}

func (s *Service) assistantRegistryRead(r *http.Request, sub adminAuthSubject, id string, raw json.RawMessage) (any, error) {
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return nil, unavailableTool
	}
	op, ok := reg.Lookup(id)
	if !ok || !s.policyPreviewAllowed(r, sub, op) {
		return nil, forbiddenTool
	}
	var args map[string]string
	if len(raw) > 512 || json.Unmarshal(raw, &args) != nil || !validCatalogSegment(args["set_id"]) {
		return nil, invalidToolArgs
	}
	if id == "simulatePolicySet" {
		if len(args) != 3 || !validCatalogSegment(args["object"]) || !validCatalogSegment(args["action"]) {
			return nil, invalidToolArgs
		}
	} else if len(args) != 1 {
		return nil, invalidToolArgs
	}
	return s.assistantPolicyPreview(r, sub, op, args)
}
