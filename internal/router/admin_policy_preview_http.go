// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
package router

import (
	"context"
	"errors"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"net/http"
	"sort"
	"strings"
)

type policyValidationDocument struct {
	Valid       bool   `json:"valid"`
	CanActivate bool   `json:"can_activate"`
	ReasonCode  string `json:"reason_code,omitempty"`
	Revision    int64  `json:"revision"`
	Hash        string `json:"hash,omitempty"`
}
type policyDiffDocument struct {
	Added      []string `json:"added"`
	Removed    []string `json:"removed"`
	BeforeHash string   `json:"before_hash"`
	AfterHash  string   `json:"after_hash"`
	Revision   int64    `json:"revision"`
}

type policySimulationRequest struct {
	Object string `json:"object"`
	Action string `json:"action"`
}

type policySimulationDocument struct {
	SetID       string `json:"set_id"`
	Revision    int64  `json:"revision"`
	Allowed     bool   `json:"allowed"`
	Decision    string `json:"decision"`
	Explanation string `json:"explanation"`
}

func policyPreviewOperationSpecs() []Operation {
	return []Operation{
		{ID: "simulatePolicySet", Method: "POST", Path: "/admin/v1/policy-sets/{set_id}/simulate", Summary: "Simulate a request against a candidate policy", Description: "Evaluate the authenticated caller in the global admin-policy domain. The response does not include policy rules.", Object: "admin:policy", Action: "read", Domain: AdminDomainGlobal, NoSideEffect: true, Request: policySimulationRequest{}, Response: policySimulationDocument{}, Errors: []int{400, 404, 422, 503}, RateClass: AdminRateClassRead, HandlerKey: "policy.set.simulate"},
		{ID: "validatePolicySet", Method: "POST", Path: "/admin/v1/policy-sets/{set_id}/validate", Summary: "Validate a stored policy candidate without changing state", Object: "admin:policy", Action: "read", Domain: AdminDomainGlobal, NoSideEffect: true, Request: struct{}{}, Response: policyValidationDocument{}, Errors: []int{404, 422, 503}, RateClass: AdminRateClassRead, HandlerKey: "policy.set.validate"},
		{ID: "diffPolicySet", Method: "GET", Path: "/admin/v1/policy-sets/{set_id}/diff", Summary: "Compare normalized policy content", Object: "admin:policy", Action: "read", Domain: AdminDomainGlobal, NoSideEffect: true, Response: policyDiffDocument{}, Errors: []int{404, 422, 503}, Query: []adminQueryParameter{{Name: "against", Required: true, Description: "Base policy set ID"}}, RateClass: AdminRateClassRead, HandlerKey: "policy.set.diff"},
	}
}

func (h *policyAdminHandler) simulate(w http.ResponseWriter, r *http.Request) {
	var input policySimulationRequest
	if !policyHTTPDecode(w, r, &input) {
		return
	}
	input.Object = strings.TrimSpace(input.Object)
	input.Action = strings.TrimSpace(input.Action)
	if input.Object == "" || input.Action == "" || len(input.Object) > 200 || len(input.Action) > 100 {
		writeAdminProblemCode(w, r, 400, "invalid-request", "")
		return
	}
	principal, ok := PrincipalFrom(r.Context())
	meta, hasMeta := AdminAuditMetaFrom(r.Context())
	if !ok || !hasMeta || strings.TrimSpace(meta.Domain) == "" {
		policyHTTPProblem(w, r, ErrAdminForbidden)
		return
	}
	dispatch, _ := r.Context().Value(consoleDispatchKey{}).(consoleDispatch)
	console := meta.OperationID == "simulatePolicySet" && meta.Domain == AdminGlobalDomain &&
		adminV1DecisionCoversPrimary(r.Context(), meta.Domain, "admin:policy", "read") &&
		dispatch.svc != nil && dispatch.svc.usage == h.store && dispatch.svc.validConsoleDecision(r.Context(), principal, meta.Domain)
	if err := validatePolicyPrincipalRequest(principal, meta.Domain, input.Object, input.Action, r.Context().Value(authorizationGuardKey{}) == true, false, !console); err != nil {
		policyHTTPProblem(w, r, err)
		return
	}
	if h.store == nil || h.deps.PublishedConfig == nil || h.deps.Build == nil {
		policyHTTPProblem(w, r, ErrAuthorizationUnavailable)
		return
	}
	result := policySimulationDocument{SetID: r.PathValue("set_id")}
	err := h.store.withPolicyResourceRead(r.Context(), func(tx *gorm.DB, revision int64) error {
		view, err := loadPolicyResource(tx, result.SetID)
		if err != nil {
			return err
		}
		if !policyViewWithinBounds(view) {
			return ErrInvalidPolicy
		}
		cfg := h.deps.PublishedConfig()
		if cfg == nil {
			return ErrAuthorizationUnavailable
		}
		candidate, err := h.deps.Build(tx, cfg, view.lines())
		if err != nil {
			return normalizePolicyMutationError(err)
		}
		result.Revision = revision
		if candidate.currentAuthorizer() == nil {
			return ErrAuthorizationUnavailable
		}
		mappedSubject := authorizationSubjectForPrincipal(principal, meta.Domain, input.Object, input.Action)
		var allowed bool
		if console && consoleGovernanceObject(input.Object) {
			allowed = candidate.currentAuthorizer().enforceConsoleGovernance(authorizationSubject{subject: mappedSubject, domain: meta.Domain, source: principal.Kind}, input.Object, input.Action)
		} else {
			var decisionErr error
			allowed, _, decisionErr = candidate.currentAuthorizer().explain(mappedSubject, meta.Domain, input.Object, input.Action)
			if decisionErr != nil {
				return ErrAuthorizationUnavailable
			}
		}
		if allowed {
			result.Allowed = true
			result.Decision = "allow"
			result.Explanation = "allowed by the deciding policy rule"
		} else {
			result.Decision = "deny"
			result.Explanation = "denied because no candidate policy rule allowed this request"
		}
		return nil
	})
	if err != nil {
		policyHTTPProblem(w, r, err)
		return
	}
	policyHTTPJSON(w, http.StatusOK, result.Revision, result)
}
func (s *usageStore) withPolicyResourceRead(ctx context.Context, read func(*gorm.DB, int64) error) error {
	if s == nil || s.db == nil || ctx == nil || read == nil || ctx.Err() != nil {
		return ErrAuthorizationUnavailable
	}
	s.policyMutationMu.Lock()
	defer s.policyMutationMu.Unlock()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row policyMutationRevision
		if err := tx.Clauses(clause.Locking{Strength: "SHARE"}).First(&row, 1).Error; err != nil {
			return ErrAuthorizationUnavailable
		}
		return read(tx, row.Revision)
	})
	return normalizePolicyMutationError(err)
}
func policyViewWithinBounds(view policyResourceView) bool {
	return len(view.Rules)+len(view.Memberships) <= maxPolicyGuardCandidateRows && len(view.Memberships) <= maxPolicyGuardMemberships
}

