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
	"time"

	"gorm.io/gorm"
)

type assistantBrowserForm struct {
	ProposalID string               `json:"proposal_id,omitempty"`
	ID         string               `json:"form_id"`
	Operation  string               `json:"operation"`
	State      string               `json:"state"`
	Expires    time.Time            `json:"expires_at"`
	Fields     []assistantFormField `json:"fields"`
}

func (s *Service) inputOwner(r *http.Request, sub adminAuthSubject) (consoleWriteBinding, error) {
	owner, ok := s.consoleBinding(r, sub)
	if !ok || s.usage == nil || s.consoleWrites.mux == nil || !s.consoleWrites.inputReady {
		return owner, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return owner, forbiddenTool
	}
	return owner, nil
}

func formTargetRequest(r *http.Request, op Operation, path string, params map[string]string) (*http.Request, error) {
	if op.ID == "issueCaller" {
		scope, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		return http.NewRequestWithContext(r.Context(), op.Method, path, bytes.NewReader(scope))
	}
	target, err := http.NewRequestWithContext(r.Context(), op.Method, path, nil)
	if err == nil {
		for k, v := range params {
			target.SetPathValue(k, v)
		}
	}
	return target, err
}

// Resolve the resource again on every open, restore and submission. Compare
// its current domain with the one that was authorized when the form opened.
func (s *Service) inputTarget(r *http.Request, sub adminAuthSubject, in assistantInputRequest) (string, string, error) {
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return "", "", unavailableTool
	}
	op, ok := reg.Lookup(in.Operation)
	if !ok || !s.policyProposalAllowed(r, sub, op) || assistantOperationPolicies[in.Operation].Class != assistantPropose {
		return "", "", forbiddenTool
	}
	// The operator selects the credential after opening the revoke form.
	if op.ID == "revokeAdminClientCredential" {
		if !validInputParams(op.ID, in.Params) {
			return "", "", invalidToolArgs
		}
		if !s.consoleClientAllowed(sub, op) {
			return "", "", forbiddenTool
		}
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true); denied {
			return "", "", forbiddenTool
		}
		tag, err := s.consoleTargetETag(r, op, in.Params)
		return AdminGlobalDomain, tag, err
	}
	path, ok := formWritePath(op, in.Params)
	if !ok {
		return "", "", invalidToolArgs
	}
	target, err := formTargetRequest(r, op, path, in.Params)
	if err != nil {
		return "", "", invalidToolArgs
	}

	var domain string
	switch op.Domain {
	case AdminDomainHandler:
		if op.ID != savePostureReport {
			return "", "", forbiddenTool
		}
		domain = sub.domain
	case AdminDomainCallerTarget, AdminDomainProject, AdminDomainProjectEnvironment:
		domain, err = AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, target)
	case AdminDomainGlobal, AdminDomainGlobalWildcard:
		domain = AdminGlobalDomain
	default:
		return "", "", forbiddenTool
	}
	if err != nil || domain == "" || ((op.Domain == AdminDomainCallerTarget || op.Domain == AdminDomainProject || op.Domain == AdminDomainProjectEnvironment) && sub.domain != AdminGlobalDomain && sub.domain != domain) {
		return "", "", forbiddenTool
	}
	if consoleClientOperation(op.ID) && !s.consoleClientAllowed(sub, op) {
		return "", "", forbiddenTool
	}
	sub.domain = domain
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, false); denied {
		return "", "", forbiddenTool
	}
	rev, err := s.consoleTargetETag(target, op, in.Params)
	if errors.Is(err, errClientTargetChanged) {
		return domain, "", err
	}
	if err != nil || rev == "" {
		return "", "", unavailableTool
	}
	return domain, rev, nil
}

func (s *Service) freshInputSubject(r *http.Request, original adminAuthSubject) (adminAuthSubject, error) {
	if !s.consoleWriteEnabled() {
		return adminAuthSubject{}, forbiddenTool
	}
	return s.freshConsoleSubject(r, original)
}

// A model run can outlive its initial session or authorization revision.
func (s *Service) freshConsoleSubject(r *http.Request, original adminAuthSubject) (adminAuthSubject, error) {
	initial, ok := s.consoleSessionBinding(r, original)
	if !ok {
		return adminAuthSubject{}, forbiddenTool
	}
	ctx := context.WithValue(r.Context(), authorizationRevisionKey{}, pinnedAuthorizationRevision{s, s.currentAuthorizer()})
	fresh, ok := s.authenticateAdminSubject(&consoleWriteOutcome{header: make(http.Header)}, r.WithContext(ctx))
	current, bound := s.consoleSessionBinding(r, fresh)
	if !ok || !bound || current != initial {
		return adminAuthSubject{}, forbiddenTool
	}
	return fresh, nil
}

