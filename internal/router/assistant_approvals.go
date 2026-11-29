// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gorm.io/gorm"
)

// Persist only the canonical, reviewed operation. Browser credentials, model
// output and mutation responses never enter this record.
type consoleApproval struct {
	ID           string `gorm:"primaryKey"`
	Scope        string `gorm:"index:idx_approval_owner"`
	Subject      string `gorm:"index:idx_approval_owner"`
	Source       string `gorm:"index:idx_approval_owner"`
	Issuer       string `gorm:"index:idx_approval_owner"`
	Domain       string `gorm:"index:idx_approval_owner"`
	TargetDomain string
	Proposal     string
	ReplayKey    string
	State        string
	Status       int
	Expires      int64 `gorm:"index:idx_approval_expiry;index:idx_approval_owner"`
}

func (consoleApproval) TableName() string { return "router_assistant_approvals" }

func AssistantApprovalMigrationRunner(cfg UsageDBConfig) (*migrationRunner, func() error, error) {
	return openUsageMigrationRunner(cfg, newApprovalRunner)
}
func newApprovalRunner(db *gorm.DB) (*migrationRunner, error) {
	const scope = "assistant-approvals"
	d := FinalizeMigrationDefinition(MigrationDefinition{
		ID: 2026112901, Scope: scope, Name: "exact console approvals", Release: "2026.11",
		Checksum: MigrationChecksum("assistant-approvals.v1"), SchemaVersion: 1, Transactional: true, MaintenanceMode: "online", RollbackClass: "restore-required",
		HandlerKey:       "approval.apply.v1@createApprovalTable",
		PostconditionKey: "approval.schema.v1@verifyApprovalTable",
		ExecutionMode:    "transactional", LockClass: "online", TimeoutClass: "bounded",
		Apply: createApprovalTable, Verify: verifyApprovalTable,
	})
	return NewMigrationRunner(db, scope, MigrationCompatibility{MinSchema: 0, MaxSchema: 1}, []MigrationDefinition{d})
}
func createApprovalTable(db *gorm.DB) error { return db.Migrator().CreateTable(&consoleApproval{}) }
func verifyApprovalTable(db *gorm.DB) error {
	for _, field := range []string{"ID", "Scope", "Subject", "Source", "Issuer", "Domain", "TargetDomain", "Proposal", "ReplayKey", "State", "Status", "Expires"} {
		if !db.Migrator().HasColumn(&consoleApproval{}, field) {
			return errors.New("incomplete assistant approvals schema")
		}
	}
	for _, idx := range []string{"idx_approval_owner", "idx_approval_expiry"} {
		if !db.Migrator().HasIndex(&consoleApproval{}, idx) {
			return errors.New("incomplete assistant approval indexes")
		}
	}
	return nil
}

func (s *Service) ownedApprovals(r *http.Request, owner consoleWriteBinding) *gorm.DB {
	return s.usage.db.WithContext(r.Context()).Model(&consoleApproval{}).Where("scope = ? AND subject = ? AND source = ? AND issuer = ? AND domain = ?", s.cfg.Server.ConfigSource.RuntimeScope, owner.subject, owner.source, owner.issuer, owner.domain)
}
func (s *Service) pruneConsoleApprovals(now time.Time) (int64, error) {
	db := s.usage.db
	ids := db.Model(&consoleApproval{}).Select("id").Where("expires <= ?", now.Add(-7*24*time.Hour).UnixMilli()).Order("expires").Limit(256)
	result := db.Where("id IN (?)", ids).Delete(&consoleApproval{})
	return result.RowsAffected, result.Error
}
func (s *Service) saveApproval(r *http.Request, owner consoleWriteBinding, target string, p consoleWriteProposal) error {
	if s.usage == nil {
		return unavailableTool
	}
	return s.usage.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		return s.insertApproval(tx, owner, target, p)
	})
}

func (s *Service) insertApproval(tx *gorm.DB, owner consoleWriteBinding, target string, p consoleWriteProposal) error {
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}

	// SQLite serializes writers on the INSERT. Serialize PostgreSQL admission so
	// simultaneous replicas cannot overshoot the bounded store.
	if tx.Dialector.Name() == "postgres" {
		if err := tx.Exec("LOCK TABLE router_assistant_approvals IN SHARE ROW EXCLUSIVE MODE").Error; err != nil {
			return err
		}
	}
	now := time.Now()
	result := tx.Exec(`INSERT INTO router_assistant_approvals
 (id, scope, subject, source, issuer, domain, target_domain, proposal, replay_key, state, status, expires)
 SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, ?
 WHERE (SELECT COUNT(*) FROM router_assistant_approvals WHERE expires > ? AND state IN ('pending','applying')) < 1024`,
		p.ID, s.cfg.Server.ConfigSource.RuntimeScope, owner.subject, owner.source, owner.issuer, owner.domain, target, string(raw), consoleRandomID(), now.Add(5*time.Minute).UnixMilli(), now.UnixMilli())
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return unavailableTool
	}
	return nil
}

