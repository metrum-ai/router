// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
)

type consoleWriteProposal struct {
	ResumeRequiresCallerWrite bool                  `json:"resume_requires_caller_write,omitempty"`
	CaptureCount              int                   `json:"capture_count,omitempty"`
	Valid                     *bool                 `json:"valid,omitempty"`
	State                     string                `json:"state,omitempty"`
	ID                        string                `json:"proposal_id"`
	Operation                 string                `json:"operation_id"`
	Method                    string                `json:"method"`
	Path                      string                `json:"path"`
	Body                      json.RawMessage       `json:"body,omitempty"`
	ETag                      string                `json:"etag,omitempty"`
	Backup                    *consoleBackupReceipt `json:"backup,omitempty"`
	Destructive               bool                  `json:"destructive"`
	Phrase                    string                `json:"confirmation_text"`
}

type consoleWriteBinding struct {
	subject, source, issuer, domain, credential string
}
type consoleWriteRuntime struct {
	mux        *http.ServeMux
	inputReady bool
}
type consoleDispatchKey struct{}
type consoleDispatch struct {
	svc                        *Service
	actor                      Principal
	method, path, targetDomain string
}
type consoleWriteAuthenticator struct{ s *Service }

func (a consoleWriteAuthenticator) Authenticate(ctx context.Context, r *http.Request) (Principal, error) {
	d, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	if !ok || d.svc != a.s || d.method != r.Method || d.path != r.URL.EscapedPath() || d.actor.Kind != "console" || d.actor.consoleDomain == "" {
		return Principal{}, ErrNoCredential
	}
	// Read-only console dispatch is restricted to these canonical patterns.
	if r.Pattern != "GET /admin/v1/admin-keys" && r.Pattern != "GET /admin/v1/admin-keys/{id}" && r.Pattern != "POST /admin/v1/policy-sets/{set_id}/validate" && r.Pattern != "POST /admin/v1/policy-sets/{set_id}/simulate" && !a.s.consoleWriteEnabled() {
		return Principal{}, ErrNoCredential
	}
	return d.actor, nil
}
func (s *Service) validConsoleDecision(ctx context.Context, p Principal, domain string) bool {
	d, ok := ctx.Value(consoleDispatchKey{}).(consoleDispatch)
	return ok && p.Kind == "console" && p == d.actor && d.svc == s && domain == d.targetDomain
}
func (s *Service) mountConsoleWrites() error {
	if s.usage == nil || s.configControlPlane == nil {
		return nil
	}
	runner, err := newApprovalRunner(s.usage.db)
	if err != nil {
		return err
	}
	if s.cfg.Server.UsageDB.MigrationPolicy == usageDBMigrationPolicyAutoSafe {
		if err := runner.ApplyPending("router-startup"); err != nil {
			return err
		}
	}
	status, err := runner.StatusReadOnly()
	if err != nil || status.State != "current" || !status.Compatible {
		return nil
	}
	if err := verifyApprovalTable(s.usage.db); err != nil {
		return nil
	}
	// Independent replicas must share the admin replay record as well as the proposal.
	store, _ := s.adminIdempotencyStore()
	if _, durable := store.(*sqlAdminIdempotencyStore); !durable {
		return nil
	}
	s.consoleWrites.mux = s.consoleAdminMux
	s.structuredFileDispatch = s.dispatchStructuredFile
	return s.mountInputForms()
}
func (s *Service) consoleWriteEnabled() bool {
	cfg := s.cfg
	if s.configSnapshot != nil {
		cfg = s.configSnapshot.Load()
	}
	return cfg != nil && cfg.Server.AdminReports.Enabled && cfg.Server.AdminReports.Assistant.Enabled && cfg.Server.AdminReports.Assistant.AllowConsoleWrites
}

