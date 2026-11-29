// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

var quotaStatusUnavailable = assistantToolError{"unavailable", "Current quota status could not be matched to the configured caller."}

func assistantQuotaSummary(c CallerConfig) string {
	label := func(limit int64, unit string) string {
		if limit <= 0 {
			return "unlimited " + unit
		}
		return fmt.Sprintf("%d %s", limit, unit)
	}
	parts := []string{"Daily: " + label(c.Quota.Day.Requests, "requests") + ", " + label(c.Quota.Day.Tokens, "tokens"),
		"monthly: " + label(c.Quota.Month.Requests, "requests") + ", " + label(c.Quota.Month.Tokens, "tokens"),
		"lifetime: " + label(c.Key.LifetimeTokens, "tokens")}
	if c.Quota.SoftPct > 0 {
		parts = append(parts, fmt.Sprintf("quota soft threshold: %d%%", c.Quota.SoftPct))
	}
	if c.Key.SoftPct > 0 {
		parts = append(parts, fmt.Sprintf("lifetime soft threshold: %d%%", c.Key.SoftPct))
	}
	return strings.Join(parts, "; ") + "."
}

func (s *Service) assistantQuotaConfig(r *http.Request) (*Config, string, error) {
	var deps ConfigAdminDeps
	if s.configControlPlane != nil {
		if s.cfg == nil {
			return nil, "", unavailableTool
		}
		deps.DB = s.configControlPlane.WithContext(r.Context())
		deps.RuntimeScope = s.cfg.Server.ConfigSource.RuntimeScope
	} else if s.configSnapshot != nil {
		deps.CurrentConfig = s.configSnapshot.Load
	}
	cfg, setID, _, err := newConfigAdminHandler(deps).activeConfigForRead()
	if err != nil {
		return nil, "", unavailableTool
	}
	return cfg, setID, nil
}

func (s *Service) assistantQuotaDomainAllows(r *http.Request, sub adminAuthSubject, project, environment, object, action string) bool {
	domain := authzDomainForProjectEnvironment(project, environment)
	if sub.domain != AdminGlobalDomain && sub.domain != domain {
		return false
	}
	sub.domain = domain
	_, _, denied := s.reportsAuthorize(r, sub, object, action, false)
	return !denied
}

type assistantQuotaPivotRow struct {
	User              string `json:"user"`
	CallerKey         string `json:"callerKey"`
	DailyRequestLimit *int64 `json:"dailyRequestLimit"`
	RemainingRequests *int64 `json:"remainingRequests"`
}
type assistantQuotaPivotResult struct {
	Rows []assistantQuotaPivotRow `json:"rows"`
}

func assistantQuotaPivotDefinition() map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{"name": "getCallerQuotaPivot", "description": "For a grouped inventory spanning multiple users and keys, build the users × caller keys pivot with configured daily request limits and live remaining requests, grouped by user. Null means unlimited.", "parameters": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}}}
}

// The pivot joins three independently authorized reads in the selected domain.
func (s *Service) assistantQuotaPivotGrants(r *http.Request, sub adminAuthSubject) bool {
	for _, grant := range [][2]string{{authzObjectAdminCallers, authzActionList}, {authzObjectAdminQuotas, authzActionRead}, {authzObjectAdminReports, authzActionRead}} {
		if _, _, denied := s.reportsAuthorize(r, sub, grant[0], grant[1], false); denied {
			return false
		}
	}
	return true
}

func (s *Service) assistantQuotaPivot(r *http.Request, sub adminAuthSubject, args json.RawMessage) (any, error) {
	if sub.subject == "" || sub.domain == "" {
		return nil, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied || !s.assistantQuotaPivotGrants(r, sub) {
		return nil, forbiddenTool
	}
	if _, err := (assistantKeyContract{}).parseArgs(args); err != nil {
		return nil, err
	}
	if s.configControlPlane == nil {
		return nil, callerDirectoryFileMode
	}
	cfg, setID, err := s.assistantQuotaConfig(r)
	if err != nil {
		return nil, err
	}
	h := newCallerAdminHandler(CallerAdminDeps{DB: s.configControlPlane.WithContext(r.Context()), RuntimeScope: s.cfg.Server.ConfigSource.RuntimeScope})
	directory, failure := h.listCallers(func(domain string) bool {
		if sub.domain != AdminGlobalDomain && sub.domain != domain {
			return false
		}
		scoped := sub
		scoped.domain = domain
		return s.assistantQuotaPivotGrants(r, scoped)
	}, true)
	if failure != nil || directory.ConfigSetID != setID {
		return nil, callerDirectoryUnavailable
	}
	if s.quota == nil {
		return nil, quotaStatusUnavailable
	}
	if len(directory.Callers) > assistantKeyMaxRows {
		return nil, assistantToolError{"unavailable", "The authorized inventory exceeds the pivot row limit."}
	}
	callers := make(map[string]CallerConfig, len(cfg.Callers))
	for _, c := range cfg.Callers {
		callers[c.ID] = c
	}
	result := assistantQuotaPivotResult{Rows: []assistantQuotaPivotRow{}}
	now := time.Now().UTC()
	for _, row := range directory.Callers {
		c, ok := callers[row.ID]
		if !ok || c.Project != row.Project || c.Environment != row.Environment {
			return nil, quotaStatusUnavailable
		}

		limit, left, err := s.quota.assistantDailyRequests(c, now)
		if err != nil {
			return nil, err
		}
		result.Rows = append(result.Rows, assistantQuotaPivotRow{keyField(row.OwnerUser), keyField(row.ID), limit, left})
	}
	sort.Slice(result.Rows, func(i, j int) bool {
		a, b := result.Rows[i], result.Rows[j]
		if a.User != b.User {
			return a.User < b.User
		}
		return a.CallerKey < b.CallerKey
	})
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > assistantModelBytes {
		return nil, unavailableTool
	}
	safe, err := assistantFilterText(string(raw))
	if err != nil || json.Unmarshal([]byte(safe), &result) != nil {
		return nil, internalToolError
	}
	return result, nil
}

// Match live counters to the same caller, domain, and configured daily limit
// before using the quota-status calculation. A missing status fails the read.
func (q *quotaStore) assistantDailyRequests(c CallerConfig, now time.Time) (*int64, *int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	live := q.callers[c.ID]
	limit := c.Quota.Day.Requests
	if live == nil || live.cfg.Project != c.Project || live.cfg.Environment != c.Environment || live.cfg.Quota.Day.Requests != limit {
		return nil, nil, quotaStatusUnavailable
	}
	if limit <= 0 {
		return nil, nil, nil
	}
	st, _ := q.statusCountersLocked(live, now)
	left := remaining(limit, st.DayRequests)
	return &limit, &left, nil
}