func (s *Service) reviewApproval(r *http.Request, sub adminAuthSubject, row consoleApproval, reg *AdminV1Registry) (consoleWriteProposal, bool) {
	var p consoleWriteProposal
	if json.Unmarshal([]byte(row.Proposal), &p) != nil || p.ID != row.ID {
		return p, false
	}
	op, ok := reg.Lookup(p.Operation)
	policy := assistantOperationPolicies[p.Operation]
	if !ok || policy.Class != assistantPropose || (policy.Destructive || partialTypedConfirmation(op.ID, p.Body)) != p.Destructive || !consoleProposalContract(op) || (op.SensitiveResponse != (consoleCredentialStatus(op.ID) != 0)) || op.Method != p.Method {
		return p, false
	}
	if p.Operation == consoleStartBackup {
		if p.ETag != "" || len(p.Body) != 0 || p.Phrase != "" || (row.State == "confirmed") != (p.Backup != nil) {
			return p, false
		}
		if p.Backup != nil && (p.Backup.Status != "accepted" || !backupOperationID.MatchString(p.Backup.OperationID)) {
			return p, false
		}
	} else if p.Backup != nil {
		return p, false
	}
	if adminKeyForm(op.ID) {
		body, ok := consoleAdminKeyBody(op, p.Body)
		if !ok || !bytes.Equal(body, p.Body) {
			return p, false
		}
	}
	if policyWriteOperation(op.ID) {
		if !s.policyProposalAllowed(r, sub, op) {
			return p, false
		}
		body, valid := consoleWriteBody(op, p.Body)
		if !valid || !bytes.Equal(body, p.Body) {
			return p, false
		}
	}
	if op.ID == "containCaller" {
		var body callerContainmentRequest
		if json.Unmarshal(p.Body, &body) != nil || (body.Action != "suspend" && body.Action != "resume") || !bytes.Equal(p.Body, containmentBody(body.CallerID, body.Action)) || p.Path != op.Path || p.Phrase != strings.ToUpper(body.Action)+" "+body.CallerID {
			return p, false
		}
		domain, allowed := s.containmentDomain(r, sub, op, body.CallerID)
		if !allowed || domain != row.TargetDomain {
			return p, false
		}
		if body.Action == "resume" {
			_, allowed = s.authorizeResume(r, sub, domain, body.CallerID, p.ResumeRequiresCallerWrite, false)
		}
		return p, allowed
	}
	if captureMaintenance(op.ID) && (p.CaptureCount < 1 || p.CaptureCount > maxConsoleCaptures) {
		return p, false
	}
	if p.Destructive && p.Phrase != p.confirmationPhrase() {
		return p, false
	}
	if consoleClientOperation(op.ID) && !s.consoleClientAllowed(sub, op) {
		return p, false
	}
	if op.ID == "labelTrainingOutcome" || op.ID == savePostureReport || consoleClientOperation(op.ID) || op.ID == "putProvider" || consoleValidation(op.ID) {
		if _, valid := consoleWriteBody(op, p.Body); !valid {
			return p, false
		}
	}
	pattern := strings.Split(op.Path, "/")
	actual := strings.SplitN(p.Path, "/", len(pattern))
	if len(pattern) != len(actual) {
		return p, false
	}
	target, err := http.NewRequestWithContext(r.Context(), p.Method, p.Path, bytes.NewReader(p.Body))
	if err != nil {
		return p, false
	}
	params := map[string]string{}
	for i, part := range pattern {
		if strings.HasPrefix(part, "{") && strings.HasSuffix(part, "}") {
			name := strings.TrimSuffix(part[1:len(part)-1], "...")
			if op.ID == "revokeAdminClientCredential" && name == "credential" {
				id, err := url.PathUnescape(actual[i])
				if err != nil {
					return p, false
				}
				actual[i] = id
			}
			params[name] = actual[i]
			target.SetPathValue(name, actual[i])
		}
	}
	if policyWriteOperation(op.ID) && !validPolicyParams(op.ID, params) {
		return p, false
	}
	path, valid := consoleWritePath(op.Path, params)
	if op.ID == "revokeAdminClientCredential" {
		path, valid = clientRevokePath(op, params)
	}
	if !valid || path != p.Path {
		return p, false
	}
	if partialConfigOperation(op.ID) && (!s.partialReadAllowed(r, sub, reg, op.ID) || !partialProjectDomain(sub, op.ID, params["project"])) {
		return p, false
	}
	switch op.Domain {
	case AdminDomainCredential:
		if op.ID != consoleDeleteAuditEvent || row.TargetDomain != sub.domain || len(p.Body) != 0 {
			return p, false
		}
	case AdminDomainCapturedRow:
		if !captureMaintenance(op.ID) || row.TargetDomain == "" || row.TargetDomain == AdminGlobalDomain || (sub.domain != AdminGlobalDomain && sub.domain != row.TargetDomain) {
			return p, false
		}
		// Rows may have been deleted on a previous apply. Reauthorize the
		// reviewed domain for replay; the handler verifies live ownership on write.

	case AdminDomainHandler:
		if op.ID != savePostureReport || !s.cfg.Server.AdminReports.Security.Enabled || row.TargetDomain != sub.domain {
			return p, false
		}
	case AdminDomainCallerTarget, AdminDomainProject, AdminDomainProjectEnvironment:
		current, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, target)
		if err != nil || current == "" || current != row.TargetDomain || (sub.domain != AdminGlobalDomain && current != sub.domain) {
			return p, false
		}
	case AdminDomainGlobal, AdminDomainGlobalWildcard:
		if row.TargetDomain != AdminGlobalDomain {
			return p, false
		}
	default:
		return p, false
	}
	sub.domain = row.TargetDomain
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, false); denied {
		return p, false
	}
	if op.ID == "labelTrainingOutcome" {
		current, _, err := s.consoleProposalETag(op.ID, target)
		if err != nil || current != p.ETag {
			return p, false
		}
	}
	if op.ID == "validateConfigGroupTargets" {
		catalog, ok := reg.Lookup("listModelCatalog")
		if !ok {
			return p, false
		}
		if _, _, denied := s.reportsAuthorize(r, sub, catalog.Object, catalog.Action, true); denied {
			return p, false
		}
	}
	var flags map[string]any
	if len(p.Body) > 0 && json.Unmarshal(p.Body, &flags) != nil {
		return p, false
	}
	for _, check := range op.ChecksFor(flags) {
		if _, _, denied := s.reportsAuthorize(r, sub, check.Object, check.Action, false); denied {
			return p, false
		}
	}
	if op.ID == "updateCallerQuota" {
		if _, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminQuotas, authzActionRead, false); denied {
			return p, false
		}
	}
	return p, true
}

