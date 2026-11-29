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

// prepareAssistantSettings updates only the unmodified normal example stanza.
func prepareAssistantSettings(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if len(doc.Content) != 1 {
		return nil
	}
	node := doc.Content[0]
	for _, key := range []string{"server", "admin_reports", "assistant"} {
		node = field(node, key)
		if node == nil {
			return nil
		}
	}
	var settings map[string]any
	if err := node.Decode(&settings); err != nil {
		return err
	}
	if settings["enabled"] != true || settings["provider"] != "openai" || settings["model"] != "gpt-6-luna" || settings["api_key_env"] != "OPENAI_API_KEY" {
		return nil
	}
	// Accept only the two shipped example stanzas. Any operator-specific
	// backend, budget or other assistant setting keeps the entire stanza intact.
	switch len(settings) {
	case 4:
		node.Content = append(node.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "max_tokens"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: "16384"})
	case 6:
		backend := field(node, "backend")
		limit := field(node, "max_tokens")
		if backend == nil || len(backend.Content) != 2 || scalar(backend, "mode") != "embedded" || limit == nil || limit.Value != "8192" {
			return nil
		}
		limit.Value = "16384"
	default:
		return nil
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0600)
}
