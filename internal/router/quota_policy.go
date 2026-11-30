// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// ResolvedCallerQuota describes an effective enforcement policy. Config.Callers
// retains the declaration, so saving or exporting it preserves inheritance.
type QuotaOrigin struct {
	Source string `json:"source"`
	Scope  string `json:"scope"`
}

type ResolvedCallerQuota struct {
	Origins map[string]QuotaOrigin `json:"origins"`
	Quota   QuotaConfig            `json:"quota"`
	Source  string                 `json:"source"`
	Scope   string                 `json:"scope"`
}

var errMissingCallerQuota = errors.New("no finite or explicitly unlimited quota")

func (q QuotaConfig) finite() bool {
	return q.Day.Requests > 0 || q.Day.Tokens > 0 || q.Month.Requests > 0 || q.Month.Tokens > 0 || q.LifetimeTokens > 0
}

func (q QuotaConfig) validate() error {
	if q.Day.Requests < 0 || q.Day.Tokens < 0 || q.Month.Requests < 0 || q.Month.Tokens < 0 || q.LifetimeTokens < 0 {
		return errors.New("quota limits must be nonnegative")
	}
	if q.SoftPct < 0 || q.SoftPct > 100 || q.KeySoftPct < 0 || q.KeySoftPct > 100 {
		return errors.New("quota thresholds must be between 0 and 100")
	}
	if q.Unlimited && (q.finite() || q.SoftPct != 0 || q.KeySoftPct != 0) {
		return errors.New("unlimited cannot be combined with limits or thresholds")
	}
	return nil
}

func (r *ResolvedCallerQuota) overlay(q *QuotaConfig, source, scope string) error {
	if q == nil {
		return nil
	}
	if err := q.validate(); err != nil {
		return fmt.Errorf("%s %q: %w", source, scope, err)
	}
	if *q == (QuotaConfig{}) {
		return nil
	}
	if q.Unlimited {
		*r = ResolvedCallerQuota{Quota: *q, Source: source, Scope: scope, Origins: map[string]QuotaOrigin{}}
		return nil
	}
	// Positive declared bounds override matching dimensions. A partial policy
	// does not discard independent request, token, or lifetime constraints.
	if q.finite() {
		r.Quota.Unlimited = false
	}
	if q.Day.Requests > 0 {
		r.Quota.Day.Requests = q.Day.Requests
		r.Origins["day.requests"] = QuotaOrigin{Source: source, Scope: scope}
	}
	if q.Day.Tokens > 0 {
		r.Quota.Day.Tokens = q.Day.Tokens
		r.Origins["day.tokens"] = QuotaOrigin{Source: source, Scope: scope}
	}
	if q.Month.Requests > 0 {
		r.Quota.Month.Requests = q.Month.Requests
		r.Origins["month.requests"] = QuotaOrigin{Source: source, Scope: scope}
	}
	if q.Month.Tokens > 0 {
		r.Quota.Month.Tokens = q.Month.Tokens
		r.Origins["month.tokens"] = QuotaOrigin{Source: source, Scope: scope}
	}
	if q.LifetimeTokens > 0 {
		r.Quota.LifetimeTokens = q.LifetimeTokens
		r.Origins["lifetime_tokens"] = QuotaOrigin{Source: source, Scope: scope}
	}
	if q.SoftPct > 0 {
		r.Quota.SoftPct = q.SoftPct
		r.Origins["soft_pct"] = QuotaOrigin{Source: source, Scope: scope}
	}
	if q.KeySoftPct > 0 {
		r.Quota.KeySoftPct = q.KeySoftPct
		r.Origins["key_soft_pct"] = QuotaOrigin{Source: source, Scope: scope}
	}
	r.Source, r.Scope = source, scope
	return r.Quota.validate()
}

// ResolveCallerQuota overlays the global, project, environment and caller
// declarations in order. Legacy key fields are caller-level declarations.
func (c *Config) ResolveCallerQuota(caller CallerConfig) (ResolvedCallerQuota, error) {
	result := ResolvedCallerQuota{Origins: map[string]QuotaOrigin{}}
	if err := result.overlay(c.Server.QuotaDefaults, "global_default", "global"); err != nil {
		return result, err
	}
	for _, p := range c.Projects {
		project := normalizeAccountID(p.ID)
		if project != normalizeAccountID(caller.Project) {
			continue
		}
		if err := result.overlay(p.QuotaDefaults, "project_default", project); err != nil {
			return result, err
		}
		for _, env := range p.Environments {
			id := normalizeAccountID(env.ID)
			if id == normalizeAccountID(caller.Environment) {
				if err := result.overlay(env.QuotaDefaults, "project_default", project+"/"+id); err != nil {
					return result, err
				}
				break
			}
		}
		break
	}
	q := caller.Quota
	if caller.Key.LifetimeTokens != 0 {
		if q.LifetimeTokens != 0 && q.LifetimeTokens != caller.Key.LifetimeTokens {
			return result, errors.New("conflicting quota and key lifetime_tokens")
		}
		q.LifetimeTokens = caller.Key.LifetimeTokens
	}
	if caller.Key.SoftPct != 0 {
		if q.KeySoftPct != 0 && q.KeySoftPct != caller.Key.SoftPct {
			return result, errors.New("conflicting quota and key soft thresholds")
		}
		q.KeySoftPct = caller.Key.SoftPct
	}
	if err := result.overlay(&q, "key", caller.ID); err != nil {
		return result, err
	}
	if !result.Quota.Unlimited {
		if !result.Quota.finite() {
			return result, errMissingCallerQuota
		}
		if result.Quota.SoftPct == 0 {
			result.Quota.SoftPct = 80
		}
		if result.Quota.KeySoftPct == 0 {
			result.Quota.KeySoftPct = 90
		}
	}
	return result, nil
}

func (c *Config) resolveCallerQuotas() (map[string]ResolvedCallerQuota, error) {
	check := func(q *QuotaConfig, scope string) error {
		if q == nil {
			return nil
		}
		if err := q.validate(); err != nil {
			return fmt.Errorf("%s quota_defaults: %w", scope, err)
		}
		if !q.finite() && !q.Unlimited && q.SoftPct == 0 && q.KeySoftPct == 0 {
			return fmt.Errorf("%s quota_defaults is empty", scope)
		}
		return nil
	}
	if err := check(c.Server.QuotaDefaults, "server"); err != nil {
		return nil, err
	}
	for _, p := range c.Projects {
		if err := check(p.QuotaDefaults, p.ID); err != nil {
			return nil, err
		}
		for _, e := range p.Environments {
			if err := check(e.QuotaDefaults, p.ID+"/"+e.ID); err != nil {
				return nil, err
			}
		}
	}
	effective := make(map[string]ResolvedCallerQuota, len(c.Callers))
	var missing []string
	for _, caller := range c.Callers {
		r, err := c.ResolveCallerQuota(caller)
		if errors.Is(err, errMissingCallerQuota) {
			missing = append(missing, caller.ID)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("caller %q: %w", caller.ID, err)
		}
		effective[caller.ID] = r
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("%w for callers %s: set quota or run routerctl config migrate --quota-defaults", errMissingCallerQuota, strings.Join(missing, ", "))
	}
	return effective, nil
}

func (r ResolvedCallerQuota) apply(c CallerConfig) CallerConfig {
	c.Quota = r.Quota
	c.Key.LifetimeTokens = r.Quota.LifetimeTokens
	c.Key.SoftPct = r.Quota.KeySoftPct
	return c
}
