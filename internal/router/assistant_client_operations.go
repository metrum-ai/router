// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func clientNameForm(id string) bool { return id == "createAdminClient" || id == "updateAdminClient" }

func credentialForm(id string) bool {
	return id == "registerAdminClientCredential" || id == "revokeAdminClientCredential"
}
func consoleClientForm(id string) bool { return clientNameForm(id) || credentialForm(id) }

func consoleClientOperation(id string) bool {
	switch id {
	case "createAdminClient", "updateAdminClient", "deleteAdminClient", "disableAdminClient", "enableAdminClient", "registerAdminClientCredential", "revokeAdminClientCredential":
		return true
	}
	return false
}

func (s *Service) consoleClientAllowed(sub adminAuthSubject, op Operation) bool {
	if s.adminClients == nil || s.adminClients.db == nil {
		return false
	}
	switch op.ID {
	case "deleteAdminClient", "disableAdminClient", "revokeAdminClientCredential", "registerAdminClientCredential":
		if s.machineGeneration.Load() == nil {
			return false
		}
	}
	return consoleClientGrants(s.currentAuthorizer(), sub.subject, op.Action)
}

// The protected capability uses the same non-wildcard role-membership check as
// the policy mutation guard. Browser governance grants use literal actions.
func consoleClientGrants(a *authorizer, subject, action string) bool {
	who := authorizationSubject{subject: subject, domain: AdminGlobalDomain}
	return a.enforceConsoleGovernance(who, adminClientsObject, "get") &&
		a.enforceConsoleGovernance(who, adminClientsObject, action) &&
		a.enforceConsoleGovernance(who, "admin:policy", "write") &&
		a.permits(managementGuardIdentity(subject), AdminGlobalDomain, securityAdministratorCapability, "administer")
}

func clientFormBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var name string
	var out any
	if op.ID == "createAdminClient" {
		var body adminClientCreateBody
		if d.Decode(&body) != nil || !validAdminClientID(body.ID) || !validConsoleSegment(body.ID) {
			return nil, false
		}
		out, name = body, body.Name
	} else {
		var body adminClientUpdateBody
		if d.Decode(&body) != nil {
			return nil, false
		}
		out, name = body, body.Name
	}
	if d.Decode(&struct{}{}) != io.EOF || strings.TrimSpace(name) != name || name == "" || len(name) > 128 || strings.IndexFunc(name, unicode.IsControl) >= 0 || jsonContainsSecretShape(name) {
		return nil, false
	}
	safe, err := assistantFilterText(name)
	if err != nil || safe != name {
		return nil, false
	}
	b, err := json.Marshal(out)
	return b, err == nil
}

type clientApprovalGuardKey struct{}

var errClientTargetChanged = errors.New("reviewed admin client changed")

// Hash the stored lifecycle state, excluding volatile usage telemetry. Include
// every active credential binding, even when different kinds share an ID.
func clientTargetTag(db *gorm.DB, operation, id, credential string) (string, error) {
	if !validAdminClientID(id) || !validConsoleSegment(id) || jsonContainsSecretShape(id) || jsonContainsSecretShape(credential) {
		return "", invalidToolArgs
	}
	var row struct {
		ID, Name, Status     string
		CreatedAt, UpdatedAt time.Time
	}
	var bindings []struct {
		ID, Kind, Identity, Subject, Status string
		CreatedAt, ExpiresAt                time.Time
	}
	res := db.Raw("SELECT id,name,status,created_at,updated_at FROM "+adminClientTable+" WHERE id=?", id).Scan(&row)
	if res.Error != nil {
		return "", res.Error
	}
	if operation == "createAdminClient" {
		if res.RowsAffected != 0 {
			return "", errClientTargetChanged
		}
	} else {
		if row.ID == "" || row.Status == "deleted" {
			return "", errClientTargetChanged
		}
		switch operation {
		case "enableAdminClient":
			if row.Status != "disabled" {
				return "", errClientTargetChanged
			}
		case "disableAdminClient", "updateAdminClient", "registerAdminClientCredential":
			if row.Status != "active" {
				return "", errClientTargetChanged
			}
		}
		if err := db.Raw("SELECT id,kind,identity,subject,status,created_at,expires_at FROM "+adminClientCredentialTable+" WHERE client_id=? AND status='active' ORDER BY kind,id", id).Scan(&bindings).Error; err != nil {
			return "", err
		}
		if operation == "revokeAdminClientCredential" && credential != "" {
			found := false
			for _, c := range bindings {
				if c.ID == credential {
					found = true
					break
				}
			}
			if !found {
				return "", errClientTargetChanged
			}
		}
	}
	raw, err := json.Marshal([]any{operation, id, row, bindings})
	if err != nil {
		return "", err
	}
	return `"` + adminAuditHash(raw) + `"`, nil
}

