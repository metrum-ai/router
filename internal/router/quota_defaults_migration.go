// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// QuotaUsageDay holds the largest request and token totals for any one caller
// on one completed UTC date. The two maxima can belong to different callers.
type QuotaUsageDay struct {
	Day      string `json:"day"`
	Requests int64  `json:"requests"`
	Tokens   int64  `json:"tokens"`
}

type QuotaMigrationRequest struct {
	Defaults        *QuotaConfig    `json:"defaults,omitempty"`
	Usage           []QuotaUsageDay `json:"usage,omitempty"`
	HeadroomPercent int64           `json:"headroom_percent,omitempty"`
}

type QuotaMigrationPlan struct {
	Defaults        QuotaConfig   `json:"defaults"`
	Description     string        `json:"description"`
	Changed         bool          `json:"changed"`
	SampleDays      int           `json:"sample_days,omitempty"`
	P99             *BudgetConfig `json:"p99,omitempty"`
	HeadroomPercent int64         `json:"headroom_percent,omitempty"`
}

func (r QuotaMigrationRequest) proposal(now time.Time) (QuotaMigrationPlan, error) {
	var plan QuotaMigrationPlan
	if r.Defaults != nil {
		if len(r.Usage) != 0 || r.HeadroomPercent != 0 {
			return plan, errors.New("choose explicit limits or usage history")
		}
		q := *r.Defaults
		if err := q.validate(); err != nil {
			return plan, err
		}
		if !q.Unlimited && !q.finite() {
			return plan, errors.New("provide at least one positive limit or explicitly select unlimited")
		}
		plan.Defaults = q
		return plan, nil
	}
	if len(r.Usage) < 7 || len(r.Usage) > 366 {
		return plan, errors.New("recommendation requires 7 to 366 distinct completed UTC usage days; otherwise provide explicit limits")
	}
	headroom := r.HeadroomPercent
	if headroom == 0 {
		headroom = 125
	}
	if headroom < 100 || headroom > 1000 {
		return plan, errors.New("headroom_percent must be between 100 and 1000")
	}
	requests, tokens := make([]int64, 0, len(r.Usage)), make([]int64, 0, len(r.Usage))
	seen := map[string]bool{}
	today := now.UTC().Format(time.DateOnly)
	for _, row := range r.Usage {
		if _, err := time.Parse(time.DateOnly, row.Day); err != nil || row.Day >= today || seen[row.Day] || row.Requests <= 0 || row.Tokens < 0 {
			return plan, errors.New("usage requires unique completed UTC dates and nonnegative counts with observed requests")
		}
		seen[row.Day] = true
		requests = append(requests, row.Requests)
		tokens = append(tokens, row.Tokens)
	}
	slices.Sort(requests)
	slices.Sort(tokens)
	rank := (99*len(requests)+99)/100 - 1
	p99 := BudgetConfig{Requests: requests[rank], Tokens: tokens[rank]}
	if max(p99.Requests, p99.Tokens) > (math.MaxInt64-99)/headroom {
		return plan, errors.New("quota recommendation exceeds supported range")
	}
	plan.P99 = &p99
	plan.SampleDays = len(requests)
	plan.HeadroomPercent = headroom
	plan.Defaults.Day = BudgetConfig{Requests: (p99.Requests*headroom + 99) / 100, Tokens: (p99.Tokens*headroom + 99) / 100}
	return plan, nil
}

func quotaMappingValue(node *yaml.Node, key string) (*yaml.Node, error) {
	if node.Anchor != "" {
		return nil, errors.New("expand anchored root or server mappings before migration")
	}
	if node.Kind != yaml.MappingNode {
		return nil, errors.New("expected a configuration mapping")
	}
	var found *yaml.Node
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Tag == "!!merge" {
			return nil, errors.New("expand merged root or server mappings before migration")
		}
		if node.Content[i].Value == key {
			if found != nil {
				return nil, errors.New("duplicate migration key")
			}
			found = node.Content[i+1]
		}
	}
	return found, nil
}

// PlanQuotaDefaultsMigration preserves all unrelated YAML nodes and never
// replaces an already configured policy with a different recommendation.
func PlanQuotaDefaultsMigration(raw []byte, req QuotaMigrationRequest, now time.Time) (QuotaMigrationPlan, []byte, error) {
	plan, err := req.proposal(now)
	if err != nil {
		return plan, nil, err
	}
	if plan.Defaults.Unlimited {
		plan.Description = "Unlimited (explicit), global_default/global"
	} else {
		q := plan.Defaults
		parts := []string{}
		if q.Day.Requests == 0 {
			parts = append(parts, "No daily request limit")
		}
		for _, limit := range []struct {
			name  string
			value int64
		}{{"requests/day", q.Day.Requests}, {"tokens/day", q.Day.Tokens}, {"requests/month", q.Month.Requests}, {"tokens/month", q.Month.Tokens}, {"lifetime tokens", q.LifetimeTokens}} {
			if limit.value > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", limit.value, limit.name))
			}
		}
		plan.Description = strings.Join(parts, ", ") + " (global_default/global)"
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	var doc, extra yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(&extra) != io.EOF {
		return plan, nil, errors.New("expected one configuration document")
	}
	root := doc.Content[0]
	server, err := quotaMappingValue(root, "server")
	if err != nil {
		return plan, nil, err
	}
	if server == nil {
		server = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "server"}, server)
	}
	current, err := quotaMappingValue(server, "quota_defaults")
	if err != nil {
		return plan, nil, err
	}
	if current != nil {
		var existing QuotaConfig
		if err := current.Decode(&existing); err != nil || existing != plan.Defaults {
			return plan, nil, errors.New("existing quota defaults differ from this proposal")
		}
	} else {
		value := new(yaml.Node)
		if err := value.Encode(plan.Defaults); err != nil {
			return plan, nil, err
		}
		server.Content = append(server.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "quota_defaults"}, value)
		raw, err = yaml.Marshal(&doc)
		if err != nil {
			return plan, nil, err
		}
		plan.Changed = true
	}
	var cfg Config
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return plan, nil, errors.New("invalid staged configuration")
	}
	if err := applyV5AdminConfig(raw, &cfg); err != nil {
		return plan, nil, errors.New("invalid staged admin configuration")
	}
	if _, deprecated, err := discardDeprecatedServerLicenseYAML(raw); err != nil || deprecated || validateRemovedScriptConfig(raw) != nil || validateRemovedCallerTokenSHA256(raw) != nil {
		return plan, nil, errors.New("staged configuration contains a removed setting")
	}
	cfg.setDefaults()
	if err := cfg.ValidateForImport(); err != nil {
		return plan, nil, errors.New("staged configuration fails canonical validation")
	}
	return plan, raw, nil
}

func RequireFileQuotaMigration(raw []byte) error {
	var cfg struct {
		Server struct {
			ConfigSource ConfigSourceConfig `yaml:"config_source"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return errors.New("invalid configuration file")
	}
	if mode := strings.ToLower(strings.TrimSpace(cfg.Server.ConfigSource.Mode)); mode != "" && mode != "yaml" {
		return fmt.Errorf("offline migration requires a YAML-owned config; use the admin operation for database mode")
	}
	return nil
}
