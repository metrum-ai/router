// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/structuredfile"
)

// Both assistant backends use the console file page for bulk inputs and downloads.
const assistantStructuredFileInstruction = " For structured credential or quota files, link to [Structured files](./files). For a template, link to ./api/files/template?kind= followed by the requested kind. " +
	"Uploads, typed confirmation and one-time credential downloads take place on the file page. When the operator shares a preview, validation error or apply summary, explain the supplied IDs, actions, counts and statuses. " +
	"Attribute these observations to the shared summary. Pending rows await confirmation. A denied row needs the appropriate grant. Keep file contents and issued credentials on the file page."

const fileAPI = "/api/files/"

func structuredFileRoute(path, method string) bool {
	switch path {
	case "/files", fileAPI + "csrf", fileAPI + "template", fileAPI + "export":
		return method == "GET"
	case fileAPI + "preview", fileAPI + "apply":
		return method == "POST"
	}
	return false
}

type fileRow struct {
	ID     string `json:"id"`
	Action string `json:"action"`
	Status int    `json:"status,omitempty"`
}

type fileReport struct {
	Kind         string         `json:"kind"`
	Counts       map[string]int `json:"counts"`
	Records      []fileRow      `json:"records"`
	Confirmation string         `json:"confirmation,omitempty"`
	Batch        string         `json:"batch,omitempty"`
}

func (s *Service) handleStructuredFile(w http.ResponseWriter, r *http.Request, prefix, path string, sub adminAuthSubject) {
	s.setAdminReportHeaders(w, false)
	recorder := &adminReportStatusWriter{ResponseWriter: w}
	defer func() {
		s.recordAdminSecurityAccess(r, sub, recorder.status, "structured-file", authzObjectAdminReports, authzActionRead)
	}()
	w = recorder
	if !s.cfg.Server.AdminAuth.Authorization.Enabled || sub.subject == "" || (sub.source != "basic" && sub.source != "oidc_session") {
		http.Error(w, "console login required", 403)
		return
	}
	if status, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminReports, authzActionRead, false); denied {
		http.Error(w, "reports forbidden", status)
		return
	}
	switch path {
	case "/files":
		s.serveAdminReportAsset(w, r, "files.html")
		return
	case fileAPI + "csrf":
		s.handleAdminSecurityCSRFToken(w, r, prefix)
		return
	case fileAPI + "export":
		if r.URL.Query().Get("kind") != "ProviderConfiguration" {
			http.NotFound(w, r)
			return
		}
		s.exportProviderConfiguration(w, r)
		return
	case fileAPI + "template":
		kind := r.URL.Query().Get("kind")
		raw, err := structuredfile.Template(kind)
		if err != nil {
			http.Error(w, "unknown template", 400)
			return
		}
		filename := "template.json"
		if r.URL.Query().Get("schema") == "true" {
			raw, err = json.MarshalIndent(structuredfile.Schemas()[kind], "", "  ")
			if err != nil {
				http.Error(w, "schema unavailable", 500)
				return
			}
			filename = "schema.json"
		}
		w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
		w.Header().Set("Content-Type", "application/json")
		w.Write(raw)
		return
	}
	if !s.validAdminReportsCSRF(w, r, prefix+path) {
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, structuredfile.MaxFileBytes))
	if err != nil {
		http.Error(w, "file exceeds size limit or could not be read", 400)
		return
	}
	format := r.URL.Query().Get("format")
	doc, err := structuredfile.Parse(bytes.NewReader(raw), format)
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	report := fileReport{Kind: doc.Kind, Counts: map[string]int{}}
	for _, rec := range doc.Records {
		report.Counts[rec.Action]++
		report.Records = append(report.Records, fileRow{ID: rec.ID, Action: rec.Action})
	}
	etag, revision, err := s.adminV1CurrentETag(r)
	if err != nil {
		http.Error(w, "configuration revision unavailable", 503)
		return
	}
	phrase := doc.Confirmation()
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	var keyRevisions []int64
	if doc.Kind == "AdminCredentials" {
		keyRevisions = s.fileAdminKeyRevisions(r, sub, doc.Records)
		// Bind target revisions to the same receipt as the exact input bytes.
		binding, _ := json.Marshal(keyRevisions)
		digest = fmt.Sprintf("%x", sha256.Sum256(append([]byte(digest), binding...)))
	}
	if path == fileAPI+"preview" {
		report.Confirmation = phrase
		// The confirmation must expire before its per-record replay keys can be reused.
		now := s.adminNow()
		report.Batch = fmt.Sprintf("%d.%s", now.Add(s.fileReceiptTTL()).UnixNano(), requestID())
		w.Header().Set("ETag", etag)
		proof, err := s.issueFileReceipt(r.Context(), fileReceiptFields(sub, format, digest, etag, report.Batch), now)
		if err != nil {
			http.Error(w, "preview store unavailable", 503)
			return
		}
		w.Header().Set("X-File-Digest", proof)
		writeJSON(w, 200, report)
		return
	}
	batch := r.Header.Get("X-File-Batch")
	if r.Header.Get("X-File-Confirm") != phrase || !currentFileBatch(batch, s.adminNow()) {
		http.Error(w, "preview and typed confirmation required", 400)
		return
	}
	if r.Header.Get("If-Match") != etag {
		http.Error(w, "configuration changed; preview again", 412)
		return
	}
	valid, err := s.verifyFileReceipt(r.Context(), fileReceiptFields(sub, format, digest, etag, batch), r.Header.Get("X-File-Digest"), s.adminNow())
	if err != nil {
		http.Error(w, "preview store unavailable", 503)
		return
	}
	if !valid {
		http.Error(w, "preview required", 400)
		return
	}
	if s.structuredFileDispatch == nil {
		http.Error(w, "console writes unavailable", 503)
		return
	}
	registry, err := s.adminV1ProductionRegistry()
	if err != nil {
		http.Error(w, "operation registry unavailable", 503)
		return
	}
	var secrets []map[string]any
	for i, rec := range doc.Records {
		op, ok := registry.Lookup(fileOperation(doc.Kind, rec.Action))
		if !ok {
			report.Records[i].Status = 404
			continue
		}
		key := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%s/%s/%d", batch, digest, i))))
		recordRequest := r
		if keyRevisions != nil {
			guard := adminKeyApprovalRevision{configTag: etag, keyRevision: keyRevisions[i]}
			recordRequest = r.WithContext(context.WithValue(r.Context(), adminKeyApprovalContextKey{}, guard))
		}
		status, secret := s.runFileRecord(recordRequest, sub, op, rec, key, AdminETagForRevision(revision))
		if status >= 200 && status < 300 && doc.Kind != "AdminCredentials" {
			revision++
		}
		report.Records[i].Status = status
		if secret != nil {
			secrets = append(secrets, secret)
		}
	}
	if len(secrets) == 0 {
		writeJSON(w, 200, report)
		return
	}
	parts := multipart.NewWriter(w)
	w.Header().Set("Content-Type", parts.FormDataContentType())
	w.Header().Set("Content-Disposition", `attachment; filename="structured-file-result.multipart"`)
	summary, _ := json.Marshal(report)
	if parts.WriteField("report", string(summary)) != nil {
		return
	}
	part, err := parts.CreateFormFile("credentials", "credentials.json")
	if err != nil {
		return
	}
	_ = json.NewEncoder(part).Encode(map[string]any{"apiVersion": "metrum.ai/router/v1", "kind": doc.Kind, "records": secrets})
	_ = parts.Close()
}