func (s *Service) consoleTargetETag(r *http.Request, op Operation, params map[string]string) (string, error) {
	if op.ID == "rotateAdminKey" || op.ID == "revokeAdminKey" {
		return s.adminKeyTargetTag(r, params["id"])
	}
	if consoleClientOperation(op.ID) {
		if s.adminClients == nil {
			return "", unavailableTool
		}
		return clientTargetTag(s.adminClients.db.WithContext(r.Context()), op.ID, params["client"], params["credential"])
	}
	tag, _, err := s.consoleProposalETag(op.ID, r)
	return tag, err
}

// Every lifecycle writer, including machine credential registration, serializes
// on the same client before comparing or modifying its bindings. PostgreSQL
// needs a key lock even for an absent create target. SQLite serializes writes
// and refuses to upgrade a stale read transaction.
func (s *adminClientStore) mutate(ctx context.Context, op, id, credential string, candidate *adminClientCredential, change func(*gorm.DB) error) error {
	principal, authenticated := PrincipalFrom(ctx)
	console := authenticated && principal.Kind == "console"
	checkClientAuthority := op == "disableAdminClient" || op == "deleteAdminClient" || op == "revokeAdminClientCredential" ||
		candidate != nil
	service := s.owner
	if console {
		dispatch, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
		if !ok || dispatch.svc == nil || dispatch.svc.adminClients != s {
			return ErrAdminForbidden
		}
		service = dispatch.svc
	}
	write := func(view *Service, control *gorm.DB) error {
		return auditTransaction(control.WithContext(ctx), func(tx *gorm.DB) error {
			if tx.Dialector.Name() == "postgres" {
				if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext(?))", "router-admin-client:"+id).Error; err != nil {
					return err
				}
			}
			if console {
				if !service.usage.consolePolicyActor(ctx, principal) {
					return ErrAdminForbidden
				}
				registry, err := service.adminV1ProductionRegistry()
				if err != nil {
					return ErrAuthorizationUnavailable
				}
				operation, ok := registry.Lookup(op)
				if !ok || !consoleClientGrants(view.authorizer, principal.Subject, operation.Action) {
					return ErrAdminForbidden
				}
				expected, _ := ctx.Value(clientApprovalGuardKey{}).(string)
				if expected == "" || !consoleClientOperation(op) {
					return errClientTargetChanged
				}
				actual, err := clientTargetTag(tx, op, id, credential)
				if err != nil {
					return err
				}
				if actual != expected {
					return errClientTargetChanged
				}
			}
			if view != nil && checkClientAuthority {
				if err := service.adminClientCoverage(ctx, tx, view.authorizer, principal.Subject, id, candidate); err != nil {
					return err
				}
				now := s.now().UTC()
				if candidate == nil || candidate.ExpiresAt.Before(now.Add(30*24*time.Hour)) {
					inventory := adminClientPolicyInventory{base: generationInventory{generation: service.machineGeneration.Load(), keyTx: tx}, store: &adminClientStore{db: tx}, now: now, clientID: id, credentialID: credential, candidate: candidate}
					if candidate != nil {
						inventory.minimumExpiryTime = candidate.ExpiresAt
					}
					if err := service.guardPolicyAdministrationLockoutAgainst(view, service.configSnapshot.Load(), inventory); err != nil {
						return err
					}
				}
			}
			return change(tx)
		})
	}
	if !console && (!authenticated || !checkClientAuthority || service == nil) {
		return write(nil, s.db)
	}
	if console && (op == "createAdminClient" || op == "updateAdminClient" || op == "enableAdminClient") {
		if service.usage == nil {
			return ErrAuthorizationUnavailable
		}
		service.usage.policyMutationMu.Lock()
		defer service.usage.policyMutationMu.Unlock()
	}
	// Hold the authoritative policy revision until the separate control-plane
	// transaction commits. SQLite auditTransaction obtains its write lock first.
	return service.withLockedPolicyView(ctx, s.db, !console, write)
}

func (s *Service) withLockedPolicyView(ctx context.Context, control *gorm.DB, legacyMachineRecovery bool, write func(*Service, *gorm.DB) error) error {
	if s.usage == nil || s.usage.db == nil {
		return ErrAuthorizationUnavailable
	}
	shared, err := sharedPolicyDatabase(ctx, s.usage.db, control)
	if err != nil {
		return err
	}
	return auditTransaction(s.usage.db.WithContext(ctx), func(tx *gorm.DB) error {
		// Legacy SQLite machine revocation predates the policy runtime migration.
		// auditTransaction already reserves the database's single writer before
		// this read, serializing it with both migrated and legacy policy writers.
		if !legacyMachineRecovery || tx.Dialector.Name() != "sqlite" {
			var revision policyMutationRevision
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&revision, 1).Error; err != nil {
				return ErrAuthorizationUnavailable
			}
		}
		view, err := s.policyAuthorizerService(tx, s.configSnapshot.Load(), nil)
		if err != nil {
			return err
		}
		if shared {
			return write(view, tx)
		}
		return write(view, control)
	})
}

