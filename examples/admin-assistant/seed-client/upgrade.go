// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/metrum-ai/router/internal/router"
	"gopkg.in/yaml.v3"
)

// The fixture supervisor knows only its own prod SQLite database. A bootstrap
// pointing somewhere else belongs to the operator and follows normal startup.
func needsQuotaUpgrade() (bool, error) {
	raw, err := os.ReadFile("bootstrap.yaml")
	if err != nil {
		return false, err
	}
	var bootstrap struct {
		Server struct {
			DataDir string `yaml:"data_dir"`
		} `yaml:"server"`
	}
	if err := yaml.Unmarshal(raw, &bootstrap); err != nil {
		return false, err
	}
	if bootstrap.Server.DataDir != "" && filepath.Clean(bootstrap.Server.DataDir) != "." {
		return false, nil
	}
	cfg, err := router.LoadConfig("bootstrap.yaml")
	if err != nil {
		return false, err
	}
	db := cfg.Server.ConfigSource
	if db.DSNEnv != "" || db.Mode != "database" || db.Driver != "sqlite" || db.RuntimeScope != "prod" || filepath.Clean(db.Path) != "config.sqlite" {
		return false, nil
	}
	info, err := os.Lstat("config.sqlite")
	if err != nil || !info.Mode().IsRegular() {
		return false, fmt.Errorf("expected a local regular preview database")
	}
	_, err = router.LoadConfigForServe("bootstrap.yaml")
	if err == nil {
		return false, nil
	}
	if strings.Contains(err.Error(), "no finite or explicitly unlimited quota for callers ") &&
		strings.Contains(err.Error(), "routerctl config migrate --quota-defaults") {
		return true, nil
	}
	return false, err
}

func field(n *yaml.Node, key string) *yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func scalar(n *yaml.Node, key string) string {
	if value := field(n, key); value != nil {
		return value.Value
	}
	return ""
}

// Older caller mutations serialized absent limits as nested zero fields.
func nonzero(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	switch n.Kind {
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			if nonzero(n.Content[i]) {
				return true
			}
		}
		return false
	case yaml.ScalarNode:
		return n.Value != "0" && n.Value != "false" && n.Value != "" && n.Tag != "!!null"
	default:
		return true
	}
}

// Legacy fixtures did not have project/environment quota defaults. Grant
// explicit unlimited only to the two recognized demo keys, never to all keys
// in an existing operator-edited environment.
func prepareLegacyDemoPolicies(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) != 1 {
		return fmt.Errorf("invalid preview canonical export")
	}
	root := doc.Content[0]
	callers := field(root, "callers")
	if callers == nil || callers.Kind != yaml.SequenceNode {
		return fmt.Errorf("missing preview callers")
	}
	for _, c := range callers.Content {
		writer := scalar(c, "id") == "writer" && scalar(c, "owner_user") == "demo-user" &&
			scalar(c, "token_id") == "rtr_demo_writer" && scalar(c, "environment") == "prod"
		decoy := scalar(c, "id") == "alex-demo-staging" && scalar(c, "owner_user") == "alex" &&
			scalar(c, "environment") == "staging" && scalar(field(c, "honeytoken"), "label") == "synthetic-decoy"
		if scalar(c, "project") != "demo" || (!writer && !decoy) {
			continue
		}
		if nonzero(field(c, "quota")) {
			continue
		}
		key := field(c, "key")
		if nonzero(field(key, "lifetime_tokens")) || nonzero(field(key, "soft_pct")) {
			continue
		}
		projects := field(root, "projects")
		inherits := field(field(root, "server"), "quota_defaults") != nil
		if projects != nil {
			for _, p := range projects.Content {
				if scalar(p, "id") != "demo" {
					continue
				}
				inherits = inherits || field(p, "quota_defaults") != nil
				if envs := field(p, "environments"); envs != nil {
					for _, e := range envs.Content {
						if scalar(e, "id") == scalar(c, "environment") {
							inherits = inherits || field(e, "quota_defaults") != nil
						}
					}
				}
			}
		}
		if inherits {
			continue
		}
		var policy yaml.Node
		if err := policy.Encode(map[string]bool{"unlimited": true}); err != nil {
			return err
		}
		if existing := field(c, "quota"); existing != nil {
			*existing = policy
		} else {
			c.Content = append(c.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "quota"}, &policy)
		}
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0600)
}

// Only migrate the original demo admin and its reviewed read grants. An explicit
// write setting or an operator's replacement of the demo policy takes precedence.
func prepareConsoleWrites(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(raw, &doc); err != nil || len(doc.Content) != 1 {
		return fmt.Errorf("invalid preview configuration")
	}
	server := field(doc.Content[0], "server")
	assistant := field(field(server, "admin_reports"), "assistant")
	if scalar(assistant, "enabled") != "true" || field(assistant, "allow_console_writes") != nil {
		return nil
	}
	auth := field(server, "admin_auth")
	basic := field(auth, "basic")
	users := field(basic, "users")
	if users == nil || scalar(basic, "enabled") != "true" {
		return nil
	}
	found := false
	for _, u := range users.Content {
		if scalar(u, "username") == "admin" && scalar(u, "subject") == "basic:admin" && scalar(u, "domain") == "*" && scalar(u, "password_hash_env") == "ROUTER_ADMIN_PASSWORD_HASH" {
			found = true
		}
	}
	policy := field(field(auth, "authorization"), "policy")
	if !found || policy == nil || policy.Kind != yaml.SequenceNode {
		return nil
	}
	edits := map[string]string{"p, basic:admin, *, admin:callers, list": "p, basic:admin, *, admin:callers, list|update|revoke", "p, basic:admin, *, admin:quotas, read": "p, basic:admin, *, admin:quotas, read|write"}
	nodes := map[string]*yaml.Node{}
	for _, r := range policy.Content {
		nodes[r.Value] = r
	}
	if nodes["p, basic:admin, *, admin:assistant, use"] == nil {
		return nil
	}
	for old := range edits {
		if nodes[old] == nil {
			return nil
		}
	}
	for old, next := range edits {
		nodes[old].Value = next
	}
	assistant.Content = append(assistant.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "allow_console_writes"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0600)
}
