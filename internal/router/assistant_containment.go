// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"net/http"
)

type reviewedContainmentDomainKey struct{}

// The console can suspend. Release requires credentials on the admin listener.
func suspensionBody(id string) json.RawMessage {
	body, _ := json.Marshal(callerContainmentRequest{CallerID: id, Action: "suspend", Reason: "operator-reviewed"})
	return body
}

// Resolve the stored caller on both proposal and review. The global primary
// decision belongs to the registry; the caller decision belongs to its row.
func (s *Service) suspensionDomain(r *http.Request, sub adminAuthSubject, op Operation, id string) (string, bool) {
	if !consoleResourceID.MatchString(id) {
		return "", false
	}
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true); denied {
		return "", false
	}
	target, err := http.NewRequestWithContext(r.Context(), op.Method, op.Path, nil)
	if err != nil {
		return "", false
	}
	target.SetPathValue("id", id)
	domain, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, target)
	if err != nil || domain == "" || (sub.domain != AdminGlobalDomain && sub.domain != domain) {
		return "", false
	}
	sub.domain = domain
	_, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, false)
	return domain, !denied
}

// The canonical caller handler supplies the domain read inside its transaction.
// Restrict its secondary decisions to the domain on the confirmed approval.
func callerDecisionContext(r *http.Request, rowDomain string) (context.Context, bool) {
	ctx := r.Context()
	reviewed, bound := ctx.Value(reviewedContainmentDomainKey{}).(string)
	if !bound {
		return ctx, true
	}
	d, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	if !ok || reviewed != rowDomain || d.method != http.MethodPost || d.path != "/admin/v1/containment" {
		return ctx, false
	}
	d.targetDomain = reviewed
	return context.WithValue(ctx, consoleDispatchKey{}, d), true
}
