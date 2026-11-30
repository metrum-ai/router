// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"net/http"
)

// dispatchStructuredFile accepts one request built from a validated file record.
// The file handler authenticates the parent, checks CSRF and the confirmed preview,
// selects the registry operation, and supplies its path values, revision and replay key.
func (s *Service) dispatchStructuredFile(parent *http.Request, subject adminAuthSubject, op Operation, w http.ResponseWriter, request *http.Request) {
	owner, ok := s.consoleBinding(parent, subject)
	if !ok {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	mux := s.consoleWrites.mux
	if mux == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if _, pattern := mux.Handler(request); pattern != op.Pattern() || !adminOperationMutates(op) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if status, _, denied := s.reportsAuthorize(parent, subject, "admin:assistant", "use", false); denied {
		w.WriteHeader(status)
		return
	}
	domain := AdminGlobalDomain
	switch op.Domain {
	case AdminDomainCallerTarget:
		target, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, request)
		if err != nil || target == "" || (owner.domain != AdminGlobalDomain && owner.domain != target) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		domain = target
	case AdminDomainGlobal, AdminDomainGlobalWildcard:
	default:
		w.WriteHeader(http.StatusForbidden)
		return
	}
	actor := Principal{Kind: "console", Subject: owner.subject, Issuer: owner.source, CredentialID: owner.credential, consoleDomain: owner.domain}
	dispatch := consoleDispatch{svc: s, actor: actor, method: request.Method, path: request.URL.EscapedPath(), targetDomain: domain}
	ctx := context.WithValue(parent.Context(), consoleDispatchKey{}, dispatch)
	mux.ServeHTTP(w, request.WithContext(ctx))
}
