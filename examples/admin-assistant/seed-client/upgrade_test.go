// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestLegacyWriterKeepsOperatorQuotaAndScopedDefaults(t *testing.T) {
	for _, test := range []struct {
		name, scope, fields string
		exempt              bool
	}{
		{"old zero representation", "", "quota: {day: {requests: 0}, month: {tokens: 0}}", true},
		{"operator override", "", "quota: {day: {requests: 57}}", false},
		{"operator lifetime", "", "key: {lifetime_tokens: 932}", false},
		{"project policy", "projects: [{id: demo, quota_defaults: {day: {requests: 96}}}]", "", false},
		{"environment policy", "projects: [{id: demo, environments: [{id: prod, quota_defaults: {month: {tokens: 800}}}]}]", "", false},
		{"global policy", "server: {quota_defaults: {day: {tokens: 16}}}", "", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "export.yaml")
			raw := test.scope + "\ncallers:\n  - id: writer\n    project: demo\n    environment: prod\n    owner_user: demo-user\n    token_id: rtr_demo_writer\n    " + test.fields + "\n"
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if err := prepareLegacyDemoPolicies(path); err != nil {
				t.Fatal(err)
			}
			out, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var doc yaml.Node
			if err = yaml.Unmarshal(out, &doc); err != nil {
				t.Fatal(err)
			}
			writer := field(doc.Content[0], "callers").Content[0]
			if got := scalar(field(writer, "quota"), "unlimited") == "true"; got != test.exempt {
				t.Fatalf("explicit unlimited = %t", got)
			}
		})
	}
}

func TestConsoleWritesPreserveCustomPolicyAndReaderGrants(t *testing.T) {
	raw, err := os.ReadFile("../config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label, from, to string
		change          bool
	}{
		{"fixture", "unused", "unused", true},
		{"explicit opt out", "      provider: openai", "      allow_console_writes: false\n      provider: openai", false},
		{"custom caller policy", "admin:callers, list", "admin:callers, get", false},
		{"custom identity", "subject: basic:admin", "subject: basic:operator", false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			original := strings.Replace(string(raw), tc.from, tc.to, 1)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(path, []byte(original), 0600); err != nil {
				t.Fatal(err)
			}
			if err := prepareConsoleWrites(path); err != nil {
				t.Fatal(err)
			}
			modified, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !tc.change {
				if string(modified) != original {
					t.Fatal("operator configuration changed")
				}
				return
			}
			var cfg struct {
				Server struct {
					Auth struct{ Authorization struct{ Policy []string } } `yaml:"admin_auth"`
				}
			}
			if err = yaml.Unmarshal(modified, &cfg); err != nil {
				t.Fatal(err)
			}
			for _, rule := range cfg.Server.Auth.Authorization.Policy {
				if strings.Contains(rule, "basic:admin, *, admin:callers, list|update|revoke") || strings.Contains(rule, "basic:admin, *, admin:quotas, read|write") {
					continue
				}
				if !strings.Contains(original, rule) {
					t.Fatalf("unexpected grant: %s", rule)
				}
			}
			if err := prepareConsoleWrites(path); err != nil {
				t.Fatal(err)
			}
			again, err := os.ReadFile(path)
			if err != nil || string(modified) != string(again) {
				t.Fatal("repeated upgrade changed the config")
			}
		})
	}
}