func (h *policyAdminHandler) validate(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength != 0 {
		var empty struct{}
		if !policyHTTPDecode(w, r, &empty) {
			return
		}
	}
	p, ok := PrincipalFrom(r.Context())
	if !ok {
		policyHTTPProblem(w, r, ErrAdminForbidden)
		return
	}
	var result policyValidationDocument
	err := h.store.withPolicyResourceRead(r.Context(), func(tx *gorm.DB, revision int64) error {
		result.Revision = revision
		view, err := loadPolicyResource(tx, r.PathValue("set_id"))
		if err != nil {
			return err
		}
		if !policyViewWithinBounds(view) {
			result.ReasonCode = "invalid-policy"
			return nil
		}
		lines := view.lines()
		for _, line := range lines {
			fields, err := parseCasbinPolicyLine(line)
			if err != nil {
				result.ReasonCode = "invalid-policy"
				return nil
			}
			if err := validateCasbinPolicyMutationFields(fields, "policy candidate"); err != nil {
				result.ReasonCode = "invalid-policy"
				return nil
			}
		}
		if h.deps.PublishedConfig == nil || h.deps.Build == nil || h.deps.Current == nil || h.deps.Enabled == nil {
			return ErrAuthorizationUnavailable
		}
		cfg := h.deps.PublishedConfig()
		if cfg == nil {
			return ErrAuthorizationUnavailable
		}
		current, err := h.deps.Current(tx, cfg)
		if err != nil || current == nil {
			return ErrAuthorizationUnavailable
		}
		candidate, err := h.deps.Build(tx, cfg, lines)
		if err != nil {
			return normalizePolicyMutationError(err)
		}
		enabled, err := h.deps.Enabled(cfg)
		if err != nil {
			return ErrAuthorizationUnavailable
		}
		result.Valid = true
		result.Hash = view.hash()
		err = guardPolicyMutation(r.Context(), p, current, candidate, enabled, "activate")
		if err == nil {
			result.CanActivate = true
			return nil
		}
		if errors.Is(err, ErrAuthorizationUnavailable) || errors.Is(err, ErrPolicyStale) {
			return err
		}
		_, result.ReasonCode = adminAuthorizationProblem(normalizePolicyMutationError(err))
		if errors.Is(err, ErrInvalidPolicy) {
			result.Valid = false
		}
		return nil
	})
	if err != nil {
		policyHTTPProblem(w, r, err)
		return
	}
	policyHTTPJSON(w, 200, result.Revision, result)
}
func (h *policyAdminHandler) diff(w http.ResponseWriter, r *http.Request) {
	against := r.URL.Query().Get("against")
	if strings.TrimSpace(against) == "" {
		writeAdminProblemCode(w, r, 400, "invalid-query", "")
		return
	}
	result := policyDiffDocument{Added: []string{}, Removed: []string{}}
	err := h.store.withPolicyResourceRead(r.Context(), func(tx *gorm.DB, revision int64) error {
		before, err := loadPolicyResource(tx, against)
		if err != nil {
			return err
		}
		after, err := loadPolicyResource(tx, r.PathValue("set_id"))
		if err != nil {
			return err
		}
		if !policyViewWithinBounds(before) || !policyViewWithinBounds(after) {
			return ErrInvalidPolicy
		}
		result.BeforeHash = before.hash()
		result.AfterHash = after.hash()
		result.Revision = revision
		counts := map[string]int{}
		for _, line := range before.lines() {
			counts[line]--
		}
		for _, line := range after.lines() {
			counts[line]++
		}
		for line, count := range counts {
			for count > 0 {
				result.Added = append(result.Added, line)
				count--
			}
			for count < 0 {
				result.Removed = append(result.Removed, line)
				count++
			}
		}
		sort.Strings(result.Added)
		sort.Strings(result.Removed)
		return nil
	})
	if err != nil {
		policyHTTPProblem(w, r, err)
		return
	}
	policyHTTPJSON(w, 200, result.Revision, result)
}