// Capture key lifecycle revisions only for operators with the exact rotation grant.
// A zero target revision cannot authorize rotation of an existing generation.
func (s *Service) fileAdminKeyRevisions(r *http.Request, sub adminAuthSubject, records []structuredfile.Record) []int64 {
	revisions := make([]int64, len(records))
	who := authorizationSubject{subject: sub.subject, domain: AdminGlobalDomain}
	if !s.currentAuthorizer().enforceConsoleGovernance(who, adminKeyObject, adminKeyActionRotate) {
		return revisions
	}
	for i, rec := range records {
		if rec.Action != "rotate" {
			continue
		}
		tag, err := s.adminKeyTargetTag(r, rec.ID)
		if err == nil {
			_, revisions[i], _ = splitAdminKeyTag(tag)
		}
	}
	return revisions
}

// The integration with consoleWrites.mux supplies this private adapter. It must
// bind the browser request and resolve the target domain for each operation.
type fileDispatch func(parent *http.Request, subject adminAuthSubject, op Operation, w http.ResponseWriter, request *http.Request)

func currentFileBatch(batch string, now time.Time) bool {
	deadline, nonce, ok := strings.Cut(batch, ".")
	if !ok || nonce == "" || len(batch) > 128 {
		return false
	}
	expires, err := strconv.ParseInt(deadline, 10, 64)
	return err == nil && now.UnixNano() < expires
}

func fileOperation(kind, action string) string {
	switch kind {
	case "ProviderCredentials":
		return "putProvider"
	case "CallerQuotas":
		return "updateCallerQuota"
	case "CallerKeys":
		switch action {
		case "issue":
			return "issueCaller"
		case "rotate":
			return "rotateCaller"
		case "revoke":
			return "revokeCaller"
		}
	case "AdminCredentials":
		switch action {
		case "issue":
			return "issueAdminKey"
		case "rotate":
			return "rotateAdminKey"
		case "revoke":
			return "revokeAdminKey"
		}
	}
	return ""
}

func (s *Service) runFileRecord(parent *http.Request, sub adminAuthSubject, op Operation, rec structuredfile.Record, key, etag string) (int, map[string]any) {
	body := rec.Body
	path := strings.NewReplacer("{id}", url.PathEscape(rec.ID), "{provider}", url.PathEscape(rec.ID)).Replace(op.Path)
	if op.ID == "putProvider" {
		path += "?reference_only=true"
		body = map[string]any{"api_key_env": rec.Body["api_key_env"]}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return 400, nil
	}
	r, err := http.NewRequestWithContext(parent.Context(), op.Method, path, bytes.NewReader(raw))
	if err != nil {
		return 400, nil
	}
	r.RemoteAddr = parent.RemoteAddr
	if strings.Contains(op.Path, "{id}") {
		r.SetPathValue("id", rec.ID)
	}
	if strings.Contains(op.Path, "{provider}") {
		r.SetPathValue("provider", rec.ID)
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("If-Match", etag)
	r.Header.Set("Idempotency-Key", key)
	out := httptest.NewRecorder()
	s.structuredFileDispatch(parent, sub, op, out, r)
	if out.Code < 200 || out.Code >= 300 || !op.SensitiveResponse {
		return out.Code, nil
	}
	var result struct {
		ID, Token, Secret string
		CallerID          string `json:"caller_id"`
		Caller            struct{ ID string }
	}
	if json.Unmarshal(out.Body.Bytes(), &result) != nil {
		return 502, nil
	}
	var id, field, value string
	switch op.ID {
	case "issueCaller":
		id, field, value = result.Caller.ID, "token", result.Token
	case "rotateCaller":
		id, field, value = result.CallerID, "token", result.Token
	case "issueAdminKey", "rotateAdminKey":
		id, field, value = result.ID, "secret", result.Secret
	}
	if id == "" || value == "" {
		return 502, nil
	}
	return out.Code, map[string]any{"id": id, "action": "issued", "body": map[string]string{field: value}}
}