func (s *Service) openAssistantInputForm(r *http.Request, sub adminAuthSubject, in assistantInputRequest) (string, error) {
	sub, err := s.freshInputSubject(r, sub)
	if err != nil {
		return "", err
	}
	owner, err := s.inputOwner(r, sub)
	if err != nil {
		return "", err
	}
	domain, rev, err := s.inputTarget(r, sub, in)
	if err != nil {
		return "", err
	}
	schema, err := s.assistantInputSchema(r, sub, in.Operation, in.Params, in.Fields, in.Suggestions)
	if err != nil {
		return "", err
	}
	if schema.hasSecretField() {
		return "", unavailableTool
	}
	// Store only suggestions on actual nonsecret fields accepted by the schema.
	suggestions := map[string]json.RawMessage{}
	for _, f := range schema.Fields {
		if f.Type == "secret" {
			if _, ok := in.Suggestions[f.Name]; ok {
				return "", invalidToolArgs
			}
			continue
		}
		if raw, ok := in.Suggestions[f.Name]; ok {
			safe, e := assistantFilterText(string(raw))
			if e != nil || safe != string(raw) {
				return "", invalidToolArgs
			}
			suggestions[f.Name] = raw
		}
	}
	in.Suggestions = suggestions
	raw, err := json.Marshal(in)
	if err != nil || len(raw) > 8192 {
		return "", invalidToolArgs
	}
	now := time.Now()
	expires, err := assistantInputExpiry(r.Context(), now)
	if err != nil {
		return "", err
	}
	row := assistantInputRecord{ID: consoleRandomID(), Scope: s.cfg.Server.ConfigSource.RuntimeScope, Subject: owner.subject, Source: owner.source, Issuer: owner.issuer, Domain: owner.domain, TargetDomain: domain, Revision: rev, Request: string(raw), State: "pending", Expires: expires.UnixMilli()}
	err = s.insertInputForm(r, row, now)
	if err != nil {
		return "", unavailableTool
	}
	return row.ID, nil
}

