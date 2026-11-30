// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"net/http"
	"slices"
	"strings"
)

const assistantFollowupInstruction = "When a follow-up asks for another operational fact, measurement or verification, use a read offered on this turn under the current grants, even if a previous tool result contains the value. Carry forward the requested scope, filters and time period, including exact interval boundaries when available. Prior tool results and saved history supply context, not current authorization. If the read is unavailable or denied, explain the limitation without supplying a cached value. For a recap, explanation or reformatting of an answer already visible in the conversation, work from that answer."

const assistantAccessInstruction = "The offered reads and listed layout sources are exhaustive for this session. If the requested data has no available source, explain that this session cannot access it. State a permission denial only when the router reports forbidden, or a configuration reason when the router identifies a disabled read. Do not attempt another read, layout, or scope for unavailable data. " + assistantFollowupInstruction

func (s *Service) assistantSourceDisabled(name string) bool {
	if s.cfg != nil && s.cfg.Server.AdminReports.Security.Enabled {
		return false
	}
	object, action, known := sandboxPermission(name)
	return known && object == authzObjectSecurityReports && action == authzActionRead
}

func (s *Service) assistantLayoutSources(r *http.Request, sub adminAuthSubject, available map[string]bool) []string {
	names := []string{"getMetricSeries", "getReportSummary", "listRequests", "getRequest", "getSecurityEvents"}
	for name := range available {
		if _, _, ok := sandboxPermission(name); ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var granted []string
	for _, name := range slices.Compact(names) {
		if _, status := s.sandboxSourceAccess(r, sub, name); status == http.StatusOK {
			granted = append(granted, name)
		}
	}
	return granted
}

// Only definitions already admitted by the per-subject tool catalog reach this
// partition. Disabled reads are described to the model but never registered.
type assistantDisabledRead struct {
	Name        string
	Description string
}
type assistantDisabledReadsKey struct{}

func (s *Service) assistantEnabledReads(granted []map[string]any) (enabled []map[string]any, disabled []assistantDisabledRead) {
	for _, def := range granted {
		fn := def["function"].(map[string]any)
		name := fn["name"].(string)
		if s.assistantSourceDisabled(name) {
			disabled = append(disabled, assistantDisabledRead{name, fn["description"].(string)})
		} else {
			enabled = append(enabled, def)
		}
	}
	return
}

func assistantDisabledReadNote(ctx context.Context) string {
	disabled, _ := ctx.Value(assistantDisabledReadsKey{}).([]assistantDisabledRead)
	if len(disabled) == 0 {
		return ""
	}
	var text strings.Builder
	text.WriteString("\n\nThese session-authorized reads are disabled by configuration:")
	for _, read := range disabled {
		text.WriteString("\n" + read.Name + " — " + read.Description)
	}
	return text.String()
}

func (s *Service) assistantReadCatalog(r *http.Request, sub adminAuthSubject) ([]map[string]any, map[string]bool, []assistantDisabledRead) {
	if sub.subject == "" || sub.domain == "" {
		return nil, nil, nil
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return nil, nil, nil
	}
	tools := []map[string]any{}
	if _, _, denied := s.reportsAuthorize(r, sub, authzObjectAdminReports, "read", false); !denied {
		tools = append(assistantReadToolDefinitions(), assistantUsageDefinition())
	}
	if s.assistantQuotaPivotGrants(r, sub) {
		tools = append(tools, assistantQuotaPivotDefinition())
	}
	registryReads := s.assistantRegistryReadDefinitions(r, sub)
	canonical := map[string]bool{}
	for _, def := range registryReads {
		canonical[def["function"].(map[string]any)["name"].(string)] = true
	}
	for _, def := range assistantIncidentDefinitions() {
		name := def["function"].(map[string]any)["name"].(string)
		// Keep the legacy sandbox endpoints and their role-specific fallback, but
		// show one request lookup and one request inventory when their canonical
		// registry operations are available to this subject.
		if (name == "getRequest" && canonical["getAdminReportRequest"]) || (name == "listRequests" && canonical["listAdminReportRequests"]) {
			continue
		}
		object, action, supported := sandboxPermission(name)
		if supported && s.assistantReportGrant(r, sub, object, action) {
			tools = append(tools, def)
		}
	}
	if registry, err := AdminV1DefaultRegistry(); err == nil {
		for _, definition := range assistantKeyDefinitions() {
			fn := definition["function"].(map[string]any)
			op, ok := registry.Lookup(fn["name"].(string))
			if !ok {
				continue
			}
			_, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, op.Domain == AdminDomainGlobal)
			if !denied {
				tools = append(tools, definition)
			}
		}
	}
	available := make(map[string]bool, len(tools))
	for _, tool := range tools {
		available[tool["function"].(map[string]any)["name"].(string)] = true
	}
	for _, tool := range registryReads {
		name := tool["function"].(map[string]any)["name"].(string)
		if !available[name] {
			tools = append(tools, tool)
			available[name] = true
		}
	}
	tools, disabled := s.assistantEnabledReads(tools)
	for _, read := range disabled {
		delete(available, read.Name)
	}
	if available["chart_metrics"] {
		sources := s.assistantLayoutSources(r, sub, available)
		if len(sources) > 0 {
			tools = append(tools, assistantVisualDefinition(sources...))
			available["generateSandboxedUi"] = true
		}
	}
	if len(tools) > 0 {
		tools = append(tools, assistantChartDefinition())
		available["render_chart"] = true
	}
	return tools, available, disabled
}
