// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/casbin/casbin/v2"
)

var (
	ErrPrivilegeEscalation = &AdminAuthorizationError{status: 403, code: "privilege-escalation"}
	ErrLastPolicyAdmin     = &AdminAuthorizationError{status: 409, code: "last-policy-admin"}
	ErrInvalidPolicy       = &AdminAuthorizationError{status: 422, code: "invalid-policy"}
)

// Bound submitted records (including duplicates) and effective compiled views
// before role-bundle cloning and subset checks. Serving policy loads are unchanged.
const (
	maxPolicyGuardCandidateRows       = 256
	maxPolicyGuardMemberships         = 64
	maxPolicyGuardCompiledRows        = 1024
	maxPolicyGuardCompiledMemberships = 256
)

const securityAdministratorRole = "security-admin"
const securityAdministratorCapability = internalAuthorizationSubjectPrefix + "security-admin-capability"

// Protected queries may only use immutable exact capability rows, not ordinary
// wildcard data grants or compatibility strings. Ordinary legacy queries retain
// their old literal/public-policy semantics, even for namespace-shaped strings.
func managementRoleMatch(args ...any) (any, error) {
	if len(args) != 3 {
		return false, fmt.Errorf("managementRoleMatch expects three strings")
	}
	subject, okSubject := args[0].(string)
	role, okRole := args[1].(string)
	object, okObject := args[2].(string)
	if !okSubject || !okRole || !okObject {
		return false, fmt.Errorf("managementRoleMatch expects three strings")
	}
	if !strings.HasPrefix(subject, managementGuardSubjectPrefix) {
		return true, nil
	}
	return object == securityAdministratorCapability && (role == securityAdministratorRole || role == emergencyAuthorizationRole), nil
}

// Only the internal guard evaluates a console actor against transaction-local
// views. Preserve its verified principal and bind each check to its exact view.
func pinConsolePolicyView(ctx context.Context, actor Principal, view *Service, domain string) context.Context {
	dispatch, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	if !ok || actor.Kind != "console" || dispatch.actor != actor {
		return ctx
	}
	dispatch.svc, dispatch.targetDomain = view, domain
	return context.WithValue(ctx, consoleDispatchKey{}, dispatch)
}

// simulatePolicyGuard is the private, audit-free entry point for synthetic
// checks. Only this file may call it; no handler can select simulation via the
// public Authorizer. Reauthentication of the actual mutation actor is separate.
func simulatePolicyGuard(ctx context.Context, snapshot *authorizer, principal Principal, domain, object, action string) error {
	if ctx == nil || ctx.Err() != nil {
		return ErrAuthorizationUnavailable
	}
	simulator := &Service{authorizer: snapshot, authorizationAudit: func(context.Context, Principal, string, string, string, error) error { return nil }}
	ctx = context.WithValue(ctx, legacyAuthorizationKey{}, struct{}{})
	ctx = context.WithValue(ctx, adminPolicyMutationKey{}, false)
	ctx = WithPrincipal(ctx, principal)
	ctx = context.WithValue(ctx, authorizationGuardKey{}, true)
	ctx = context.WithValue(ctx, authorizationRevisionKey{}, pinnedAuthorizationRevision{simulator, snapshot})
	return simulator.Authorize(pinConsolePolicyView(ctx, principal, simulator, domain), principal, domain, object, action)
}

// The caller must supply authoritative current/candidate snapshots built under
// the store mutation lock, with the SAME compatibility configuration, and an
// authoritative post-mutation enabled-credential inventory. Every authored
// candidate record passes online validation, including unchanged/duplicate
// records; synthesized rows are checked separately for effective scope changes.
// It does not persist anything or substitute for a transactional store guard.
type policyMutationAuthority struct {
	ctx     context.Context
	actor   Principal
	current *Service
}