func consoleRandomID() string { var v [32]byte; rand.Read(v[:]); return hex.EncodeToString(v[:]) }
func (s *Service) consoleBinding(r *http.Request, sub adminAuthSubject) (consoleWriteBinding, bool) {
	if !s.consoleWriteEnabled() {
		return consoleWriteBinding{}, false
	}
	return s.consoleSessionBinding(r, sub)
}
func (s *Service) consoleSessionBinding(r *http.Request, sub adminAuthSubject) (consoleWriteBinding, bool) {
	if sub.subject == "" || sub.domain == "" || sub.principal != nil || r.Header.Get("X-API-Key") != "" || bearerTokenFromRequest(r) != "" {
		return consoleWriteBinding{}, false
	}
	switch sub.source {
	case "basic":
		if _, _, ok := r.BasicAuth(); !ok {
			return consoleWriteBinding{}, false
		}
	case "oidc_session":
		if s.adminSession == nil {
			return consoleWriteBinding{}, false
		}
		cookie, err := r.Cookie(s.adminSession.cookieName())
		if err != nil || cookie.Value == "" {
			return consoleWriteBinding{}, false
		}
	default:
		return consoleWriteBinding{}, false
	}
	return consoleWriteBinding{subject: sub.subject, source: sub.source, issuer: sub.issuer, domain: sub.domain, credential: sub.credentialID}, true
}

var consoleResourceID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)

func consoleWritePath(template string, params map[string]string) (string, bool) {
	parts := strings.Split(template, "/")
	used := 0
	for i, part := range parts {
		if !strings.HasPrefix(part, "{") {
			continue
		}
		name := strings.TrimSuffix(strings.TrimPrefix(part, "{"), "}")
		id := params[name]
		if name == "target_id..." {
			id = params["target_id"]
			segments := strings.Split(id, "/")
			if i != len(parts)-1 || len(id) > 128 || len(segments) < 2 || len(segments) > 8 {
				return "", false
			}
			for _, segment := range segments {
				if !validConsoleSegment(segment) {
					return "", false
				}
			}
		} else if !validConsoleSegment(id) {
			return "", false
		}
		used++
		parts[i] = id
	}
	return strings.Join(parts, "/"), used == len(params)
}

func validConsoleSegment(id string) bool {
	return consoleResourceID.MatchString(id) && !strings.HasPrefix(id, "rtr_") && !strings.HasPrefix(id, "sk-")
}

