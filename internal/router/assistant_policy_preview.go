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

func adminKeyRead(op Operation) bool {
	return op.Object == adminKeyObject && op.Method == http.MethodGet && (op.ID == "listAdminKeys" || op.ID == "getAdminKey")
}

func (s *Service) assistantMountedRead(r *http.Request, sub adminAuthSubject, op Operation, args map[string]string, projection assistantReadProjection) (any, error) {
	if s.consoleAdminMux == nil {
		return nil, unavailableTool
	}
	fresh, err := s.freshConsoleSubject(r, sub)
	if err != nil {
		return nil, err
	}
	if _, _, denied := s.reportsAuthorize(r, fresh, "admin:assistant", "use", false); denied || !s.assistantReadAllowed(r, fresh, op) {
		return nil, forbiddenTool
	}
	var body []byte
	if policyPreviewRead(op) {
		body = []byte("{}")
	}
	if op.ID == "simulatePolicySet" {
		body, _ = json.Marshal(policySimulationRequest{Object: args["object"], Action: args["action"]})
	}
	path := strings.Replace(op.Path, "{set_id}", args["set_id"], 1)
	path = strings.Replace(path, "{id}", args["id"], 1)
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
	limit := 4096
	if adminKeyRead(op) {
		limit = 65536
		if op.ID == "listAdminKeys" {
			req.URL.RawQuery = "limit=100"
		}
	}
	out := newAdminCaptureWriter(discard, nil, limit)
	s.consoleAdminMux.ServeHTTP(out, req)
	if out.Status() != 200 {
		return nil, assistantToolHTTPError(out.Status())
	}
	if out.Overflowed() {
		return nil, unavailableTool
	}
	return projection.project(out.buffer.Bytes())
}
