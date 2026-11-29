// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func setSandboxTestGrants(t *testing.T, s *Service, policy []string) {
	t.Helper()
	auth, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: policy}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(auth)
	s.machineGeneration.Store(&adminMachineGeneration{authorizer: auth})
}

func TestAssistantRegistryReadInventory(t *testing.T) {
	reg, err := sandboxRegistry()
	if err != nil {
		t.Fatal(err)
	}
	params := regexp.MustCompile(`\{([^{}]+)\}`)
	for _, op := range reg.Operations() {
		proj, generic := assistantReadProjections[op.ID]
		typed := assistantKeyOperation(op.ID) || op.ID == "getAdminReportSummary"
		if reviewed := assistantOperationPolicies[op.ID].Class == assistantRead; reviewed != (generic || typed) || generic && typed {
			t.Errorf("%s: reviewed=%v generic=%v typed=%v", op.ID, reviewed, generic, typed)
		}
		if !generic {
			continue
		}
		if !assistantReviewedGET(op) || len(proj.Fields) == 0 {
			t.Fatal(op.ID)
		}
		ids := map[string]string{}
		for _, match := range params.FindAllStringSubmatch(op.Path, -1) {
			ids[match[1]] = "sample"
		}
		if op.ID == "diffPolicySet" {
			ids["against"] = "previous"
		}
		raw, _ := json.Marshal(ids)
		if _, err := visualSourceArgs(op.ID, string(raw)); err != nil {
			t.Errorf("%s rejected registry parameters: %v", op.ID, err)
		}
		ids["url"] = "/admin/v1/elsewhere"
		raw, _ = json.Marshal(ids)
		if _, err := visualSourceArgs(op.ID, string(raw)); err == nil {
			t.Errorf("%s allowed url", op.ID)
		}
	}
	for name, policy := range assistantOperationPolicies {
		if policy.Class == assistantRead && !assistantRegistryReadOperation(name) && !assistantKeyOperation(name) && name != "getAdminReportSummary" {
			t.Errorf("reviewed registry read %s lacks a projection", name)
		}
	}
	for name := range assistantReadProjections {
		if _, ok := reg.Lookup(name); !ok {
			t.Fatal(name)
		}
	}
}

func TestAssistantRegistryProviderAndGroupReads(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	setSandboxTestGrants(t, s, []string{
		"p, basic:reader, local/test, admin:assistant, use",
		"p, basic:reader, *, admin:providers, read",
		"p, basic:reader, *, admin:config, read",
		"p, basic:reader, *, admin:projects, read",
	})
	sub := adminAuthSubject{subject: "basic:reader", domain: "local/test", source: "basic"}
	r := httptest.NewRequest("POST", "/untrusted?scope=other", nil)
	defs := s.assistantRegistryReadDefinitions(r, sub)
	names := map[string]bool{}
	for _, d := range defs {
		names[d["function"].(map[string]any)["name"].(string)] = true
	}
	if !names["getProvider"] || !names["getConfigGroup"] || names["listProjects"] || names["putProvider"] {
		t.Fatalf("unexpected tools %v", names)
	}
	for _, tc := range []struct {
		name string
		args map[string]string
		want string
	}{
		{"listProviders", nil, "id"},
		{"getProvider", map[string]string{"provider": sortedKeys(s.cfg.Provider)[0]}, "dialect"},
		{"listConfigGroups", nil, "name"},
		{"getConfigGroup", map[string]string{"group": sortedKeys(s.cfg.Models)[0]}, "strategy"},
	} {
		args := json.RawMessage("{}")
		if tc.args != nil {
			args, _ = json.Marshal(tc.args)
		}
		got, err := s.assistantRegistryRead(r, sub, tc.name, args)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		rows := got.(assistantRegistryRows).Rows
		if len(rows) == 0 || rows[0][tc.want] == nil {
			t.Fatalf("%s: %#v", tc.name, rows)
		}
		raw, _ := json.Marshal(rows)
		for _, sensitive := range []string{"base_url", "api_key", "auth_scheme", "provider-key", `"targets":`, "key_id"} {
			if strings.Contains(string(raw), sensitive) {
				t.Fatalf("%s exposed %s", tc.name, sensitive)
			}
		}
	}
	if _, err := s.assistantRegistryRead(r, sub, "listProjects", json.RawMessage("{}")); err != forbiddenTool {
		t.Fatal(err)
	}
	_, missingGroup := s.assistantRegistryRead(r, sub, "getConfigGroup", json.RawMessage(`{"group":"missing-upstream-id"}`))
	issue := classifyAssistantToolError(missingGroup)
	if issue.Class != "not-found" || !strings.Contains(issue.Message, "name column") || strings.Contains(issue.Message, "missing-upstream-id") {
		t.Fatalf("group identifier guidance: %+v", issue)
	}
	if _, err := s.assistantRegistryRead(r, sub, "putProvider", json.RawMessage("{}")); err != missingToolData {
		t.Fatal(err)
	}
	if _, err := s.assistantRegistryRead(r, sub, "getProvider", json.RawMessage(`{"provider":"../other"}`)); err != invalidToolArgs {
		t.Fatal(err)
	}
}