func validIssueSlug(v string) bool {
	return consoleResourceID.MatchString(v) && slugify(v) == v && !strings.HasPrefix(v, "sk-")
}
func validInputParams(op string, params map[string]string) bool {
	if policyWriteOperation(op) {
		return validPolicyParams(op, params)
	}
	if consoleClientForm(op) {
		return len(params) == 1 && validAdminClientID(params["client"]) && validConsoleSegment(params["client"])
	}
	if op == "issueAdminKey" {
		return len(params) == 0
	}
	if op == "putProvider" || op == "validateProvider" {
		return len(params) == 1 && consoleResourceID.MatchString(params["provider"])
	}
	if op == "putProjectEnvironmentMembership" || op == "issueCaller" {
		return len(params) == 2 && validIssueSlug(params["project"]) && validIssueSlug(params["environment"])
	}
	key := "id"
	switch op {
	case "labelTrainingOutcome":
		key = "request_id"
	case savePostureReport, "putRetentionPolicy", "rollbackConfigSet":
		return len(params) == 0
	case "validateConfigGroupTargets", "bulkConfigGroupTargets", "startConfigGroupShadow", "putConfigGroup", "addConfigGroupTarget", "replaceConfigGroupTargets", "rollbackConfigGroup":
		key = "group"
	case "putProject", "putProjectMembership":
		key = "project"
	}
	return len(params) == 1 && consoleResourceID.MatchString(params[key])
}
func formWritePath(op Operation, params map[string]string) (string, bool) {
	if op.ID == "revokeAdminClientCredential" {
		return clientRevokePath(op, params)
	}
	if op.ID == "createAdminClient" || op.ID == "issueCaller" {
		return op.Path, validInputParams(op.ID, params)
	}
	return consoleWritePath(op.Path, params)
}
func consoleWriteBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	if adminKeyForm(op.ID) {
		return consoleAdminKeyBody(op, raw)
	}
	if _, ok := policyFormFields[op.ID]; ok {
		return canonicalPolicyBody(op, raw)
	}
	if op.ID == "registerAdminClientCredential" {
		return credentialRegistrationBody(raw)
	}
	if clientNameForm(op.ID) {
		return clientFormBody(op, raw)
	}
	if op.ID == "labelTrainingOutcome" {
		return trainingFormBody(raw)
	}
	if partialConfigOperation(op.ID) {
		return partialRequestBody(op, raw)
	}
	if op.ID == savePostureReport {
		return canonicalPostureBody(raw)
	}
	if fixedConsoleBody(op) {
		return json.RawMessage("{}"), len(raw) == 0 || string(raw) == "{}"
	}
	if op.Request == nil {
		return nil, len(raw) == 0 || string(raw) == "null" || string(raw) == "{}"
	}
	if op.ID == "startConfigGroupShadow" || targetFormOperation(op.ID) || rollbackFormOperation(op.ID) {
		return canonicalResourceBody(op, raw)
	}
	if op.ID == "putConfigGroup" || op.ID == "putProjectMembership" || op.ID == "putProjectEnvironmentMembership" {
		return matrixFormBody(op, raw)
	}
	if op.ID == "putProvider" || op.ID == "validateProvider" {
		return providerFormBody(op, raw)
	}
	if op.ID == "issueCaller" {
		var input struct {
			Owner       string   `json:"owner_user"`
			Project     string   `json:"project"`
			Environment string   `json:"environment"`
			KeySlug     string   `json:"key_slug,omitempty"`
			Allow       []string `json:"allow"`
		}
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if len(raw) > 4096 || d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || !validIssueSlug(input.Owner) || !validIssueSlug(input.Project) || !validIssueSlug(input.Environment) || input.KeySlug != "" && !validIssueSlug(input.KeySlug) || len(input.Allow) == 0 {
			return nil, false
		}
		data, err := json.Marshal(input)
		safe, e := assistantFilterText(string(data))
		return data, err == nil && e == nil && safe == string(data)
	}
	if op.ID == "updateCaller" {
		if len(raw) > 4096 {
			return nil, false
		}
		var patch adminCallerUpdateRequest
		d := json.NewDecoder(bytes.NewReader(raw))
		d.DisallowUnknownFields()
		if d.Decode(&patch) != nil || d.Decode(&struct{}{}) != io.EOF || (patch.Allow == nil && patch.Rate == nil && patch.Labels == nil) {
			return nil, false
		}
		body, err := json.Marshal(patch)
		if err != nil {
			return nil, false
		}
		safe, err := assistantFilterText(string(body))
		return body, err == nil && safe == string(body)
	}
	if op.ID != "updateCallerQuota" || len(raw) > 4096 {
		return nil, false
	}
	type budget struct {
		Requests *int64 `json:"requests"`
		Tokens   *int64 `json:"tokens"`
	}
	var input struct {
		Quota *struct {
			Day     budget `json:"day"`
			Month   budget `json:"month"`
			SoftPct *int   `json:"soft_pct"`
		} `json:"quota"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || input.Quota == nil {
		return nil, false
	}
	q := input.Quota
	for _, limit := range []*int64{q.Day.Requests, q.Day.Tokens, q.Month.Requests, q.Month.Tokens} {
		if limit == nil || *limit < 0 {
			return nil, false
		}
	}
	if q.SoftPct == nil || *q.SoftPct < 0 || *q.SoftPct > 100 {
		return nil, false
	}
	data, err := json.Marshal(input)
	return data, err == nil
}

// Convert the four reviewed effective counters and threshold back to a caller
// declaration. Copying inherited values into the key would freeze their origins.
func (s *Service) consoleQuotaDeclaration(r *http.Request, id string, raw json.RawMessage) (json.RawMessage, error) {
	cfg, _, err := s.assistantQuotaConfig(r)
	if err != nil {
		return nil, err
	}
	for _, c := range cfg.Callers {
		if c.ID != id {
			continue
		}
		effective, err := cfg.ResolveCallerQuota(c)
		if err != nil {
			return nil, unavailableTool
		}
		var req adminCallerQuotaRequest
		if json.Unmarshal(raw, &req) != nil {
			return nil, invalidToolArgs
		}
		q := c.Quota
		e := effective.Quota
		update := func(stored *int64, current, proposed int64) {
			if proposed != current {
				*stored = proposed
			}
		}
		update(&q.Day.Requests, e.Day.Requests, req.Quota.Day.Requests)
		update(&q.Day.Tokens, e.Day.Tokens, req.Quota.Day.Tokens)
		update(&q.Month.Requests, e.Month.Requests, req.Quota.Month.Requests)
		update(&q.Month.Tokens, e.Month.Tokens, req.Quota.Month.Tokens)
		if req.Quota.SoftPct != e.SoftPct {
			q.SoftPct = req.Quota.SoftPct
		}
		if q.finite() {
			q.Unlimited = false
		}
		c.Quota = q
		if _, err := cfg.ResolveCallerQuota(c); err != nil {
			return nil, invalidToolArgs
		}
		return json.Marshal(adminCallerQuotaRequest{Quota: q})
	}
	return nil, missingToolData
}

func (s *Service) proposeConsoleWrite(r *http.Request, sub adminAuthSubject, operationID string, params map[string]string, body json.RawMessage) (consoleWriteProposal, error) {
	if _, form := policyFormFields[operationID]; form {
		return consoleWriteProposal{}, forbiddenTool
	}
	if adminKeyForm(operationID) || operationID == "labelTrainingOutcome" || operationID == savePostureReport || consoleClientForm(operationID) || operationID == "issueCaller" || operationID == "putProvider" || partialConfigOperation(operationID) || consoleValidation(operationID) {
		return consoleWriteProposal{}, forbiddenTool
	}
	if policyWriteOperation(operationID) || operationID == "rotateCaller" || operationID == "containCaller" {
		fresh, err := s.freshInputSubject(r, sub)
		if err != nil {
			return consoleWriteProposal{}, err
		}
		sub = fresh
	}
	p, domain, err := s.prepareConsoleWrite(r, sub, operationID, params, body)
	if err != nil {
		return consoleWriteProposal{}, err
	}
	owner, ok := s.consoleBinding(r, sub)
	if !ok {
		return consoleWriteProposal{}, forbiddenTool
	}
	if err = s.saveApproval(r, owner, domain, p); err != nil {
		return consoleWriteProposal{}, unavailableTool
	}
	return p, nil
}

func (s *Service) prepareConsoleWrite(r *http.Request, sub adminAuthSubject, operationID string, params map[string]string, body json.RawMessage) (consoleWriteProposal, string, error) {
	var empty consoleWriteProposal
	_, ok := s.consoleBinding(r, sub)
	if !ok || s.consoleWrites.mux == nil {
		return empty, "", forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return empty, "", forbiddenTool
	}
	registry, err := s.adminV1ProductionRegistry()
	if err != nil {
		return empty, "", unavailableTool
	}
	op, ok := registry.Lookup(operationID)
	policy := assistantOperationPolicies[operationID]
	if policyWriteOperation(operationID) && (!validPolicyParams(operationID, params) || !s.policyProposalAllowed(r, sub, op)) || (consoleClientOperation(operationID) && !s.consoleClientAllowed(sub, op)) {
		return empty, "", forbiddenTool
	}
	if partialConfigOperation(operationID) && (!s.partialReadAllowed(r, sub, registry, operationID) || !partialProjectDomain(sub, operationID, params["project"])) {
		return empty, "", forbiddenTool
	}
	if !ok || policy.Class != assistantPropose || !consoleProposalContract(op) || (op.SensitiveResponse != (consoleCredentialStatus(op.ID) != 0)) {
		return empty, "", forbiddenTool
	}
	if op.ID == "containCaller" {
		action := "suspend"
		if value, explicit := params["action"]; explicit {
			if len(params) != 2 || (value != "resume" && value != "suspend") {
				return empty, "", invalidToolArgs
			}
			action = value
		} else if len(params) != 1 {
			return empty, "", invalidToolArgs
		}
		if len(body) != 0 {
			return empty, "", invalidToolArgs
		}
		etag, _, err := s.adminV1CurrentETag(r)
		if err != nil || etag == "" {
			return empty, "", unavailableTool
		}
		domain, permitted := s.containmentDomain(r, sub, op, params["id"])
		if !permitted {
			return empty, "", forbiddenTool
		}
		p := consoleWriteProposal{ID: consoleRandomID(), Operation: op.ID, Path: op.Path, Method: op.Method, Body: containmentBody(params["id"], action), ETag: etag, Destructive: true, Phrase: strings.ToUpper(action) + " " + params["id"]}
		if action == "resume" {
			p.ResumeRequiresCallerWrite, permitted = s.authorizeResume(r, sub, domain, params["id"], false, true)
			if !permitted {
				return empty, "", forbiddenTool
			}
		}
		return p, domain, nil
	}
	path, ok := formWritePath(op, params)
	if !ok {
		return empty, "", invalidToolArgs
	}
	canonical, ok := consoleWriteBody(op, body)
	if !ok {
		return empty, "", invalidToolArgs
	}
	if operationID == "createAdminClient" {
		var b adminClientCreateBody
		if json.Unmarshal(canonical, &b) != nil || b.ID != params["client"] {
			return empty, "", invalidToolArgs
		}
	}
	target, err := http.NewRequestWithContext(r.Context(), op.Method, path, bytes.NewReader(canonical))
	if err != nil {
		return empty, "", invalidToolArgs
	}
	for k, v := range params {
		if op.ID != "issueCaller" {
			target.SetPathValue(k, v)
		}
	}
	scoped := sub
	var captureSet captureSelection
	if captureMaintenance(op.ID) {
		// Discovery is advisory; gate the metadata lookup on the current grant.
		if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, op.Domain == AdminDomainGlobal); denied {
			return empty, "", forbiddenTool
		}
		if s.usage == nil || s.usage.flushCaptureSelection(r.Context()) != nil {
			return empty, "", unavailableTool
		}
		captureSet, err = readCaptureSelection(s.usage.db.WithContext(r.Context()), params["request_id"], false)
		if err != nil {
			return empty, "", forbiddenTool
		}
	}
	switch op.Domain {
	case AdminDomainCredential:
		if op.ID != consoleDeleteAuditEvent {
			return empty, "", forbiddenTool
		}
		// scoped already carries the authenticated console credential domain.
	case AdminDomainHandler:
		if op.ID != savePostureReport || !s.cfg.Server.AdminReports.Security.Enabled {
			return empty, "", forbiddenTool
		}
	case AdminDomainGlobal, AdminDomainGlobalWildcard:
		scoped.domain = AdminGlobalDomain
	case AdminDomainCapturedRow:
		if !captureMaintenance(op.ID) || (sub.domain != AdminGlobalDomain && sub.domain != captureSet.Domain) {
			return empty, "", forbiddenTool
		}
		scoped.domain = captureSet.Domain
	case AdminDomainCallerTarget, AdminDomainProject, AdminDomainProjectEnvironment:
		domain, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, target)
		if err != nil {
			return empty, "", unavailableTool
		}
		if domain == "" || (sub.domain != AdminGlobalDomain && sub.domain != domain) {
			return empty, "", forbiddenTool
		}
		scoped.domain = domain
	default:
		return empty, "", forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, scoped, op.Object, op.Action, false); denied {
		return empty, "", forbiddenTool
	}
	var flags map[string]any
	if len(canonical) > 0 && json.Unmarshal(canonical, &flags) != nil {
		return empty, "", invalidToolArgs
	}
	for _, check := range op.ChecksFor(flags) {
		if _, _, denied := s.reportsAuthorize(r, scoped, check.Object, check.Action, false); denied {
			return empty, "", forbiddenTool
		}
	}
	var etag string
	if op.ID == consoleDeleteAuditEvent {
		etag, err = auditDeleteBoundaryETag(s.usage.db.WithContext(r.Context()), scoped.domain, params["event_id"])
		if errors.Is(err, errAuditDeleteStale) {
			return empty, "", invalidToolArgs
		}
	} else if captureMaintenance(op.ID) {
		etag = captureSet.tag()
	} else if op.ID != consoleStartBackup {
		etag, err = s.consoleTargetETag(target, op, params)
	}
	if op.ID != consoleStartBackup && (err != nil || etag == "") {
		return empty, "", unavailableTool
	}
	if operationID == "updateCallerQuota" {
		if _, _, denied := s.reportsAuthorize(r, scoped, authzObjectAdminQuotas, authzActionRead, false); denied {
			return empty, "", forbiddenTool
		}
		canonical, err = s.consoleQuotaDeclaration(r, params["id"], canonical)
		if err != nil {
			return empty, "", err
		}
		current, _, err := s.adminV1CurrentETag(target)
		if err != nil || current != etag {
			return empty, "", unavailableTool
		}
	}
	p := consoleWriteProposal{ID: consoleRandomID(), Operation: op.ID, Path: path, Method: op.Method, Body: canonical, ETag: etag, Destructive: policy.Destructive || partialTypedConfirmation(op.ID, canonical)}
	p.CaptureCount = len(captureSet.Rows)
	if p.Destructive {
		p.Phrase = p.confirmationPhrase()
	}
	return p, scoped.domain, nil
}

// Only these mounted success responses can deliver a credential to the
// confirming browser. Other operations discard the internal response body.
func consoleCredentialStatus(operation string) int {
	switch operation {
	case "issueCaller", "issueAdminKey", "rotateAdminKey":
		return http.StatusCreated
	case "rotateCaller":
		return http.StatusOK
	default:
		return 0
	}
}

type consoleWriteOutcome struct {
	credentialStatus int
	header           http.Header
	status           int
	issued           *bytes.Buffer
}

func (w *consoleWriteOutcome) Header() http.Header { return w.header }
func (w *consoleWriteOutcome) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *consoleWriteOutcome) Write(data []byte) (int, error) {
	w.WriteHeader(200)
	if w.issued != nil && w.status == w.credentialStatus {
		return w.issued.Write(data)
	}
	return len(data), nil
}

func (s *Service) handleConsoleWriteApply(w http.ResponseWriter, r *http.Request, sub adminAuthSubject) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != "POST" {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	owner, ok := s.consoleBinding(r, sub)
	if !ok || s.consoleWrites.mux == nil {
		w.WriteHeader(403)
		return
	}
	if !s.validAdminReportsCSRF(w, r, r.URL.Path) {
		return
	}
	if status, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		w.WriteHeader(status)
		return
	}
	var input struct {
		ID           string  `json:"proposal_id"`
		Confirmation *string `json:"confirmation"`
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || d.Decode(&struct{}{}) != io.EOF || input.Confirmation == nil {
		w.WriteHeader(400)
		return
	}
	if s.usage == nil {
		w.WriteHeader(503)
		return
	}
	var entry consoleApproval
	q := s.ownedApprovals(r, owner).Where("id = ? AND expires > ?", input.ID, time.Now().UnixMilli())
	resultRow := q.Limit(1).Find(&entry)
	if resultRow.Error != nil {
		w.WriteHeader(503)
		return
	}
	if resultRow.RowsAffected != 1 || entry.State == "canceled" {
		w.WriteHeader(404)
		return
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		w.WriteHeader(503)
		return
	}
	p, allowed := s.reviewApproval(r, sub, entry, reg)
	if !allowed {
		w.WriteHeader(403)
		return
	}

	if *input.Confirmation != p.Phrase {
		w.WriteHeader(400)
		return
	}
	if entry.State == "confirmed" || entry.State == "stale" {
		if p.Operation == consoleStartBackup && entry.State == "confirmed" {
			writeJSON(w, entry.Status, p.Backup)
			return
		}
		writeConsoleStatus(w, p.Operation, entry.Status)
		return
	}
	if p.Operation == consoleStartBackup && entry.State == "applying" {
		s.recoverBackupApproval(w, r, owner, entry, p)
		return
	}
	claimed, err := s.claimApproval(r, owner, p)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	if !claimed {
		w.WriteHeader(409)
		return
	}
	actor := Principal{Kind: "console", Subject: owner.subject, Issuer: owner.source, CredentialID: owner.credential, consoleDomain: owner.domain}
	ctx := r.Context()
	primaryDomain := entry.TargetDomain
	if p.Operation == "containCaller" {
		ctx = context.WithValue(ctx, reviewedContainmentDomainKey{}, entry.TargetDomain)
		primaryDomain = AdminGlobalDomain
	}
	ctx = context.WithValue(ctx, consoleDispatchKey{}, consoleDispatch{s, actor, p.Method, p.Path, primaryDomain})
	if consoleClientOperation(p.Operation) {
		ctx = context.WithValue(ctx, clientApprovalGuardKey{}, p.ETag)
	}
	internal, err := http.NewRequestWithContext(ctx, p.Method, p.Path, bytes.NewReader(p.Body))
	if err != nil {
		w.WriteHeader(500)
		return
	}
	internal.RemoteAddr = r.RemoteAddr
	internal.Header.Set("Content-Type", "application/json")
	if !consoleValidation(p.Operation) && p.Operation != savePostureReport {
		if p.ETag != "" {
			tag := p.ETag
			reviewed := adminKeyApprovalRevision{configTag: tag}
			if p.Operation == "rotateAdminKey" || p.Operation == "revokeAdminKey" {
				configTag, revision, valid := splitAdminKeyTag(tag)
				if !valid {
					w.WriteHeader(403)
					return
				}
				tag = configTag
				reviewed = adminKeyApprovalRevision{tag, revision}
			}
			if adminKeyForm(p.Operation) || p.Operation == "revokeAdminKey" {
				internal = internal.WithContext(context.WithValue(internal.Context(), adminKeyApprovalContextKey{}, reviewed))
			}
			internal.Header.Set("If-Match", tag)
		}
		internal.Header.Set("Idempotency-Key", entry.ReplayKey)
	}
	result := consoleWriteOutcome{header: make(http.Header), credentialStatus: consoleCredentialStatus(p.Operation)}
	if result.credentialStatus != 0 {
		result.issued = new(bytes.Buffer)
		defer func() { clear(result.issued.Bytes()) }()
	}
	if consoleValidation(p.Operation) || p.Operation == savePostureReport {
		current, _, err := s.adminV1CurrentETag(internal)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if current != p.ETag {
			result.WriteHeader(412)
		}
	}
	if result.status == 0 {
		s.consoleWrites.mux.ServeHTTP(&result, internal)
	}
	// Dry-run contracts have no native If-Match precondition. Discard the
	// outcome if the active revision changed while the handler was running.
	if consoleValidation(p.Operation) && (result.status == 200 || result.status == 422) {
		current, _, err := s.adminV1CurrentETag(internal)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		if current != p.ETag {
			result.status = 412
		}
	}
	if result.status == http.StatusConflict && result.header.Get("Retry-After") != "" {
		w.Header().Set("Retry-After", result.header.Get("Retry-After"))
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if result.status < 200 || result.status >= 500 {
		w.WriteHeader(503)
		return
	}
	if p.Operation == consoleStartBackup && result.status >= 200 && result.status < 300 {
		id, ok := strings.CutPrefix(result.header.Get("Location"), "/admin/v1/operations/")
		if !ok || result.status != http.StatusAccepted {
			w.WriteHeader(503)
			return
		}
		s.finishBackupApproval(w, r, owner, p, id)
		return
	}
	state := ""
	if result.status >= 200 && result.status < 300 || (consoleValidation(p.Operation) && (result.status == 400 || result.status == 404 || result.status == 409 || result.status == 422)) {
		state = "confirmed"
	} else if result.status == 412 {
		state = "stale"
	}
	if state != "" {
		if err := s.ownedApprovals(r, owner).Where("id = ? AND state = ?", entry.ID, "applying").Updates(map[string]any{"state": state, "status": result.status}).Error; err != nil {
			w.WriteHeader(503)
			return
		}
	}
	if result.issued != nil && result.status == result.credentialStatus {
		if adminKeyForm(p.Operation) {
			var key struct {
				Secret    string
				ID        string
				Published bool
			}
			if json.Unmarshal(result.issued.Bytes(), &key) != nil || key.Secret == "" || !validConsoleSegment(key.ID) {
				w.WriteHeader(503)
				return
			}
			writeJSON(w, result.status, map[string]any{"token": key.Secret, "id": key.ID, "published": key.Published})
			return
		}
		var issued struct {
			Token string `json:"token"`
		}
		if json.Unmarshal(result.issued.Bytes(), &issued) != nil || issued.Token == "" {
			w.WriteHeader(503)
			return
		}
		writeJSON(w, result.status, issued)
		return
	}
	writeConsoleStatus(w, p.Operation, result.status)
}

// These POSTs follow the confirmed proposal policy but validate without changing configuration.
func consoleValidation(id string) bool {
	return id == "validateProvider" || id == "validateConfigGroupTargets"
}
func (s *Service) consoleProposalETag(id string, r *http.Request) (string, int64, error) {
	if id == "labelTrainingOutcome" {
		if s.usage == nil || !s.securityReportsEnabled() {
			return "", 0, unavailableTool
		}
		var capture contentCaptureRecord
		err := eligibleTrainingCapture(s.usage.db.WithContext(r.Context()), r.PathValue("request_id")).Select("id").First(&capture).Error
		return trainingCaptureETag(capture.ID), 0, err
	}
	if policyWriteOperation(id) {
		return s.policyCurrentETag(r)
	}
	return s.adminV1CurrentETag(r)
}
func consoleProposalContract(op Operation) bool {
	if (op.ETagSource == AdminETagPolicy) != (policyWriteOperation(op.ID)) {
		return false
	}
	if op.ID == consoleDeleteAuditEvent {
		return op.Method == http.MethodDelete && op.Domain == AdminDomainCredential && op.Request == nil && op.Concurrency == AdminConcurrencyNone && !op.SensitiveResponse
	}
	if captureMaintenance(op.ID) {
		return op.Idempotency == AdminIdempotencyStore && op.Concurrency == AdminConcurrencyNone && !op.SensitiveResponse
	}
	if consoleClientOperation(op.ID) {
		return adminOperationMutates(op) && op.Object == adminClientsObject && op.Domain == AdminDomainGlobal && op.Concurrency == AdminConcurrencyNone && !op.SensitiveResponse
	}
	if op.ID == savePostureReport {
		return op.Domain == AdminDomainHandler && op.Method == http.MethodPost && op.Concurrency == AdminConcurrencyNone && op.Idempotency == AdminIdempotencyNone && op.Object == authzObjectSecurityReports && op.Action == "write" && !op.SensitiveResponse
	}
	if op.ID == "labelTrainingOutcome" {
		return op.Method == http.MethodPost && op.Concurrency == AdminConcurrencyNone && op.Idempotency == AdminIdempotencyStore && adminOperationMutates(op)
	}
	if consoleValidation(op.ID) {
		return op.Method == http.MethodPost && op.NoSideEffect && op.Concurrency == AdminConcurrencyNone && !op.SensitiveResponse
	}
	return adminOperationMutates(op) && consoleProposalConcurrency(op)
}
func writeConsoleStatus(w http.ResponseWriter, id string, status int) {
	if consoleClientOperation(id) && status >= 200 && status < 300 {
		writeJSON(w, status, map[string]string{"status": "applied"})
		return
	}
	if consoleValidation(id) && (status == 200 || status == 422) {
		writeJSON(w, status, map[string]bool{"valid": status == 200})
		return
	}
	w.WriteHeader(status)
}
