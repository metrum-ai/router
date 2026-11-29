// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"gopkg.in/yaml.v3"
	"net/http"
	"strings"
	"unicode"
)

type adminCallerUpdateRequest struct {
	Allow  *[]string             `json:"allow,omitempty"`
	Rate   *adminCallerRatePatch `json:"rate,omitempty"`
	Labels *map[string]string    `json:"labels,omitempty"`
}

type adminCallerRatePatch struct {
	Remove     []string `json:"remove,omitempty"`
	RPM        *int     `json:"rpm,omitempty"`
	TPM        *int     `json:"tpm,omitempty"`
	Concurrent *int     `json:"concurrent,omitempty"`
}

func (body adminCallerUpdateRequest) apply(cfg *Config, caller *CallerConfig) error {
	invalid := configAdminError(422, "invalid-caller-update", "caller groups, rate limits or labels are invalid")
	if body.Allow == nil && body.Rate == nil && body.Labels == nil {
		return invalid
	}
	if caller.Honeytoken != nil && (body.Allow != nil || body.Rate != nil) {
		return configAdminError(422, "honeytoken-protected", "honeytoken allowed groups and rate limits cannot be edited")
	}
	if body.Allow != nil {
		if len(*body.Allow) == 0 || len(*body.Allow) > 256 {
			return invalid
		}
		seen := map[string]bool{}
		for _, group := range *body.Allow {
			if _, ok := cfg.Models[group]; !ok || seen[group] {
				return invalid
			}
			seen[group] = true
		}
		caller.Allow = *body.Allow
	}
	if rate := body.Rate; rate != nil {
		if rate.RPM == nil && rate.TPM == nil && rate.Concurrent == nil && len(rate.Remove) == 0 {
			return invalid
		}
		fields := map[string]struct{ patch, stored *int }{
			"rpm": {rate.RPM, &caller.Rate.RPM}, "tpm": {rate.TPM, &caller.Rate.TPM},
			"concurrent": {rate.Concurrent, &caller.Rate.Concurrent},
		}
		for _, name := range rate.Remove {
			field, ok := fields[name]
			if !ok || field.patch != nil {
				return invalid
			}
			*field.stored = 0
			delete(fields, name) // A second removal of the same field is invalid.
		}
		for _, field := range fields {
			if field.patch == nil {
				continue
			}
			if *field.patch <= 0 {
				return invalid
			}
			*field.stored = *field.patch
		}
	}
	if body.Labels != nil {
		if len(*body.Labels) > 32 {
			return invalid
		}
		for k, v := range *body.Labels {
			if len(k) == 0 || len(k) > 64 || len(v) > 128 || strings.IndexFunc(v, unicode.IsControl) >= 0 {
				return invalid
			}
			for _, c := range k {
				if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._-", c)) {
					return invalid
				}
			}
		}
		caller.Labels = *body.Labels
	}
	return nil
}

func (h *configAdminHandler) handleUpdateCaller(w http.ResponseWriter, r *http.Request) {
	subject, ok := h.authenticate(w, r)
	if !ok || !h.authorize(w, r, subject, adminPermissionCallersUpdate) || !h.writeGate(w) {
		return
	}
	var body adminCallerUpdateRequest
	if !decodeConfigAdminBody(w, r, &body) {
		return
	}
	expected, valid := parseIfMatch(r)
	if !valid || expected == nil {
		writeConfigAdminError(w, 400, "config-invalid-request", "If-Match revision is required")
		return
	}
	audit, err := adminAuditMetaForWrite(r, subject, authzObjectAdminCallers, "update")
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
			return body.apply(cfg, caller)
		}
		return configAdminError(404, "caller-not-found", "caller is not in the active configuration")
	}, func(raw []byte, _ *Config) ([]byte, error) { return body.patchDocument(raw, callerIndex) })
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
	if body.Rate != nil && len(body.Rate.Remove) > 0 {
		receipt["removed_rate_limits"] = body.Rate.Remove
	}
	writeJSON(w, 200, receipt)
}

// Change only keys owned by this operation. Re-encoding the entire typed Config
// would materialize defaults and discard fields outside its YAML representation.
func (body adminCallerUpdateRequest) patchDocument(raw []byte, callerIndex int) ([]byte, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	callers, _ := doc["callers"].([]any)
	if callerIndex < 0 || callerIndex >= len(callers) {
		return nil, configAdminError(400, "config-invalid", "invalid caller directory")
	}
	row, ok := callers[callerIndex].(map[string]any)
	if !ok {
		return nil, configAdminError(400, "config-invalid", "invalid caller record")
	}
	if body.Allow != nil {
		row["allow"] = *body.Allow
	}
	if body.Labels != nil {
		row["labels"] = *body.Labels
	}
	if rate := body.Rate; rate != nil {
		values, _ := row["rate"].(map[string]any)
		if values == nil {
			values = map[string]any{}
		}
		for k, v := range map[string]*int{"rpm": rate.RPM, "tpm": rate.TPM, "concurrent": rate.Concurrent} {
			if v != nil {
				values[k] = *v
			}
		}
		for _, field := range rate.Remove {
			delete(values, field)
		}
		row["rate"] = values
	}
	return yaml.Marshal(doc)
}