func TestAssistantReadReportFamilies(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	reg, err := sandboxRegistry()
	if err != nil {
		t.Fatal(err)
	}
	policy := []string{"p, basic:reader, *, admin:assistant, use"}
	for _, op := range reg.Operations() {
		if assistantRegistryReadOperation(op.ID) {
			policy = append(policy, "p, basic:reader, *, "+op.Object+", "+op.Action)
		}
	}
	setSandboxTestGrants(t, s, policy)
	r := httptest.NewRequest("POST", "/?caller_project=other&format=csv", nil)
	sub := adminAuthSubject{subject: "basic:reader", domain: "local/test", source: "basic"}
	for _, name := range []string{"getAdminReportVersion", "getAdminQuotaStatus", "getAdminMetrics", "getAdminRetentionStatus", "getAdminProviderCatalogStatus", "getAdminMigrationStatus", "getAdminReportOverview", "getAdminReportSavings", "getCFOReport", "getAdminSecurityOverview", "listAdminSecurityEvents", "listAdminReportRequests", "errorsFallbacks", "latencyThroughput", "modelGroupsByUser", "providerModelMix", "requestedModels", "savingsByGroup", "savingsByKey", "savingsByProject", "savingsByProviderModel", "savingsByUser", "usageByCaller", "usageByKey"} {
		t.Run(name, func(t *testing.T) {
			got, err := s.assistantRegistryRead(r, sub, name, json.RawMessage("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if got.(assistantRegistryRows).Rows == nil {
				t.Fatal("expected a bounded rows array")
			}
		})
	}
}

func TestAssistantRegistryProjectionDropsUnreviewedFields(t *testing.T) {
	p := assistantReadProjections["getProvider"]
	got, err := p.project([]byte(`{"id":"sample","provider":{"dialect":"openai-chat","base_url":"https://example.invalid/private","headers":{"Authorization":"sensitive"},"api_key":"sensitive"},"future":"sensitive"}`))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	if string(raw) != `{"rows":[{"dialect":"openai-chat","id":"sample"}]}` {
		t.Fatalf("projection %s", raw)
	}
	// A previously scalar field must never cause a new nested object to cross the boundary.
	got, err = p.project([]byte(`{"id":"sample","provider":{"dialect":{"secret":"sensitive"}}}`))
	if err != nil || len(got.Rows) != 1 || len(got.Rows[0]) != 1 {
		t.Fatalf("schema drift: %#v, %v", got, err)
	}
}

func TestAssistantRichCatalogRows(t *testing.T) {
	cases := []struct {
		name, data string
		check      func([]map[string]any) bool
	}{
		{"listModelCatalog", `{"models":[{"provider":"east","model_ref":"m","dialect":"openai","model":{"model":"upstream","reasoning":{"supported":true,"mode":"budget","control":"effort"},"inputPricePerMillionUsd":0.00175,"outputPricePerMillionUsd":2,"cachedInputPricePerMillionUsd":0,"pricingNotes":"private-note"}},{"provider":"west","model_ref":"m2","model":{}}]}`, func(rows []map[string]any) bool {
			return len(rows) == 2 && rows[0]["reasoningSupported"] == true && rows[0]["reasoningMode"] == "budget" && rows[0]["reasoningControl"] == "effort" && rows[0]["inputPricePerMillionUsd"] == json.Number("0.00175") && rows[0]["cachedInputPricePerMillionUsd"] == json.Number("0") && rows[1]["reasoningSupported"] == false && rows[1]["outputPricePerMillionUsd"] == nil
		}},
		{"listConfigGroups", `{"groups":[{"name":"analysis","strategy":"weighted","targets":[{"provider":"z","model_ref":"first","weight":7},{"provider":"a","model":"fallback","weight":2}]}]}`, func(rows []map[string]any) bool {
			return len(rows) == 2 && rows[0]["position"] == json.Number("1") && rows[0]["weight"] == json.Number("7") && rows[1]["position"] == json.Number("2") && rows[1]["model_ref"] == "fallback" && rows[1]["targetsCount"] == json.Number("2")
		}},
	}
	for _, tc := range cases {
		data, err := richCatalogRows(tc.name, []byte(tc.data))
		if err != nil {
			t.Fatal(err)
		}
		proj := assistantReadProjections[tc.name]
		proj.Root = "rows"
		result, err := proj.project(data)
		if err != nil || !tc.check(result.Rows) {
			t.Fatalf("%s: %v %v", tc.name, result, err)
		}
		raw, _ := json.Marshal(result)
		if strings.Contains(string(raw), "private-note") {
			t.Fatal("unreviewed field escaped")
		}
	}
}

func TestAssistantOverviewProjectionRetainsWindow(t *testing.T) {
	p := assistantReadProjections["getAdminReportOverview"]
	const raw = `{"period":{"from":"2026-11-28T20:00:00+01:00","to":"2026-11-29T19:00:00.123Z","unreviewed":"hidden"},"summary":{"requests":28,"errors":8}}`
	view, err := p.project([]byte(raw))
	if err != nil || view.Period == nil || view.Period.From != "2026-11-28T19:00:00Z" || view.Period.To != "2026-11-29T19:00:00.123Z" {
		t.Fatal("lost report interval", err)
	}
	if _, err := p.project([]byte(`{"period":{"from":"opaque","to":"later"},"summary":{"requests":2}}`)); err == nil {
		t.Fatal("accepted unverified period")
	}
}

func TestAssistantRegistryUsageRankingCoverage(t *testing.T) {
	projection := assistantReadProjections["usageByCaller"]
	for _, test := range []struct {
		page string
		want bool
	}{
		{`{"mode":"top_n","returned":1,"has_more":false}`, true},
		{`{"mode":"top_n","returned":1,"has_more":true}`, false},
	} {
		result, err := projection.project([]byte(`{"rows":[{"key":"writer","totalTokens":17}],"pagination":` + test.page + `}`))
		if err != nil || result.Complete == nil || *result.Complete != test.want {
			t.Fatalf("pagination %s: coverage %v, error %v", test.page, result.Complete, err)
		}
	}
	if _, err := projection.project([]byte(`{"rows":[],"pagination":{"mode":"top_n","returned":1,"has_more":false}}`)); err == nil {
		t.Fatal("reported complete coverage for a missing row")
	}
}

func TestAssistantRegistryRankingBound(t *testing.T) {
	rows := strings.Repeat(`{"key":"id"},`, 100) + `{"key":"last"}`
	result, err := assistantReadProjections["usageByCaller"].project([]byte(`{"rows":[` + rows + `],"pagination":{"mode":"top_n","returned":101,"has_more":false}}`))
	if err != nil || len(result.Rows) != 100 || result.Complete == nil || *result.Complete {
		t.Fatalf("bounded projection lost coverage evidence: %v, %v", result.Complete, err)
	}
}