func (s *Service) inputDescriptor(r *http.Request, sub adminAuthSubject, row assistantInputRecord) (assistantInputRequest, assistantBrowserForm, assistantFormSchema, string, error) {
	var in assistantInputRequest
	var schema assistantFormSchema
	form := assistantBrowserForm{ID: row.ID, State: row.State, Expires: time.UnixMilli(row.Expires).UTC()}
	if json.Unmarshal([]byte(row.Request), &in) != nil {
		return in, form, schema, "", unavailableTool
	}
	domain, rev, err := s.inputTarget(r, sub, in)
	if err != nil && !errors.Is(err, errClientTargetChanged) {
		return in, form, schema, "", err
	}
	if domain != row.TargetDomain {
		return in, form, schema, "", forbiddenTool
	}
	schema, err = s.assistantInputSchema(r, sub, in.Operation, in.Params, in.Fields, in.Suggestions)
	if err == nil && schema.hasSecretField() {
		err = unavailableTool
	}
	form.Operation = in.Operation
	if row.State == "submitted" {
		form.ProposalID = row.ProposalID
	}
	if row.State == "pending" {
		form.Fields = append([]assistantFormField(nil), schema.Fields...)
		for i := range form.Fields {
			if form.Fields[i].Type == "secret" {
				form.Fields[i].Prefill = nil
				form.Fields[i].Suggestion = nil
				form.Fields[i].Choices = nil
			}
		}
	}
	return in, form, schema, rev, err
}
func (s *Service) loadInput(r *http.Request, owner consoleWriteBinding, id string) (assistantInputRecord, error) {
	var row assistantInputRecord
	q := s.ownedInputForms(r, owner).Where("id = ?", id)
	if err := expireInputForms(q, time.Now()); err != nil {
		return row, err
	}
	err := q.Take(&row).Error
	return row, err
}
func (s *Service) assistantInputOutcome(r *http.Request, sub adminAuthSubject, id string) (string, error) {
	sub, err := s.freshInputSubject(r, sub)
	if err != nil {
		return "", err
	}
	owner, err := s.inputOwner(r, sub)
	if err != nil {
		return "", err
	}
	row, err := s.loadInput(r, owner, id)
	if err != nil {
		return "", unavailableTool
	}
	in, _, _, _, err := s.inputDescriptor(r, sub, row)
	if err != nil {
		return "", err
	}
	if row.State == "submitted" && consoleValidation(in.Operation) {
		var approval consoleApproval
		if err := s.ownedApprovals(r, owner).Where("id = ?", row.ProposalID).Take(&approval).Error; err != nil {
			return "", unavailableTool
		}
		switch approval.State {
		case "confirmed":
			if approval.Status == 200 {
				return "valid", nil
			}
			if approval.Status == 422 {
				return "invalid", nil
			}
			return "unavailable", nil
		case "stale":
			return "stale", nil
		case "canceled":
			return "cancelled", nil
		default:
			if time.Now().UnixMilli() >= min(row.Expires, approval.Expires) {
				return "expired", nil
			}
			return "", nil
		}
	}
	switch row.State {
	case "submitted", "cancelled", "expired":
		return row.State, nil
	case "pending":
		return "", nil
	}
	return "", unavailableTool
}
func (s *Service) handleAssistantInput(w http.ResponseWriter, r *http.Request, sub adminAuthSubject, path string) {
	w.Header().Set("Cache-Control", "no-store")
	owner, err := s.inputOwner(r, sub)
	if err != nil {
		w.WriteHeader(403)
		return
	}
	if path == "/api/assistant/forms" {
		if r.Method != "GET" {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(405)
			return
		}
		q := s.ownedInputForms(r, owner)
		if expireInputForms(q, time.Now()) != nil {
			w.WriteHeader(503)
			return
		}
		var rows []assistantInputRecord
		if id := r.URL.Query().Get("form_id"); id != "" {
			q = q.Where("id = ?", id)
		}
		if q.Order("CASE WHEN state = 'pending' THEN 0 ELSE 1 END, expires DESC, id").Limit(64).Find(&rows).Error != nil {
			w.WriteHeader(503)
			return
		}
		forms := []assistantBrowserForm{}
		for _, row := range rows {
			_, form, _, _, err := s.inputDescriptor(r, sub, row)
			if err == nil {
				forms = append(forms, form)
			}
		}
		writeJSON(w, 200, map[string]any{"forms": forms})
		return
	}
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	if !s.validAdminReportsCSRF(w, r, r.URL.Path) {
		return
	}
	var payload struct {
		ID     string          `json:"form_id"`
		Values json.RawMessage `json:"values"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32768))
	d.DisallowUnknownFields()
	if d.Decode(&payload) != nil || d.Decode(&struct{}{}) != io.EOF || len(payload.ID) != 64 {
		w.WriteHeader(400)
		return
	}
	var values map[string]json.RawMessage
	if path == "/api/assistant/forms/submit" {
		if json.Unmarshal(payload.Values, &values) != nil || values == nil {
			w.WriteHeader(400)
			return
		}
	} else if payload.Values != nil {
		w.WriteHeader(400)
		return
	}
	row, err := s.loadInput(r, owner, payload.ID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			w.WriteHeader(404)
		} else {
			w.WriteHeader(503)
		}
		return
	}
	in, form, schema, rev, err := s.inputDescriptor(r, sub, row)
	if err != nil {
		w.WriteHeader(404)
		return
	}
	if row.State != "pending" {
		w.WriteHeader(409)
		return
	}
	state := "cancelled"
	var p consoleWriteProposal
	if path == "/api/assistant/forms/submit" {
		if rev != row.Revision {
			w.WriteHeader(412)
			return
		}
		body, invalid := schema.validate(values)
		if len(invalid) > 0 {
			writeJSON(w, 422, map[string]any{"errors": invalid})
			return
		}
		if in.Operation == "revokeAdminClientCredential" {
			var id string
			if json.Unmarshal(values["id"], &id) != nil {
				w.WriteHeader(422)
				return
			}
			in.Params["credential"] = id
		}
		var domain string
		p, domain, err = s.prepareConsoleWrite(r, sub, in.Operation, in.Params, body)
		if err != nil {
			switch {
			case errors.Is(err, forbiddenTool):
				w.WriteHeader(403)
			case errors.Is(err, invalidToolArgs):
				writeJSON(w, 422, map[string]any{"errors": map[string]string{"form": "invalid"}})
			default:
				w.WriteHeader(503)
			}
			return
		}
		if p.ETag != row.Revision || domain != row.TargetDomain {
			w.WriteHeader(412)
			return
		}
		reg, e := s.adminV1ProductionRegistry()
		if e != nil {
			w.WriteHeader(503)
			return
		}
		raw, e := json.Marshal(p)
		if e != nil {
			w.WriteHeader(503)
			return
		}
		if _, ok := s.reviewApproval(r, sub, consoleApproval{ID: p.ID, TargetDomain: domain, Proposal: string(raw)}, reg); !ok {
			w.WriteHeader(403)
			return
		}
		state = "submitted"
	}
	err = s.usage.db.WithContext(r.Context()).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&assistantInputRecord{}).Where("id = ? AND state = ? AND expires > ?", row.ID, "pending", time.Now().UnixMilli()).Updates(map[string]any{"state": state, "proposal_id": p.ID})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		if state == "submitted" {
			if err := s.insertApproval(tx, owner, row.TargetDomain, p); err != nil {
				return err
			}
		}
		// The transition can wait for a row lock, and approval admission can also
		// block. Check the locked form's deadline after both writes so expiry
		// rolls them back together.
		var expires int64
		if err := tx.Model(&assistantInputRecord{}).Select("expires").Where("id = ?", row.ID).Take(&expires).Error; err != nil {
			return err
		}
		if time.Now().UnixMilli() >= expires {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			w.WriteHeader(409)
		} else {
			w.WriteHeader(503)
		}
		return
	}
	form.State = state
	form.Fields = nil
	out := map[string]any{"form": form}
	if state == "submitted" {
		out["proposal"] = p
	}
	writeJSON(w, 200, out)
}
