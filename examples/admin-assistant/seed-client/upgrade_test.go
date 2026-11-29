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

func TestPreviewAssistantSettingsUpgrade(t *testing.T) {
	for _, extra := range []string{"", "backend: {mode: embedded}\n      max_tokens: 8192", "backend: {mode: embedded}\n      max_tokens: 4096", "max_tokens: 4096", "backend: {mode: external_service}", "requests_per_minute: 90"} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		raw := "server:\n  admin_reports:\n    assistant:\n      enabled: true\n      provider: openai\n      model: gpt-6-luna\n      api_key_env: OPENAI_API_KEY\n"
		if extra != "" {
			raw += "      " + extra + "\n"
		}
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := prepareAssistantSettings(path); err != nil {
				t.Fatal(err)
			}
			out, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			shipped := extra == "" || strings.Contains(extra, "max_tokens: 8192")
			if !shipped && string(out) != raw {
				t.Fatalf("changed override %q", extra)
			}
			if shipped && strings.Count(string(out), "max_tokens: 16384") != 1 {
				t.Fatal("missing or duplicate limit")
			}
		}
	}
}
