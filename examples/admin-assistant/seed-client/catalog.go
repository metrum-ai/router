// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"reflect"
	"slices"
)

// Merge only absent catalog providers and unchanged fixture defaults. Keep
// operator-defined providers, routing targets, identities and listeners intact.
func prepareCatalog(path, catalogPath, socket string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	catalog, err := os.ReadFile(catalogPath)
	if err != nil {
		return err
	}
	var providers map[string]any
	if err = yaml.Unmarshal(catalog, &providers); err != nil {
		return err
	}
	get := func(m map[string]any, k string) map[string]any { v, _ := m[k].(map[string]any); return v }
	original, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	configured := get(doc, "providers")
	if configured == nil {
		return fmt.Errorf("missing preview providers")
	}
	for k, v := range providers {
		if _, found := configured[k]; !found {
			configured[k] = v
		}
	}
	mock := get(get(get(configured, "mock"), "models"), "demo-large")
	if mock != nil && mock["model"] == "demo-large" && mock["reasoning"] == nil {
		mock["reasoning"] = map[string]any{"supported": true, "mode": "opt_in", "control": "effort_enum"}
	}
	group := get(get(doc, "models"), "analysis")
	targets := []any{map[string]any{"provider": "mock", "model": "demo-large"}, map[string]any{"provider": "mock-backup", "model": "demo-large"}}
	if reflect.DeepEqual(group, map[string]any{"strategy": "static", "targets": targets}) {
		group["strategy"] = "weighted"
		for i, w := range []int{3, 1} {
			targets[i].(map[string]any)["weight"] = w
		}
		group["targets"] = targets
	}
	if reflect.DeepEqual(doc["admin"], map[string]any{"enabled": false}) {
		doc["admin"] = map[string]any{"enabled": true, "unix_socket": map[string]any{"path": socket, "mode": "0600"}}
	}
	auth := get(get(doc, "server"), "admin_auth")
	// An entirely credential-empty machine plane skips publication of the
	// authorizer used by client access review. A disabled descriptor requires
	// no verifier and is excluded from authentication.
	if auth != nil && len(asList(auth["api_keys"])) == 0 && get(get(doc, "admin"), "unix_socket")["path"] == socket {
		auth["api_keys"] = []any{map[string]any{"key_id": "preview-disabled-store", "status": "disabled", "domain": "demo/prod", "permissions": []string{"config:read"}, "key_hash_env": "PREVIEW_DISABLED_UNUSED_HASH"}}
	}
	authorization := get(auth, "authorization")
	rules, _ := authorization["policy"].([]any)
	for _, u := range asList(get(auth, "basic")["users"]) {
		user, _ := u.(map[string]any)
		if user["username"] == "admin" && user["subject"] == "basic:admin" && user["domain"] == "*" && user["password_hash_env"] == "ROUTER_ADMIN_PASSWORD_HASH" && slices.Contains(rules, any("p, basic:admin, *, admin:policy, read")) {
			for _, object := range []string{"catalog", "config", "providers", "projects"} {
				line := "p, basic:admin, *, admin:" + object + ", read"
				if !slices.Contains(rules, any(line)) {
					rules = append(rules, line)
				}
			}
			authorization["policy"] = rules
			break
		}
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return err
	}
	if string(out) == string(original) {
		return nil
	}
	return os.WriteFile(path, out, 0600)
}
func asList(v any) []any { items, _ := v.([]any); return items }