func (s *Service) claimApproval(r *http.Request, owner consoleWriteBinding, proposal consoleWriteProposal) (bool, error) {
	// The canonical admin dispatch owns idempotent replay even if a process
	// stops between committing the mutation and recording its HTTP status.
	states := []string{"pending", "applying"}
	// Backup and posture submission have no resource revision guard. After admission,
	// leave the outcome unknown even if the mount's replay record expires.
	if proposal.Operation == consoleStartBackup || proposal.Operation == savePostureReport || adminKeyForm(proposal.Operation) {
		states = []string{"pending"}
	}
	q := s.ownedApprovals(r, owner).Where("id = ? AND state IN ? AND expires > ?", proposal.ID, states, time.Now().UnixMilli()).Update("state", "applying")
	return q.RowsAffected == 1, q.Error
}

func (s *Service) handleConsoleApprovals(w http.ResponseWriter, r *http.Request, sub adminAuthSubject) {
	if !s.consoleWriteEnabled() {
		http.NotFound(w, r)
		return
	}
	if s.usage == nil || s.consoleWrites.mux == nil {
		w.WriteHeader(503)
		return
	}
	if r.Method != "GET" && r.Method != "DELETE" {
		w.Header().Set("Allow", "GET, DELETE")
		w.WriteHeader(405)
		return
	}
	owner, ok := s.consoleBinding(r, sub)
	if !ok {
		w.WriteHeader(403)
		return
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		w.WriteHeader(503)
		return
	}
	q := s.ownedApprovals(r, owner)
	if r.Method == "DELETE" {
		if !s.validAdminReportsCSRF(w, r, r.URL.Path) {
			return
		}
		id := r.URL.Query().Get("proposal_id")
		var row consoleApproval
		pending := q.Where("id = ? AND state = ? AND expires > ?", id, "pending", time.Now().UnixMilli())
		found := pending.Limit(1).Find(&row)
		if found.Error != nil {
			w.WriteHeader(503)
			return
		}
		if found.RowsAffected == 0 {
			w.WriteHeader(404)
			return
		}
		if _, allowed := s.reviewApproval(r, sub, row, reg); !allowed {
			w.WriteHeader(403)
			return
		}
		result := s.ownedApprovals(r, owner).Where("id = ? AND state = ? AND expires > ?", id, "pending", time.Now().UnixMilli()).Update("state", "canceled")
		if result.Error != nil {
			w.WriteHeader(503)
			return
		}
		if result.RowsAffected != 1 {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(204)
		return
	}
	var rows []consoleApproval
	if id := r.URL.Query().Get("proposal_id"); id != "" {
		q = q.Where("id = ?", id)
	}
	if err := q.Where("expires > ?", time.Now().Add(-7*24*time.Hour).UnixMilli()).Order("expires DESC, id").Limit(1024).Find(&rows).Error; err != nil {
		w.WriteHeader(503)
		return
	}
	items := []consoleWriteProposal{}
	for _, row := range rows {
		if p, ok := s.reviewApproval(r, sub, row, reg); ok {
			p.State = row.State
			if row.State == "confirmed" && consoleValidation(p.Operation) && (row.Status == 200 || row.Status == 422) {
				valid := row.Status == 200
				p.Valid = &valid
			}
			if row.Expires <= time.Now().UnixMilli() {
				switch row.State {
				case "pending":
					p.State = "expired"
				case "applying":
					p.State = "outcome_unknown"
				}
			}
			items = append(items, p)
		}
	}
	writeJSON(w, 200, map[string]any{"proposals": items})
}
