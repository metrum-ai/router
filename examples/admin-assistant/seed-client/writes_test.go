// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDemoWriteGrants(t *testing.T) {
	raw, err := os.ReadFile("../config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	test := func(t *testing.T, input []byte) []byte {
		t.Helper()
		p := filepath.Join(t.TempDir(), "active.yaml")
		if err := os.WriteFile(p, input, 0600); err != nil {
			t.Fatal(err)
		}
		if err := prepareDemoWrites(p, true); err != nil {
			t.Fatal(err)
		}
		out, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	rules := func(data []byte) []string {
		var doc yaml.Node
		if err := yaml.Unmarshal(data, &doc); err != nil {
			t.Fatal(err)
		}
		p := field(field(field(field(doc.Content[0], "server"), "admin_auth"), "authorization"), "policy")
		var rules []string
		if err := p.Decode(&rules); err != nil {
			t.Fatal(err)
		}
		return rules
	}
	before := rules(raw)
	out := test(t, raw)
	want := append(before, "p, basic:admin, *, admin:callers, issue|update|rotate|revoke", "p, basic:admin, *, admin:quotas, write", "p, basic:admin, demo/prod, admin:config, read")
	if !slices.Equal(rules(out), want) || !bytes.Contains(out, []byte("allow_console_writes: true")) {
		t.Fatal("unexpected rules or assistant setting")
	}
	if !bytes.Equal(out, test(t, out)) {
		t.Fatal("second preparation changed config")
	}
	for _, tc := range []struct{ old, new string }{
		{"      provider: openai", "      allow_console_writes: false\n      provider: openai"},
		{"subject: basic:admin", "subject: basic:operator"},
		{"admin:callers, list", "admin:callers, get"},
		{"    authorization:", "    oidc: {enabled: true}\n    authorization:"},
		{"      policy:", "      source: db\n      policy:"},
	} {
		changed := []byte(strings.Replace(string(raw), tc.old, tc.new, 1))
		if bytes.Equal(raw, changed) || !bytes.Equal(changed, test(t, changed)) {
			t.Fatalf("overwrote customization for %s", tc.old)
		}
	}
}
