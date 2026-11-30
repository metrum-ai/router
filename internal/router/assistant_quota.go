// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"sort"
	"strings"
	"time"
)

var quotaStatusUnavailable = assistantToolError{"unavailable", "Current quota status could not be matched to the configured caller."}

func assistantQuotaSummary(effective ResolvedCallerQuota) string {
	if effective.Quota.Unlimited {
		return fmt.Sprintf("Unlimited (explicit) (%s, %s).", effective.Source, effective.Scope)
	}
	q := effective.Quota
	label := func(dimension string, limit int64, unit string) string {
		if limit <= 0 {
			return "no cap on " + unit
		}
		origin := effective.Origins[dimension]
		return fmt.Sprintf("%d %s (%s, %s)", limit, unit, origin.Source, origin.Scope)
	}
	parts := []string{"Daily: " + label("day.requests", q.Day.Requests, "requests") + ", " + label("day.tokens", q.Day.Tokens, "tokens"),
		"monthly: " + label("month.requests", q.Month.Requests, "requests") + ", " + label("month.tokens", q.Month.Tokens, "tokens"),
		"lifetime: " + label("lifetime_tokens", q.LifetimeTokens, "tokens")}
	if q.SoftPct > 0 {
		parts = append(parts, fmt.Sprintf("quota soft threshold: %d%%", q.SoftPct))
	}
	if q.KeySoftPct > 0 {
		parts = append(parts, fmt.Sprintf("lifetime soft threshold: %d%%", q.KeySoftPct))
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

type assistantQuotaBound struct {
	Dimension string `json:"dimension"`
	Amount    int64  `json:"amount"`
	Unit      string `json:"unit"`
	Source    string `json:"source"`
	Scope     string `json:"scope"`
}

func assistantQuotaBounds(policy *ResolvedCallerQuota) []assistantQuotaBound {
	q := policy.Quota
	var bounds []assistantQuotaBound
	for _, field := range []struct {
		dimension, unit string
		amount          int64
	}{
		{"day.tokens", "tokens", q.Day.Tokens}, {"month.requests", "requests", q.Month.Requests},
		{"month.tokens", "tokens", q.Month.Tokens}, {"lifetime_tokens", "tokens", q.LifetimeTokens},
	} {
		if field.amount > 0 {
			origin := policy.Origins[field.dimension]
			bounds = append(bounds, assistantQuotaBound{field.dimension, field.amount, field.unit, origin.Source, keyField(origin.Scope)})
		}
	}
	return bounds
}

type assistantQuotaPivotRow struct {
	Status            string                `json:"status"`
	Bounds            []assistantQuotaBound `json:"bounds,omitempty"`
	Source            string                `json:"source"`
	Scope             string                `json:"scope"`
	Unlimited         bool                  `json:"unlimited"`
	User              string                `json:"user"`
	CallerKey         string                `json:"callerKey"`
	DailyRequestLimit *int64                `json:"dailyRequestLimit"`
	RemainingRequests *int64                `json:"remainingRequests"`
}
type assistantQuotaPivotResult struct {
	Rows []assistantQuotaPivotRow `json:"rows"`
}

func assistantQuotaPivotDefinition() map[string]any {
	return map[string]any{"type": "function", "function": map[string]any{"name": "getCallerQuotaPivot", "description": "Compare quota limits and live daily request balances across caller keys, grouped by user. Bounds list effective daily token, monthly request/token and lifetime token caps with each origin. Source and scope describe the daily request cap, first finite bound, or explicit unlimited policy. For the complete policy of an individual caller, follow the row_detail operation using that row’s callerKey.", "parameters": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}}}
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
	h := newCallerAdminHandler(CallerAdminDeps{DB: s.configControlPlane.WithContext(r.Context()), RuntimeScope: s.cfg.Server.ConfigSource.RuntimeScope})
	directory, failure := h.listCallers(func(domain string) bool {
		if sub.domain != AdminGlobalDomain && sub.domain != domain {
			return false
		}
		scoped := sub
		scoped.domain = domain
		return s.assistantQuotaPivotGrants(r, scoped)
	}, true)
	if failure != nil {
		return nil, callerDirectoryUnavailable
	}
	if s.quota == nil {
		return nil, quotaStatusUnavailable
	}
	if len(directory.Callers) > assistantKeyMaxRows {
		return nil, assistantToolError{"unavailable", "The authorized inventory exceeds the pivot row limit."}
	}
	result := assistantQuotaPivotResult{Rows: []assistantQuotaPivotRow{}}
	now := time.Now().UTC()
	for _, row := range directory.Callers {
		effective := row.EffectiveQuota
		if effective == nil {
			return nil, quotaStatusUnavailable
		}
		limit, left, err := s.quota.assistantDailyRequests(row, now)
		if err != nil {
			return nil, err
		}
		origin := effective.Origins["day.requests"]
		bounds := assistantQuotaBounds(effective)
		if limit == nil && len(bounds) > 0 {
			origin = QuotaOrigin{Source: bounds[0].Source, Scope: bounds[0].Scope}
		}
		if effective.Quota.Unlimited {
			origin.Source, origin.Scope = effective.Source, effective.Scope
		}
		result.Rows = append(result.Rows, assistantQuotaPivotRow{Status: row.Status, User: keyField(row.OwnerUser), CallerKey: keyField(row.ID),
			Bounds: bounds, DailyRequestLimit: limit, RemainingRequests: left, Source: origin.Source, Scope: keyField(origin.Scope), Unlimited: effective.Quota.Unlimited})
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
func (q *quotaStore) assistantDailyRequests(c callerAdminCallerView, now time.Time) (*int64, *int64, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	live := q.callers[c.ID]
	limit := c.EffectiveQuota.Quota.Day.Requests
	if live == nil || live.cfg.Project != c.Project || live.cfg.Environment != c.Environment || live.effectiveQuota.Quota != c.EffectiveQuota.Quota ||
		live.effectiveQuota.Source != c.EffectiveQuota.Source || live.effectiveQuota.Scope != c.EffectiveQuota.Scope ||
		!maps.Equal(live.effectiveQuota.Origins, c.EffectiveQuota.Origins) {
		return nil, nil, quotaStatusUnavailable
	}
	if limit <= 0 {
		return nil, nil, nil
	}
	st, _ := q.statusCountersLocked(live, now)
	left := remaining(limit, st.DayRequests)
	return &limit, &left, nil
}