// Authorization precedes ETag/resource checks and candidate construction. Its
// frozen view is retained through the whole-candidate guard and persistence.
func authorizePolicyMutationActor(ctx context.Context, actor Principal, current *Service, operation string) (policyMutationAuthority, error) {
	var denied policyMutationAuthority
	if ctx == nil || current == nil {
		return denied, ErrAuthorizationUnavailable
	}
	authenticated, present := PrincipalFrom(ctx)
	if !present || authenticated != actor || !(validMachinePrincipal(actor) || current.usage.consolePolicyActor(ctx, actor)) {
		return denied, ErrAdminForbidden
	}
	before := current.currentAuthorizer()
	if before == nil || before.enforcer == nil {
		return denied, ErrAuthorizationUnavailable
	}
	if operation != "write" && operation != "activate" && operation != "rollback" {
		return denied, ErrInvalidPolicy
	}
	current = &Service{authorizer: before, authorizationAudit: current.authorizationAudit, configSnapshot: current.configSnapshot, policyFreshness: current.policyFreshness, usage: current.usage}
	ctx = pinConsolePolicyView(ctx, actor, current, AdminGlobalDomain)
	// Override request pins, retaining real audit and freshness for this actor.
	ctx = context.WithValue(ctx, authorizationRevisionKey{}, pinnedAuthorizationRevision{current, before})
	ctx = context.WithValue(ctx, authorizationGuardKey{}, true)
	if err := current.Authorize(ctx, actor, AdminGlobalDomain, "admin:policy", operation); err != nil {
		return denied, err
	}
	if err := current.Authorize(ctx, actor, AdminGlobalDomain, securityAdministratorCapability, "administer"); err != nil {
		return denied, err
	}
	return policyMutationAuthority{ctx, actor, current}, nil
}

func guardPolicyMutation(ctx context.Context, actor Principal, current, candidate *Service, enabled []Principal, operation string) error {
	if candidate == nil {
		return ErrAuthorizationUnavailable
	}
	after := candidate.currentAuthorizer()
	if after == nil || after.enforcer == nil {
		return ErrAuthorizationUnavailable
	}
	// Freeze the supplied candidate before real actor audit callbacks run.
	// The transaction path instead constructs its candidate after authorization.
	candidate = &Service{authorizer: after}
	authority, err := authorizePolicyMutationActor(ctx, actor, current, operation)
	if err != nil {
		return err
	}
	return authority.guard(candidate, enabled)
}

func (authority policyMutationAuthority) guard(candidate *Service, enabled []Principal) error {
	ctx, actor, current := authority.ctx, authority.actor, authority.current
	if ctx == nil || current == nil || candidate == nil {
		return ErrAuthorizationUnavailable
	}
	before, after := current.currentAuthorizer(), candidate.currentAuthorizer()
	if before == nil || after == nil || after.enforcer == nil {
		return ErrAuthorizationUnavailable
	}
	candidate = &Service{authorizer: after}
	if len(after.authoredPolicy) > maxPolicyGuardCandidateRows {
		return ErrInvalidPolicy
	}
	memberships := 0
	for _, fields := range after.authoredPolicy {
		if len(fields) > 0 && fields[0] == "g" {
			memberships++
		}
		if memberships > maxPolicyGuardMemberships {
			return ErrInvalidPolicy
		}
		if err := validateCasbinPolicyMutationFields(fields, "candidate policy"); err != nil {
			return ErrInvalidPolicy
		}
	}
	oldP, err := before.enforcer.GetPolicy()
	if err != nil {
		return ErrAuthorizationUnavailable
	}
	newP, err := after.enforcer.GetPolicy()
	if err != nil {
		return ErrAuthorizationUnavailable
	}
	oldG, err := before.enforcer.GetGroupingPolicy()
	if err != nil {
		return ErrAuthorizationUnavailable
	}
	newG, err := after.enforcer.GetGroupingPolicy()
	if err != nil {
		return ErrAuthorizationUnavailable
	}
	if len(newP) > maxPolicyGuardCompiledRows || len(newG) > maxPolicyGuardCompiledMemberships {
		return ErrInvalidPolicy
	}
	oldPolicyRows, oldGroupRows := guardRowSet(oldP), guardRowSet(oldG)
	for _, row := range newP {
		if oldPolicyRows[guardRowKey(row)] {
			continue
		}
		if len(row) != 4 {
			return ErrInvalidPolicy
		}
		if strings.HasPrefix(row[0], compatibilitySubjectPrefix+"global:") {
			// These rows can change when public scoped policy is projected for legacy
			// credentials. They are literal global capabilities, not universal grants.
			if err := guardCeilingDecision(simulatePolicyGuard(ctx, before, actor, row[1], row[2], row[3])); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(row[0], internalAuthorizationSubjectPrefix) {
			return ErrAuthorizationUnavailable
		}
		if err := validateCasbinPolicyMutationFields(append([]string{"p"}, row...), "candidate policy"); err != nil {
			return ErrInvalidPolicy
		}
		if err := guardCeilingCheck(ctx, actor, current, oldP, row[1], row[2], row[3]); err != nil {
			return err
		}
	}
	for _, row := range newG {
		if oldGroupRows[guardRowKey(row)] {
			continue
		}
		if err := validateCasbinPolicyMutationFields(append([]string{"g"}, row...), "candidate role"); err != nil {
			return ErrInvalidPolicy
		}
		if err := guardRoleBundle(ctx, actor, current, after, oldP, newP, newG, row); err != nil {
			return err
		}
	}
	return guardLastNormalPolicyAdministrator(candidate, enabled)
}

// Compare opaque policy identities byte-for-byte. JSON normalizes invalid
// UTF-8 to replacement runes and can collapse distinct legacy CSV role names.
// Length prefixes also preserve embedded delimiters and field partitions.
func guardRowKey(row []string) string {
	var key strings.Builder
	for _, field := range row {
		key.WriteString(strconv.Itoa(len(field)))
		key.WriteByte(':')
		key.WriteString(field)
	}
	return key.String()
}

func guardRowSet(rows [][]string) map[string]bool {
	set := make(map[string]bool, len(rows))
	for _, row := range rows {
		set[guardRowKey(row)] = true
	}
	return set
}

func guardLiteralActions(pattern string) ([]string, bool) {
	actions := strings.Split(pattern, "|")
	for _, action := range actions {
		if action == "" || regexp.QuoteMeta(action) != action {
			return nil, false
		}
	}
	return actions, true
}

// Literal requests can reuse Authorize. Wildcard selectors require a structural
// universal-scope proof: a private '*' target is NOT a public wildcard domain.
// General regex languages are accepted only with exact existing-pattern proof.
func guardCeilingDecision(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, ErrAuthorizationUnavailable) {
		return ErrAuthorizationUnavailable
	}
	return ErrPrivilegeEscalation
}

