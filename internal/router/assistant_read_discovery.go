// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"maps"
	"net/http"
	"slices"
)

const (
	assistantDiscoverReads = "discover_reads"
	assistantCallRead      = "call_read"
)

// Only explicitly classified registry reads move behind discovery. Canonical
// summaries, charts, provider/model/group and key inventories stay direct.
func assistantReadCategory(name string) string {
	switch name {
	case "usageByCaller", "usageByKey", "modelGroupsByUser", "providerModelMix", "requestedModels", "errorsFallbacks", "latencyThroughput":
		return "usage"
	case "getAdminReportSavings", "getCFOReport", "savingsByGroup", "savingsByKey", "savingsByProject", "savingsByProviderModel", "savingsByUser":
		return "costs"
	case "getAdminMetrics", "getAdminMigrationStatus", "getAdminReportVersion", "getAdminRetentionStatus":
		return "operations"
	case "getAdminSecurityOverview", "getAdminSecurityPostureReport", "getAdminKey":
		return "security"
	case "getAdminProviderCatalogStatus", "getConfigGroupShadow", "listConfigGroupHistory":
		return "configuration"
	case "getPolicySet", "diffPolicySet", "validatePolicySet", "simulatePolicySet", "getPolicyRule", "getPolicyRoleMembership", "listPolicyRoleMemberships", "listPolicyRules":
		return "policy"
	case "getProject", "listProjectEnvironmentMemberships", "listProjectMemberships":
		return "projects"
	}
	return ""
}

type assistantReadDiscovery struct {
	// This intersection can shrink when grants change but never grows during a turn.
	eligible map[string]string
	shown    map[string]bool
}

func compactAssistantReads(tools []map[string]any, available map[string]bool) ([]map[string]any, assistantReadDiscovery) {
	categories := map[string]bool{}
	d := assistantReadDiscovery{eligible: map[string]string{}, shown: map[string]bool{}}
	direct := make([]map[string]any, 0, len(tools))
	for _, tool := range tools {
		name := tool["function"].(map[string]any)["name"].(string)
		category := assistantReadCategory(name)
		if category == "" || !assistantRegistryReadOperation(name) {
			direct = append(direct, tool)
			continue
		}
		categories[category] = true
		d.eligible[name] = category
		delete(available, name)
	}
	if len(categories) == 0 {
		return tools, d
	}
	tool := func(name, description string, properties map[string]any, required ...string) map[string]any {
		available[name] = true
		return map[string]any{"type": "function", "function": map[string]any{
			"name": name, "description": description, "parameters": map[string]any{
				"type": "object", "properties": properties, "required": required, "additionalProperties": false,
			},
		}}
	}
	return append(direct,
		tool(assistantDiscoverReads, "Discover additional authorized registry reads in one category. Returns operation names, descriptions and exact argument schemas for call_read.", map[string]any{
			"category": map[string]any{"type": "string", "enum": slices.Sorted(maps.Keys(categories))},
		}, "category"),
		tool(assistantCallRead, "Run a read returned by discover_reads this turn. Pass its exact operation name and arguments. The result and chart reference belong to the underlying read.", map[string]any{
			"operation": map[string]any{"type": "string"}, "arguments": map[string]any{"type": "object", "additionalProperties": true},
		}, "operation", "arguments")), d
}

func (d assistantReadDiscovery) discover(s *Service, r *http.Request, sub adminAuthSubject, raw json.RawMessage) (any, error) {
	fields, err := visualObject(raw)
	var category string
	if err != nil || len(fields) != 1 || len(raw) > 128 || json.Unmarshal(fields["category"], &category) != nil {
		return nil, invalidToolArgs
	}
	var found []map[string]any
	for _, tool := range s.assistantRegistryReadDefinitions(r, sub) {
		fn := tool["function"].(map[string]any)
		name := fn["name"].(string)
		if initial, ok := d.eligible[name]; ok && initial == category && !s.assistantSourceDisabled(name) {
			entry := maps.Clone(fn)
			if _, status := s.sandboxSourceAccess(r, sub, name); status == http.StatusOK {
				entry["layout_source"] = true
			}
			found = append(found, entry)
			d.shown[name] = true
		}
	}
	if len(found) == 0 {
		return nil, unavailableTool
	}
	return map[string]any{"reads": found}, nil
}

func (d assistantReadDiscovery) resolve(raw json.RawMessage) (string, json.RawMessage, error) {
	fields, err := visualObject(raw)
	var name string
	if err != nil || len(raw) > 1024 || len(fields) != 2 || json.Unmarshal(fields["operation"], &name) != nil {
		return "", nil, invalidToolArgs
	}
	if !d.shown[name] {
		return "", nil, unavailableTool
	}
	args := fields["arguments"]
	if _, _, err := assistantReadProjections[name].arguments(args); err != nil {
		return "", nil, invalidToolArgs
	}
	return name, args, nil
}
