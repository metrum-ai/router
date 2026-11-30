// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
	"net/http/httptest"

	"github.com/metrum-ai/router/internal/structuredfile"
)

const structuredExportMedia = "application/vnd.metrum.router.structured+json"

// The export route has already authorized export and resolved its domain.
// Reading the summary requires the intersection of the read and export scopes.
func (s *Service) exportStructuredReportSummary(w http.ResponseWriter, r *http.Request, subject adminAuthSubject, globalExport bool) {
	status, code, denied := s.reportsAuthorize(r, subject, authzObjectAdminReports, authzActionRead, false)
	if denied {
		s.recordAdminSecurityAccess(r, subject, status, code, authzObjectAdminReports, authzActionRead)
		writeAdminSurfaceError(w, r, status, code, "reports-forbidden")
		return
	}
	_, _, globalReadDenied := s.reportsAuthorize(r, subject, authzObjectAdminReports, authzActionRead, true)
	writeStructuredExport(w, "ReportSummary", func(out http.ResponseWriter) {
		s.handleAdminReportSummary(out, r, subject, globalExport && !globalReadDenied)
	})
}

// Use the listProviders handler's active configuration selection and redaction.
// Its registry domain is global even when the browser has scoped report access.
func (s *Service) exportProviderConfiguration(w http.ResponseWriter, r *http.Request) {
	h := newConfigAdminHandler(ConfigAdminDeps{
		DB: s.configControlPlane, RuntimeScope: s.cfg.Server.ConfigSource.RuntimeScope,
		CurrentConfig: s.configSnapshot.Load, LoadedRevision: s.loadedConfigRevision,
		Authenticate: s.reportsAdminSubject,
		Decide: func(out http.ResponseWriter, req *http.Request, subject adminAuthSubject, permission string) bool {
			object, action, ok := adminPermissionObjectAction(permission)
			if !ok {
				http.Error(out, "unknown permission", 403)
				return false
			}
			status, code, denied := s.reportsAuthorize(req, subject, object, action, true)
			if denied {
				s.recordAdminSecurityAccess(req, subject, status, code, object, action)
				writeAdminSurfaceError(out, req, status, code, "providers-forbidden")
				return false
			}
			return true
		},
	})
	writeStructuredExport(w, "ProviderConfiguration", func(out http.ResponseWriter) { h.handleListProviders(out, r) })
}

// Oversize and error responses are discarded before any attachment headers or
// source bytes reach the client.
func writeStructuredExport(w http.ResponseWriter, kind string, read func(http.ResponseWriter)) {
	discard := httptest.NewRecorder()
	discard.Body = nil
	out := newAdminCaptureWriter(discard, nil, structuredfile.MaxFileBytes)
	read(out)
	if status := out.Status(); status != http.StatusOK {
		if status < 400 || status > 599 {
			status = http.StatusBadGateway
		}
		http.Error(w, "export source unavailable", status)
		return
	}
	if out.Overflowed() {
		http.Error(w, "export exceeds size limit", http.StatusRequestEntityTooLarge)
		return
	}
	raw, err := structuredfile.Export(kind, out.buffer.Bytes())
	if err != nil {
		http.Error(w, "invalid export source", http.StatusBadGateway)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", structuredExportMedia)
	w.Header().Set("Content-Disposition", `attachment; filename="`+kind+`.json"`)
	_, _ = w.Write(raw)
}