func guardCeilingCheck(ctx context.Context, actor Principal, current *Service, policies [][]string, domain, object, pattern string) error {
	actions, literal := guardLiteralActions(pattern)
	// An object wildcard includes governance permissions the console itself
	// can exercise only through literal grants. Never delegate it as a bundle.
	if actor.Kind == "console" {
		if object == "*" {
			return ErrPrivilegeEscalation
		}
		if consoleGovernanceObject(object) {
			if !literal {
				return ErrPrivilegeEscalation
			}
			subject := authorizationSubject{subject: actor.Subject, domain: domain, source: actor.Kind}
			for _, action := range actions {
				if !current.currentAuthorizer().enforceConsoleGovernance(subject, object, action) {
					return ErrPrivilegeEscalation
				}
			}
			return nil
		}
	}
	if literal && domain != "*" && object != "*" {
		for _, action := range actions {
			if err := guardCeilingDecision(simulatePolicyGuard(ctx, current.currentAuthorizer(), actor, domain, object, action)); err != nil {
				return err
			}
		}
		return nil
	}
	if !literal {
		if !guardPatternCovered(actor, current.currentAuthorizer(), policies, domain, object, pattern, true) {
			return ErrPrivilegeEscalation
		}
		return nil
	}
	for _, action := range actions {
		if !guardPatternCovered(actor, current.currentAuthorizer(), policies, domain, object, action, false) {
			return ErrPrivilegeEscalation
		}
	}
	return nil
}

func guardPatternCovered(actor Principal, a *authorizer, policies [][]string, domain, object, action string, exactPattern bool) bool {
	subject := actor.Subject
	if actor.Kind == "emergency" {
		subject = emergencyAuthorizationSubject
	}
	for _, row := range policies {
		if len(row) != 4 {
			continue
		}
		// Original explicit '*' caller-row map scope is truly universal in
		// the object adapter. A synthesized global identity is NOT: it remains
		// a literal '*' target. Match the credential and raw key exactly; never
		// interpret map punctuation as an action language or share across kinds.
		if actor.Kind == "adminkey" && actor.CredentialID != "" && !exactPattern && object == authzObjectAdminCallers && row[1] == AdminGlobalDomain && row[3] == "" {
			identity := compatibilityIdentity(adminAuthSubject{subject: actor.Subject, source: "admin_key", credentialID: actor.CredentialID}, "object")
			if row[0] == identity && row[2] == object+":"+action {
				return true
			}
		}
		if strings.HasPrefix(row[0], internalAuthorizationSubjectPrefix) && row[0] != emergencyAuthorizationRole {
			continue
		}
		if (row[1] != domain && row[1] != "*") || (row[2] != object && row[2] != "*") {
			continue
		}
		if domain == "*" && row[1] != "*" || object == "*" && row[2] != "*" {
			continue
		}
		if !guardRoleApplies(a.enforcer, subject, row[0], domain) {
			continue
		}
		if exactPattern {
			if row[3] == action {
				return true
			}
			continue
		}
		match, err := actionMatch(action, row[3])
		if err == nil && match == true {
			return true
		}
	}
	return false
}

