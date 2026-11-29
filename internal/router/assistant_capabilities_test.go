// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAssistantReadCapabilityAndStaleGrant(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	r := httptest.NewRequest("POST", "/", nil)
	sub := adminAuthSubject{subject: "basic:viewer", domain: "local/test", source: "basic"}
	grants := []string{"p, basic:viewer, local/test, admin:assistant, use", "p, basic:viewer, local/test, admin:reports, read"}
	securityGrant := "p, basic:viewer, local/test, admin:security_reports, read"
	manifest := func() (map[string]bool, string, string) {
		t.Helper()
		tools, offered, disabled := s.assistantReadCatalog(r, sub)
		raw, err := json.Marshal(tools)
		if err != nil {
			t.Fatal(err)
		}
		return offered, string(raw), assistantDisabledReadNote(context.WithValue(r.Context(), assistantDisabledReadsKey{}, disabled))
	}
	setSandboxTestGrants(t, s, grants)
	result, err := s.assistantReadTool(r, sub, "getAdminReportSummary", json.RawMessage(`{"since":"24h"}`))
	if err != nil {
		t.Fatal(err)
	}
	scope := result.(assistantReportSummary).Scope
	if scope["kind"] != "domain" || scope["project"] != "local" || scope["environment"] != "test" {
		t.Fatalf("summary scope: %v", scope)
	}
	for _, enabled := range []bool{false, true} {
		s.cfg.Server.AdminReports.Security.Enabled = enabled
		offered, descriptions, note := manifest()
		if !strings.Contains(descriptions, "filtered to its authorized domain before") {
			t.Fatal("missing domain scope in read discovery")
		}
		if !offered["generateSandboxedUi"] || !strings.Contains(descriptions, "getReportSummary") {
			t.Fatal("ordinary layout sources missing")
		}
		for _, hidden := range []string{"getSecurityEvents", "listAdminSecurityEvents", "getAdminSecurityOverview", "getAdminSecurityPostureReport", "listCallers"} {
			if strings.Contains(descriptions+note, hidden) {
				t.Fatalf("catalog disclosed %s", hidden)
			}
		}
		if note != "" {
			t.Fatal("configuration details leaked to viewer")
		}
	}
	setSandboxTestGrants(t, s, append(grants, "p, basic:viewer, *, admin:reports, read"))
	_, globalDefs, _ := manifest()
	if strings.Contains(globalDefs, "filtered to its authorized domain before") {
		t.Fatal("domain-only claim on global grant")
	}
	result, err = s.assistantReadTool(r, sub, "getAdminReportSummary", json.RawMessage(`{"since":"24h"}`))
	if err != nil || result.(assistantReportSummary).Scope["kind"] != "global" {
		t.Fatal("global summary scope", err)
	}
	setSandboxTestGrants(t, s, append(grants, securityGrant))
	offered, _, note := manifest()
	if !offered["getSecurityEvents"] || !offered["listAdminSecurityEvents"] || note != "" {
		t.Fatal("security reader missing an enabled read")
	}
	s.cfg.Server.AdminReports.Security.Enabled = false
	offered, descriptions, note := manifest()
	for _, name := range []string{"getSecurityEvents", "listAdminSecurityEvents"} {
		if offered[name] || strings.Contains(descriptions, name) || !strings.Contains(note, name) {
			t.Fatalf("wrong disabled status for %s", name)
		}
	}
	layout := visualTestArgs(`<section><div data-source="getSecurityEvents"/></section>`)
	rejectVisual := func(want error) {
		t.Helper()
		err := s.emitAuthorizedVisual(r, sub, layout, "stale", func(string, map[string]any) { t.Fatal("unauthorized activity emitted") })
		if !errors.Is(err, want) {
			t.Fatalf("stale layout error %v; want %v", err, want)
		}
	}
	rejectVisual(unavailableTool)
	s.cfg.Server.AdminReports.Security.Enabled = true
	offered, _, _ = manifest()
	if !offered["getSecurityEvents"] {
		t.Fatal("stale grant fixture incomplete")
	}
	setSandboxTestGrants(t, s, grants)
	rejectVisual(forbiddenTool)
	for _, name := range []string{"getSecurityEvents", "listAdminSecurityEvents"} {
		if _, status := s.sandboxSourceAccess(r, sub, name); status != 403 {
			t.Fatalf("stale fetch status %d", status)
		}
	}
	if _, err := s.assistantIncidentRead(r, sub, "getSecurityEvents", json.RawMessage("{}")); !errors.Is(err, forbiddenTool) {
		t.Fatal("stale dispatch accepted", err)
	}
	if _, err := s.assistantRegistryRead(r, sub, "listAdminSecurityEvents", json.RawMessage("{}")); !errors.Is(err, forbiddenTool) {
		t.Fatal("stale registry read accepted", err)
	}
}

func TestAssistantUsageScopeMatchesEffectiveReportGrant(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	r := httptest.NewRequest("POST", "/", nil)
	sub := adminAuthSubject{subject: "basic:viewer", domain: "local/test", source: "basic"}
	for _, domain := range []string{"local/test", "*"} {
		setSandboxTestGrants(t, s, []string{"p, basic:viewer, local/test, admin:assistant, use",
			"p, basic:viewer, " + domain + ", admin:reports, read"})
		tools, _, _ := s.assistantReadCatalog(r, sub)
		seen := 0
		for _, tool := range tools {
			fn := tool["function"].(map[string]any)
			switch fn["name"] {
			case "getUsageBreakdown", "chart_metrics", "getAdminReportSummary":
				seen++
				if strings.Contains(fn["description"].(string), "still domain-scoped") != (domain == "local/test") {
					t.Fatalf("wrong scope description for %v with grant %s", fn["name"], domain)
				}
			}
		}
		if seen != 3 {
			t.Fatalf("got %d report tools with grant %s", seen, domain)
		}
	}
}
