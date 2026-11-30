// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"

	"gopkg.in/yaml.v3"
)

func (h *configAdminHandler) handleDeleteCaller(w http.ResponseWriter, r *http.Request) {
	subject, ok := h.authenticate(w, r)
	if !ok || !h.authorize(w, r, subject, adminPermissionCallersDelete) || !h.writeGate(w) {
		return
	}
	expected, valid := parseIfMatch(r)
	if !valid || expected == nil {
		writeConfigAdminError(w, 400, "config-invalid-request", "If-Match revision is required")
		return
	}
	audit, err := adminAuditMetaForWrite(r, subject, authzObjectAdminCallers, "delete")
	if err != nil {
		writeConfigAdminError(w, 503, "audit-unavailable", "the audit store is unavailable")
		return
	}
	id := r.PathValue("id")
	var callerIndex int
	result, err := writeAdminConfigRevisionWithEncoder(h.deps.DB, h.deps.RuntimeScope, subject.subject, *expected, audit, "admin-api:caller:"+id, h.now(), func(cfg *Config) error {
		for i := range cfg.Callers {
			caller := &cfg.Callers[i]
			if caller.ID != id {
				continue
			}
			if subject.domain != AdminGlobalDomain && authzDomainForProjectEnvironment(normalizeAccountID(caller.Project), normalizeAccountID(caller.Environment)) != subject.domain {
				return configAdminError(403, "admin-forbidden", "caller domain differs from the authorized target")
			}
			callerIndex = i
			if caller.Status != accountStatusDisabled || caller.ContainmentSource != "" || caller.ContainmentExpiresAt != "" {
				return configAdminError(409, "caller-not-retired", "revoke the caller before deleting it")
			}
			cfg.Callers = append(cfg.Callers[:i], cfg.Callers[i+1:]...)
			return nil
		}
		return configAdminError(404, "caller-not-found", "caller is not in the active configuration")
	}, func(raw []byte, _ *Config) ([]byte, error) {
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
		callers, ok := doc["callers"].([]any)
		if !ok || callerIndex >= len(callers) {
			return nil, configAdminError(400, "config-invalid", "invalid caller directory")
		}
		doc["callers"] = append(callers[:callerIndex], callers[callerIndex+1:]...)
		return yaml.Marshal(doc)
	})
	if err != nil {
		h.mapWriteError(w, err)
		return
	}
	if h.deps.Reload != nil {
		if err := h.deps.Reload(); err != nil {
			writeConfigAdminError(w, 503, "config-reload-failed", "the configuration was saved but this replica could not reload it")
			return
		}
	}
	receipt := map[string]any{"caller_id": id, "revision": result.Revision, "set_id": result.SetID}
	writeJSON(w, 200, receipt)
}