// HasLink uses the same Casbin role manager and hierarchy limit as the matcher.
// This is a subset-proof input, not another HTTP authorization decision point.
func guardRoleApplies(e *casbin.SyncedEnforcer, subject, role, domain string) bool {
	if subject == role {
		return true
	}
	local, err := e.GetRoleManager().HasLink(subject, role, domain)
	if err != nil {
		return false
	}
	global, err := e.GetRoleManager().HasLink(subject, role, "*")
	return err == nil && (local || global)
}

func guardRoleBundle(ctx context.Context, actor Principal, current *Service, candidate *authorizer, oldP, policies, groups [][]string, link []string) error {
	if len(link) != 3 {
		return ErrInvalidPolicy
	}
	// A fresh subject inheriting ONLY this role avoids accidentally counting the
	// recipient's unrelated existing grants, while preserving cycles and the
	// model's separate global/scoped graph semantics. Never mutate the candidate.
	probe := ""
	for i := 0; ; i++ {
		probe = fmt.Sprintf("policy-guard-probe:%d", i)
		collision := false
		for _, row := range policies {
			if row[0] == probe {
				collision = true
			}
		}
		for _, row := range groups {
			if row[0] == probe || row[1] == probe {
				collision = true
			}
		}
		if !collision {
			break
		}
	}
	clone, err := newAuthzEnforcer()
	if err != nil {
		return ErrAuthorizationUnavailable
	}
	for _, row := range policies {
		if _, err := clone.AddPolicy(row); err != nil {
			return ErrAuthorizationUnavailable
		}
	}
	for _, row := range groups {
		if _, err := clone.AddGroupingPolicy(row); err != nil {
			return ErrAuthorizationUnavailable
		}
	}
	if _, err := clone.AddGroupingPolicy(probe, link[1], link[2]); err != nil {
		return ErrAuthorizationUnavailable
	}
	domains := map[string]bool{link[2]: true}
	if link[2] == "*" {
		for _, row := range policies {
			domains[row[1]] = true
		}
		for _, row := range groups {
			domains[row[2]] = true
		}
	}
	for domain := range domains {
		for _, row := range policies {
			if strings.HasPrefix(row[0], internalAuthorizationSubjectPrefix) || strings.HasPrefix(row[2], internalAuthorizationSubjectPrefix) {
				continue
			}
			if row[1] != domain && row[1] != "*" {
				continue
			}
			if !guardRoleApplies(clone, probe, row[0], domain) {
				continue
			}
			if err := guardCeilingCheck(ctx, actor, current, oldP, domain, row[2], row[3]); err != nil {
				return err
			}
		}
	}
	return nil
}

// The inventory describes ENABLED normal credentials after this transaction,
// not arbitrary p/g subjects or the emergency principal. Simulation deliberately
// does not inherit the requesting actor's PrincipalFrom or request revision pin.
func guardLastNormalPolicyAdministrator(candidate *Service, enabled []Principal) error {
	if candidate == nil {
		return ErrAuthorizationUnavailable
	}
	snapshot := candidate.currentAuthorizer()
	if snapshot == nil || snapshot.enforcer == nil {
		return ErrAuthorizationUnavailable
	}
	for _, principal := range enabled {
		if principal.Kind == "emergency" || !validMachinePrincipal(principal) {
			continue
		}
		ctx := context.Background()
		if simulatePolicyGuard(ctx, snapshot, principal, AdminGlobalDomain, securityAdministratorCapability, "administer") == nil &&
			simulatePolicyGuard(ctx, snapshot, principal, AdminGlobalDomain, "admin:policy", "write") == nil &&
			simulatePolicyGuard(ctx, snapshot, principal, AdminGlobalDomain, "admin:policy", "activate") == nil {
			return nil
		}
	}
	return ErrLastPolicyAdmin
}
