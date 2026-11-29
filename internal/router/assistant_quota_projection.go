// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import "encoding/json"

// The legacy handler returns the declaration. A resolver-backed handler also
// returns effective_quota, including independent origins for inherited limits.
func assistantCallerQuotaRows(id string, data []byte) ([]byte, error) {
	type origin struct{ Source, Scope string }
	type quota struct {
		Day, Month     BudgetConfig
		LifetimeTokens int64 `json:"lifetime_tokens"`
		SoftPct        int64 `json:"soft_pct"`
		KeySoftPct     int64 `json:"key_soft_pct"`
		Unlimited      bool
	}
	var doc struct {
		ID        string `json:"caller_id"`
		Quota     *quota
		Effective *struct {
			Quota         *quota
			Origins       map[string]origin
			Source, Scope string
		} `json:"effective_quota"`
	}
	if json.Unmarshal(data, &doc) != nil || id == "" || doc.ID != id || doc.Quota == nil {
		return nil, errAssistantModel
	}
	q := doc.Quota
	policy := "declared"
	if effective := doc.Effective; effective != nil {
		if effective.Quota == nil || *effective.Quota != *doc.Quota {
			return nil, errAssistantModel
		}
		policy = "effective"
	}
	rows := []map[string]any{}
	for _, bound := range []struct {
		dimension string
		value     int64
	}{
		{"day.requests", q.Day.Requests}, {"month.requests", q.Month.Requests},
		{"day.tokens", q.Day.Tokens}, {"month.tokens", q.Month.Tokens},
		{"lifetime_tokens", q.LifetimeTokens}, {"soft_pct", q.SoftPct}, {"key_soft_pct", q.KeySoftPct},
	} {
		if bound.value == 0 {
			continue
		}
		row := map[string]any{"id": id, "policy": policy, "dimension": bound.dimension, "value": bound.value}
		if effective := doc.Effective; effective != nil {
			o := effective.Origins[bound.dimension]
			if o.Source == "" || o.Scope == "" {
				return nil, errAssistantModel
			}
			row["source"], row["scope"] = o.Source, o.Scope
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		row := map[string]any{"id": id, "policy": policy}
		if e := doc.Effective; e != nil && q.Unlimited {
			row["unlimited"], row["source"], row["scope"] = true, e.Source, e.Scope
		}
		rows = append(rows, row)
	}
	return json.Marshal(map[string]any{"rows": rows})
}
