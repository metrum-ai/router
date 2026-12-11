// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

// Domain resolution and body peeking for the /admin/v1 mount (ACP-011/015).
//
// The authorization domain is an explicit request target. For a caller-directory
// resource it comes from the stored caller row (or, for an issue, from the
// requested project/environment); for content-capture maintenance it comes from
// the captured row. It is never taken from a header.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"gorm.io/gorm"
)

var (
	errAdminV1NoControlPlane = errors.New("config control-plane database is required")
	errAdminV1NoUsageStore   = errors.New("usage store is required")
)

// AdminV1CallerResourceDomain resolves the domain of a caller-directory resource:
// the stored caller row for rotate/revoke, and the requested project/environment
// for an issue. It returns "" when the operation addresses the whole directory.
func AdminV1CallerResourceDomain(db *gorm.DB, runtimeScope string, r *http.Request) (string, error) {
	if db == nil || r == nil {
		return "", errAdminV1NoControlPlane
	}
	scope := strings.TrimSpace(runtimeScope)
	var sets []configSetRow
	if err := db.Where("runtime_scope = ? AND status = ?", scope, "active").Limit(1).Find(&sets).Error; err != nil {
		return "", err
	}
	if len(sets) == 0 {
		return "", errors.New("no active configuration set")
	}
	setID := sets[0].ID
	switch {
	case r.PathValue("project") != "" && r.PathValue("environment") != "":
		project := normalizeAccountID(r.PathValue("project"))
		environment := normalizeAccountID(r.PathValue("environment"))
		if project == "" || environment == "" {
			return "", errors.New("project and environment are required")
		}
		cfg, err := LoadActiveCanonicalConfig(db, scope)
		if err != nil {
			return "", err
		}
		for _, configuredProject := range cfg.Projects {
			if normalizeAccountID(configuredProject.ID) == project && projectHasEnvironment(configuredProject, environment) {
				return authzDomainForProjectEnvironment(project, environment), nil
			}
		}
		return "", nil
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/issue"):
		body := struct {
			Project     string `json:"project"`
			Environment string `json:"environment"`
		}{}
		if err := peekAdminJSONBody(r, &body); err != nil {
			return "", err
		}
		return authzDomainForProjectEnvironment(normalizeAccountID(body.Project), normalizeAccountID(body.Environment)), nil
	case (r.Method == http.MethodPost || r.Method == http.MethodGet || r.Method == http.MethodPatch || r.Method == http.MethodDelete) && strings.TrimSpace(r.PathValue("id")) != "":
		callerID := strings.TrimSpace(r.PathValue("id"))
		if callerID == "" {
			return "", errors.New("caller id is required")
		}
		var rows []callerRow
		if err := db.Where("config_set_id = ? AND caller_id = ?", setID, callerID).Limit(1).Find(&rows).Error; err != nil {
			return "", err
		}
		// A successful deletion removes the live domain lookup. For a keyed retry,
		// authorize against the caller in the revision that the delete replaced.
		if len(rows) == 0 && r.Method == http.MethodDelete && r.Header.Get("Idempotency-Key") != "" {
			err := db.Raw(`SELECT c.project, c.environment FROM router_config_change_events e
                    JOIN router_config_callers c ON c.config_set_id = e.prev_config_set_id
                    WHERE e.runtime_scope = ? AND e.operation_id = 'deleteCaller' AND c.caller_id = ?
                    AND NOT EXISTS (SELECT 1 FROM router_config_callers remaining
                        WHERE remaining.config_set_id = e.config_set_id AND remaining.caller_id = c.caller_id)
                    ORDER BY e.config_revision DESC LIMIT 1`, scope, callerID).Scan(&rows).Error
			if err != nil {
				return "", err
			}
		}
		if len(rows) == 0 {
			return "", nil
		}
		return authzDomainForProjectEnvironment(normalizeAccountID(rows[0].Project), normalizeAccountID(rows[0].Environment)), nil
	}
	return "", nil
}

// AdminV1CapturedRowDomains wraps a captured-row domain lookup for the mount.
func AdminV1CapturedRowDomains(lookup func(requestID string) ([]string, error), r *http.Request) ([]string, error) {
	if lookup == nil || r == nil {
		return nil, errAdminV1NoUsageStore
	}
	return lookup(strings.TrimSpace(r.PathValue("request_id")))
}

// peekAdminJSONBody decodes a bounded copy of the request body and restores it, so
// the handler downstream still sees the original bytes.
func peekAdminJSONBody(r *http.Request, out any) error {
	if r == nil || r.Body == nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxAdminConfigBodyBytes+1))
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if len(raw) == 0 {
		return nil
	}
	if len(raw) > maxAdminConfigBodyBytes {
		return errors.New("request body is too large")
	}
	return json.Unmarshal(raw, out)
}
