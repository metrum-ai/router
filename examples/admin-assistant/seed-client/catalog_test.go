// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCatalogInventoryMatchesRepository(t *testing.T) {
	load := func(path string) map[string]map[string]any {
		t.Helper()
		r, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]map[string]any
		if err = yaml.Unmarshal(r, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	raw, err := os.ReadFile("../../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct{ Providers map[string]map[string]any }
	if err = yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	catalog := load("../catalog.yaml")
	if len(catalog) != len(cfg.Providers) {
		t.Fatal("upstream provider count differs")
	}
	for id, provider := range catalog {
		original := cfg.Providers[id]
		if len(provider) != 3 || provider["dialect"] != original["dialect"] || provider["base_url"] != original["base_url"] {
			t.Fatalf("provider metadata differs for %s", id)
		}
		models := provider["models"].(map[string]any)
		expected := original["models"].(map[string]any)
		if len(models) != len(expected) {
			t.Fatalf("upstream model count differs for %s", id)
		}
		for key, model := range models {
			src, ok := expected[key].(map[string]any)
			if !ok {
				t.Fatalf("unknown model %s/%s", id, key)
			}
			metadata := map[string]any{}
			for _, field := range []string{"model", "reasoning", "input_price_per_million_usd", "output_price_per_million_usd", "context_tokens", "max_output_tokens", "input_modalities", "output_modalities", "tier", "cached_input_price_per_million_usd", "pricing_source", "pricing_updated_at"} {
				if val, exists := src[field]; exists {
					metadata[field] = val
				}
			}
			actualJSON, _ := json.Marshal(model)
			expectedJSON, _ := json.Marshal(metadata)
			if !bytes.Equal(actualJSON, expectedJSON) {
				t.Fatalf("catalog model metadata differs for %s/%s", id, key)
			}
		}
	}
}

func TestCatalogUpgradePreservesOperatorConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "stage.yaml")
	const original = `admin: {enabled: true, unix_socket: {path: /operator/admin.sock, mode: "0600"}}
providers: {openai: {models: {operator-model: {model: custom}}}}
models: {analysis: {strategy: static, targets: [{provider: openai, model: custom}]}}
server: {admin_auth: {basic: {enabled: false}, authorization: {enabled: false}}}
`
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := prepareCatalog(path, "../catalog.yaml", "/preview/admin.sock"); err != nil {
		t.Fatal(err)
	}
	actual, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var before, after map[string]any
	yaml.Unmarshal([]byte(original), &before)
	yaml.Unmarshal(actual, &after)
	for _, k := range []string{"admin", "server", "models"} {
		if !reflect.DeepEqual(before[k], after[k]) {
			t.Fatal("overwrote operator", k)
		}
	}
	if !reflect.DeepEqual(before["providers"].(map[string]any)["openai"], after["providers"].(map[string]any)["openai"]) {
		t.Fatal("replaced operator provider")
	}
	if err = prepareCatalog(path, "../catalog.yaml", "/preview/admin.sock"); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(path)
	if err != nil || string(actual) != string(again) {
		t.Fatal("second catalog upgrade changed config")
	}
}