// A second writer reservation on the same SQLite file would wait on our own
// policy lock. SQLite reports the resolved main filename even for URI DSNs.
func sharedPolicyDatabase(ctx context.Context, policy, control *gorm.DB) (bool, error) {
	if policy.Statement.ConnPool == control.Statement.ConnPool {
		return true, nil
	}
	if policy.Dialector.Name() != "sqlite" || control.Dialector.Name() != "sqlite" {
		return false, nil
	}
	const mainFile = "SELECT file FROM pragma_database_list WHERE name='main'"
	var policyFile, controlFile string
	if err := policy.WithContext(ctx).Raw(mainFile).Row().Scan(&policyFile); err != nil {
		return false, err
	}
	if err := control.WithContext(ctx).Raw(mainFile).Row().Scan(&controlFile); err != nil {
		return false, err
	}
	return policyFile != "" && policyFile == controlFile, nil
}

func publicCredentialField(value string, max int) bool {
	if !safeClientCredentialDescriptor(value, max) || jsonContainsSecretShape(value) {
		return false
	}
	filtered, err := assistantFilterText(value)
	return err == nil && filtered == value
}

func clientRevokePath(op Operation, params map[string]string) (string, bool) {
	id, client := params["credential"], params["client"]
	if len(params) != 2 || !validAdminClientID(client) || !validConsoleSegment(client) || id == "." || id == ".." || !publicCredentialField(id, 256) {
		return "", false
	}
	path := strings.Replace(op.Path, "{client}", client, 1)
	return strings.Replace(path, "{credential}", url.PathEscape(id), 1), true
}

func (s *Service) clientCredentialSchema(r *http.Request, op Operation, params map[string]string, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	if len(suggestions) != 0 {
		return schema, invalidToolArgs
	}
	id := assistantFormField{Name: "id", Label: "Public credential ID", Type: "text", Required: true}
	if op.ID == "revokeAdminClientCredential" {
		if len(fields) != 1 || fields[0] != "id" {
			return schema, invalidToolArgs
		}
		client, err := s.adminClients.get(r.Context(), params["client"])
		if err != nil {
			return schema, unavailableTool
		}
		id.Type = "single-choice"
		for _, c := range client.Credentials {
			if c.Status == "active" && publicCredentialField(c.ID, 256) && !slices.Contains(id.Choices, c.ID) {
				id.Choices = append(id.Choices, c.ID)
			}
		}
		schema.Fields = []assistantFormField{id}
		return schema, nil
	}
	for _, key := range []string{"id", "kind", "expires_at"} {
		if len(fields) != 3 || !slices.Contains(fields, key) {
			return schema, invalidToolArgs
		}
	}
	var err error
	schema.clientPrincipals, err = (generationInventory{generation: s.machineGeneration.Load()}).enabledPolicyAdmins(s.configSnapshot.Load())
	if err != nil {
		return schema, unavailableTool
	}
	schema.Fields = []assistantFormField{{Name: "kind", Label: "Credential kind", Type: "single-choice", Choices: []string{"adminkey", "mtls", "oauth", "federated"}, Required: true}, id, {Name: "expires_at", Label: "Expires at (RFC 3339)", Type: "text", Required: true}}
	return schema, nil
}

// Derive the binding from the machine generation. The form takes a public ID,
// never a bearer token, API key, verifier, certificate or private key.
func resolveClientRegistration(principals []Principal, values map[string]any) (json.RawMessage, bool) {
	id, _ := values["id"].(string)
	kind, _ := values["kind"].(string)
	expiry, _ := values["expires_at"].(string)
	expires, err := time.Parse(time.RFC3339, expiry)
	now := time.Now().UTC()
	if err != nil || !expires.After(now) || expires.After(now.Add(366*24*time.Hour)) {
		return nil, false
	}
	var body adminClientCredentialBody
	for _, p := range principals {
		if p.Kind != kind || p.CredentialID != id {
			continue
		}
		identity := p.Identity
		if identity == "" && p.Kind == "adminkey" {
			identity = p.CredentialID
		}
		candidate := adminClientCredentialBody{ID: id, Kind: kind, Identity: identity, Subject: p.Subject, ExpiresAt: expires.UTC()}
		if body.ID != "" && body != candidate {
			return nil, false
		}
		body = candidate
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, false
	}
	return credentialRegistrationBody(raw)
}

func credentialRegistrationBody(raw json.RawMessage) (json.RawMessage, bool) {
	var b adminClientCredentialBody
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&b) != nil || d.Decode(&struct{}{}) != io.EOF {
		return nil, false
	}
	if !publicCredentialField(b.ID, 256) || !publicCredentialField(b.Identity, 512) || !publicCredentialField(b.Subject, 512) || !slices.Contains([]string{"adminkey", "mtls", "federated", "oauth"}, b.Kind) || b.ExpiresAt.IsZero() {
		return nil, false
	}
	canonical, err := json.Marshal(b)
	return canonical, err == nil
}
