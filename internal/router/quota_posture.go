// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import "sort"

// UnlimitedCaller contains public key metadata only. It is derived on read so
// doctor submissions cannot introduce stale or cross-domain identities.
type UnlimitedCaller struct {
	ID          string `json:"id"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Source      string `json:"source"`
	Scope       string `json:"scope"`
}

func (c *Config) ExplicitlyUnlimitedCallers() ([]UnlimitedCaller, error) {
	var rows []UnlimitedCaller
	for _, caller := range c.Callers {
		effective, err := c.ResolveCallerQuota(caller)
		if err != nil {
			return nil, err
		}
		if effective.Quota.Unlimited {
			rows = append(rows, UnlimitedCaller{ID: caller.ID, Project: caller.Project, Environment: caller.Environment, Source: effective.Source, Scope: effective.Scope})
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })
	return rows, nil
}
