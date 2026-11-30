// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"fmt"
	"os"
	"slices"

	"gopkg.in/yaml.v3"
)

// Configure the shipped normal example's inline authorizer. A DB-backed policy,
// policy file, custom identity, or explicit write setting belongs to the operator.
func prepareDemoWrites(path string, enable bool) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	if len(doc.Content) != 1 {
		return fmt.Errorf("missing preview configuration")
	}
	server := field(doc.Content[0], "server")
	auth := field(server, "admin_auth")
	rbac := field(auth, "authorization")
	policy := field(rbac, "policy")
	users := field(field(auth, "basic"), "users")
	assistant := field(field(server, "admin_reports"), "assistant")
	if scalar(field(auth, "basic"), "enabled") != "true" || scalar(field(auth, "oidc"), "enabled") == "true" || scalar(rbac, "enabled") != "true" || (scalar(rbac, "source") != "" && scalar(rbac, "source") != "static") || scalar(rbac, "policy_file") != "" ||
		users == nil || len(users.Content) != 1 || policy == nil || policy.Kind != yaml.SequenceNode ||
		scalar(assistant, "enabled") != "true" {
		return nil
	}
	user := users.Content[0]
	if scalar(user, "username") != "admin" || scalar(user, "subject") != "basic:admin" || scalar(user, "domain") != "*" || scalar(user, "password_hash_env") != "ROUTER_ADMIN_PASSWORD_HASH" {
		return nil
	}
	var rules []string
	if err := policy.Decode(&rules); err != nil {
		return err
	}
	for _, rule := range []string{"p, basic:admin, *, admin:assistant, use", "p, basic:admin, *, admin:callers, list", "p, basic:admin, *, admin:quotas, read"} {
		if !slices.Contains(rules, rule) {
			return nil
		}
	}
	flag := field(assistant, "allow_console_writes")
	if enable {
		if flag != nil {
			return nil
		}
		for _, rule := range []string{"p, basic:admin, *, admin:callers, issue|update|rotate|revoke", "p, basic:admin, *, admin:quotas, write", "p, basic:admin, demo/prod, admin:config, read"} {
			if !slices.Contains(rules, rule) {
				policy.Content = append(policy.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: rule})
			}
		}
		assistant.Content = append(assistant.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "allow_console_writes"}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "true"})
	} else {
		if flag == nil || flag.Tag != "!!bool" || flag.Value != "true" {
			return nil
		}
		flag.Value = "false"
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0600)
}
