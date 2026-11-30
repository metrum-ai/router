// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"net/http"
)

type reviewedContainmentDomainKey struct{}

func containmentBody(id, action string) json.RawMessage {
	body, _ := json.Marshal(callerContainmentRequest{CallerID: id, Action: action, Reason: "operator-reviewed"})
	return body
}

// Resolve the stored caller on both proposal and review. The global primary
// decision belongs to the registry; the caller decision belongs to its row.
func (s *Service) containmentDomain(r *http.Request, sub adminAuthSubject, op Operation, id string) (string, bool) {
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

// Keep the reviewed grant requirement through replay, when a successful
// resume has already cleared the suspension source.
func (s *Service) authorizeResume(r *http.Request, sub adminAuthSubject, domain, id string, required, submitting bool) (bool, bool) {
	cfg, _, err := s.assistantQuotaConfig(r)
	if err != nil {
		return required, false
	}
	for _, caller := range cfg.Callers {
		if caller.ID != id {
			continue
		}
		if authzDomainForProjectEnvironment(caller.Project, caller.Environment) != domain || (submitting && caller.Status != accountStatusSuspended) {
			return required, false
		}
		required = required || (caller.Status == accountStatusSuspended && caller.ContainmentSource != "containment")
		if required {
			sub.domain = domain
			for _, action := range containmentCallerWriteActions {
				if _, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminCallers, action, false); denied {
					return required, false
				}
			}
		}
		return required, true
	}
	return required, false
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
