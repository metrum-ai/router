// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"gopkg.in/yaml.v3"
	"net/http"
)

type quotaMigrationResponse struct {
	Plan     QuotaMigrationPlan `json:"plan"`
	Revision int64              `json:"revision"`
	ETag     string             `json:"etag"`
	SetID    string             `json:"set_id"`
}

func (h *configAdminHandler) handleQuotaDefaultsPlan(w http.ResponseWriter, r *http.Request) {
	subject, ok := h.authenticate(w, r)
	if !ok || !h.authorize(w, r, subject, adminPermissionConfigRead) || !h.writeGate(w) {
		return
	}
	var req QuotaMigrationRequest
	if !decodeConfigAdminBody(w, r, &req) {
		return
	}
	state, _, err := loadConfigAdminRuntime(h.deps.DB, h.deps.RuntimeScope)
	if err != nil {
		h.mapWriteError(w, err)
		return
	}
	raw, err := ExportCanonicalYAML(h.deps.DB, state.ActiveSetID)
	if err != nil {
		h.mapWriteError(w, err)
		return
	}
	plan, _, err := PlanQuotaDefaultsMigration(raw, req, h.now())
	if err != nil {
		writeConfigAdminError(w, 422, "quota-migration-invalid", err.Error())
		return
	}
	writeJSON(w, 200, quotaMigrationResponse{plan, state.Revision, AdminETagForRevision(state.Revision), state.ActiveSetID})
}

func (h *configAdminHandler) handleQuotaDefaultsApply(w http.ResponseWriter, r *http.Request) {
	subject, ok := h.authenticate(w, r)
	if !ok || !h.authorize(w, r, subject, adminPermissionConfigActivate) || !h.writeGate(w) {
		return
	}
	revision, valid := parseIfMatch(r)
	if !valid {
		writeConfigAdminError(w, 400, "config-invalid-request", "invalid If-Match")
		return
	}
	if revision == nil {
		writeConfigAdminError(w, 428, "precondition-required", "If-Match is required")
		return
	}
	var req QuotaMigrationRequest
	if !decodeConfigAdminBody(w, r, &req) {
		return
	}
	audit, err := adminAuditMetaForWrite(r, subject, authzObjectAdminConfig, "activate")
	if err != nil {
		writeConfigAdminError(w, 503, "audit-unavailable", "the audit store is unavailable")
		return
	}
	var plan QuotaMigrationPlan
	now := h.now()
	result, err := writeAdminDocumentRevision(h.deps.DB, h.deps.RuntimeScope, subject.subject, *revision, audit, "quota-defaults-migration", now, func(raw []byte) ([]byte, *Config, error) {
		var patched []byte
		var err error
		plan, patched, err = PlanQuotaDefaultsMigration(raw, req, now)
		if err != nil {
			return nil, nil, configAdminError(422, "quota-migration-invalid", err.Error())
		}
		if !plan.Changed {
			return nil, nil, nil
		}
		var cfg Config
		if err = yaml.Unmarshal(patched, &cfg); err != nil {
			return nil, nil, configAdminError(422, "config-invalid", "invalid staged config")
		}
		return patched, &cfg, nil
	})
	if err != nil {
		h.mapWriteError(w, err)
		return
	}
	if h.deps.Reload != nil && plan.Changed {
		if err = h.deps.Reload(); err != nil {
			writeConfigAdminError(w, 503, "config-reload-failed", "the configuration was saved but this replica could not reload it")
			return
		}
	}
	writeJSON(w, 200, quotaMigrationResponse{plan, result.Revision, AdminETagForRevision(result.Revision), result.SetID})
}
