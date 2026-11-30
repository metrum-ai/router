// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

func adminKeyForm(id string) bool { return id == "issueAdminKey" || id == "rotateAdminKey" }

func consoleAdminKeyBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) > 256 {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var body any
	switch op.ID {
	case "issueAdminKey":
		var b adminKeyIssueBody
		if d.Decode(&b) != nil {
			return nil, false
		}
		if _, err := time.Parse(time.RFC3339, b.ExpiresAt); err != nil {
			return nil, false
		}
		body = b
	case "rotateAdminKey":
		var b adminKeyRotateBody
		if d.Decode(&b) != nil {
			return nil, false
		}
		v, err := time.ParseDuration(b.Overlap)
		if err != nil || v < 0 {
			return nil, false
		}
		body = b
	default:
		return nil, false
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return nil, false
	}
	out, err := json.Marshal(body)
	return out, err == nil
}

func adminKeyInputSchema(op Operation, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	field := assistantFormField{Name: "expires_at", Label: "Expiration (RFC 3339)", Type: "text", Required: true}
	if op.ID == "rotateAdminKey" {
		field.Name, field.Label, field.Type = "overlap", "Previous key overlap (duration)", "duration"
	}
	if len(fields) != 1 || fields[0] != field.Name {
		return schema, invalidToolArgs
	}
	if raw, ok := suggestions[field.Name]; ok {
		if _, code := field.value(raw); code != "" {
			return schema, invalidToolArgs
		}
		b, _ := json.Marshal(map[string]json.RawMessage{field.Name: raw})
		if _, ok := consoleAdminKeyBody(op, b); !ok {
			return schema, invalidToolArgs
		}
		field.Suggestion = raw
	}
	schema.Fields = []assistantFormField{field}
	return schema, nil
}

type adminKeyApprovalContextKey struct{}
type adminKeyApprovalRevision struct {
	configTag   string
	keyRevision int64
}

// The mount checks the configuration revision. Existing key targets also
// carry a separate revision, checked atomically with their lifecycle event.
func (s *Service) adminKeyTargetTag(r *http.Request, id string) (string, error) {
	_, rev, err := s.adminV1CurrentETag(r)
	if err != nil || s.adminKeys == nil {
		return "", unavailableTool
	}
	key, err := s.adminKeys.get(r.Context(), id)
	if err != nil || key.Status != "active" {
		return "", missingToolData
	}
	return strings.TrimSuffix(AdminETagForRevision(rev), `"`) + "-key-" + strconv.FormatInt(key.Revision, 10) + `"`, nil
}

func splitAdminKeyTag(tag string) (string, int64, bool) {
	first, last, ok := strings.Cut(tag, "-key-")
	revision, err := strconv.ParseInt(strings.TrimSuffix(last, `"`), 10, 64)
	return first + `"`, revision, ok && err == nil && revision > 0 && strings.HasSuffix(tag, `"`)
}

type adminKeyPolicyViewKey struct{}

// Policy writers and client lifecycle writers acquire the usage policy lock
// before opening the control-plane transaction. Hold it through the key commit.
func (store *adminKeyStore) mutate(ctx context.Context, action string, change func(*gorm.DB) error) error {
	actor, _ := PrincipalFrom(ctx)
	if store.owner == nil || (actor.Kind != "console" && action != "revoke") {
		if actor.Kind == "console" {
			return ErrAdminForbidden
		}
		return auditTransaction(store.db.WithContext(ctx), change)
	}
	s := store.owner
	return s.withLockedPolicyView(ctx, store.db, actor.Kind != "console" && action == "revoke", func(view *Service, control *gorm.DB) error {
		bound := context.WithValue(ctx, adminKeyPolicyViewKey{}, view.authorizer)
		return auditTransaction(control.WithContext(bound), func(tx *gorm.DB) error {
			if err := change(tx); err != nil {
				return err
			}
			if action != "revoke" {
				return nil
			}
			base := generationInventory{generation: s.machineGeneration.Load(), keyTx: tx}
			var inventory policyAdminInventory = base
			if s.adminClients != nil {
				inventory = adminClientPolicyInventory{base: base, store: &adminClientStore{db: tx}, now: store.now().UTC()}
			}
			return s.guardPolicyAdministrationLockoutAgainst(view, view.configSnapshot.Load(), inventory)
		})
	})
}

// Run inside the key transaction after its revision increment. A failed check
// rolls back the verifier, metadata, handler idempotency record and audit event.
func (s *Service) checkConsoleAdminKeyEvent(tx *gorm.DB, event adminKeyLifecycleEvent, actor Principal) error {
	ctx := tx.Statement.Context
	dispatch, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	if !ok || dispatch.svc != s || !s.usage.consolePolicyActor(ctx, actor) {
		return ErrAdminForbidden
	}
	a, ok := ctx.Value(adminKeyPolicyViewKey{}).(*authorizer)
	if !ok || a == nil {
		return ErrAuthorizationUnavailable
	}
	if !a.enforceConsoleGovernance(authorizationSubject{subject: actor.Subject, domain: AdminGlobalDomain}, adminKeyObject, event.Action) {
		return ErrAdminForbidden
	}
	expected, bound := ctx.Value(adminKeyApprovalContextKey{}).(adminKeyApprovalRevision)
	if !bound {
		return ErrAdminForbidden
	}
	// Hold the reviewed configuration row through commit, including on mounts
	// where a keyed handler owns the If-Match check.
	query := "SELECT config_revision FROM router_config_runtime WHERE runtime_scope = ?"
	if tx.Dialector.Name() == "postgres" {
		query += " FOR SHARE"
	}
	var revision int64
	if err := tx.Raw(query, s.cfg.Server.ConfigSource.RuntimeScope).Row().Scan(&revision); err != nil {
		return err
	}
	if expected.configTag != AdminETagForRevision(revision) {
		return errPolicyPreconditionFailed
	}
	var row struct {
		Subject  string
		Revision int64
	}
	if err := tx.Table(adminKeyMetadataTable).Select("subject, revision").Where("id = ?", event.KeyID).Take(&row).Error; err != nil {
		return err
	}
	if event.Action != "issue" {
		if row.Revision-1 != expected.keyRevision {
			return errPolicyPreconditionFailed
		}
	}
	if event.Action == "issue" || event.Action == "rotate" {
		if a.permits(managementGuardIdentity(row.Subject), AdminGlobalDomain, securityAdministratorCapability, "administer") && !a.permits(managementGuardIdentity(actor.Subject), AdminGlobalDomain, securityAdministratorCapability, "administer") {
			return ErrAdminForbidden
		}
		return s.actorCoversAdminSubjects(ctx, a, actor.Subject, map[string]bool{row.Subject: true})
	}
	return nil
}
