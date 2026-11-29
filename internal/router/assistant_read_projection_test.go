// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func setRegistryTestGrants(t *testing.T, s *Service, policy []string) {
	t.Helper()
	auth, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: policy}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(auth)
	s.machineGeneration.Store(&adminMachineGeneration{authorizer: auth})
}

func TestAssistantRegistryReadInventory(t *testing.T) {
	ops := append(AdminV1Operations(), policyOperationSpecs()...)
	ops = append(ops, adminAuditExportOperationSpecs()...)
	ops = append(ops, adminKeyOperations()...)
	trusted := strings.Fields("getAdminOperation getControlPlaneBackup getConfigSet diffConfig exportCFOReportCSV exportCFOReportMarkdown exportAdminReportMarkdown getAdminReportRequestEvidence exportAdminSecurityCSV exportAdminSecurityIncidentJSON exportAdminSecurityIncidentMarkdown exportAdminAudit listAdminKeys getAdminKey")
	reviewed := map[string]bool{}
	params := regexp.MustCompile(`\{([^{}]+)\}`)
	for _, op := range ops {
		p, has := assistantReadProjections[op.ID]
		if op.Method != "GET" {
			if has {
				t.Errorf("mutation %s projected", op.ID)
			}
			continue
		}
		if slices.Contains(trusted, op.ID) == has {
			t.Errorf("unclassified or doubly classified GET %s", op.ID)
		}
		if !has {
			continue
		}
		reviewed[op.ID] = true
		if !assistantReviewedGET(op) || len(p.Fields) == 0 {
			t.Errorf("invalid projection %s", op.ID)
		}
		ids := map[string]string{}
		for _, param := range params.FindAllStringSubmatch(op.Path, -1) {
			ids[param[1]] = "sample"
		}
		if op.ID == "diffPolicySet" {
			ids["against"] = "previous"
		}
		raw, _ := json.Marshal(ids)
		if _, _, err := p.arguments(raw); err != nil {
			t.Errorf("%s: %v", op.ID, err)
		}
		ids["url"] = "/admin/v1/elsewhere"
		raw, _ = json.Marshal(ids)
		if _, _, err := p.arguments(raw); err == nil {
			t.Errorf("%s accepts arbitrary path", op.ID)
		}
	}
	if len(reviewed) != len(assistantReadProjections) {
		t.Fatal("manifest entry does not match a mounted operation")
	}
}

func testRegistryRead(s *Service, r *http.Request, sub adminAuthSubject, name string, args json.RawMessage) (assistantRegistryRows, error) {
	var rows assistantRegistryRows
	raw, err := (assistantReportReader{s, r, sub}).read(name, string(args))
	if err != nil {
		return rows, err
	}
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	err = d.Decode(&rows)
	return rows, err
}

func TestAssistantRegistryProviderAndGroupReads(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	setRegistryTestGrants(t, s, []string{
		"p, basic:reader, local/test, admin:assistant, use",
		"p, basic:reader, *, admin:providers, read",
		"p, basic:reader, *, admin:config, read",
		"p, basic:reader, *, admin:projects, read",
	})
	sub := adminAuthSubject{subject: "basic:reader", domain: "local/test", source: "basic"}
	r := httptest.NewRequest("POST", "/untrusted?scope=other", nil)
	defs := (assistantReportReader{s, r, sub}).definitions()
	names := map[string]bool{}
	for _, d := range defs {
		names[d.(map[string]any)["function"].(map[string]any)["name"].(string)] = true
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
		got, err := testRegistryRead(s, r, sub, tc.name, args)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		rows := got.Rows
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
	if _, err := testRegistryRead(s, r, sub, "listProjects", json.RawMessage("{}")); err != errAssistantInput {
		t.Fatal(err)
	}
	if _, err := testRegistryRead(s, r, sub, "putProvider", json.RawMessage("{}")); err != errAssistantInput {
		t.Fatal(err)
	}
	if _, err := testRegistryRead(s, r, sub, "getProvider", json.RawMessage(`{"provider":"../other"}`)); err != errAssistantInput {
		t.Fatal(err)
	}
}

func TestAssistantReadReportFamilies(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		t.Fatal(err)
	}
	policy := []string{"p, basic:reader, *, admin:assistant, use"}
	for _, op := range reg.Operations() {
		if assistantRegistryReadOperation(op.ID) {
			policy = append(policy, "p, basic:reader, *, "+op.Object+", "+op.Action)
		}
	}
	setRegistryTestGrants(t, s, policy)
	r := httptest.NewRequest("POST", "/?caller_project=other&format=csv", nil)
	sub := adminAuthSubject{subject: "basic:reader", domain: "local/test", source: "basic"}
	for _, name := range []string{"getAdminReportVersion", "getAdminQuotaStatus", "getAdminMetrics", "getAdminRetentionStatus", "getAdminProviderCatalogStatus", "getAdminMigrationStatus", "getAdminReportOverview", "getAdminReportSavings", "getCFOReport", "getAdminSecurityOverview", "listAdminSecurityEvents", "listAdminReportRequests", "errorsFallbacks", "latencyThroughput", "modelGroupsByUser", "providerModelMix", "requestedModels", "savingsByGroup", "savingsByKey", "savingsByProject", "savingsByProviderModel", "savingsByUser", "usageByCaller", "usageByKey"} {
		t.Run(name, func(t *testing.T) {
			got, err := testRegistryRead(s, r, sub, name, json.RawMessage("{}"))
			if err != nil {
				t.Fatal(err)
			}
			if got.Rows == nil {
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

func TestAssistantCallerQuotaProjectionOrigins(t *testing.T) {
	const limits = `{"day":{"requests":100},"month":{"requests":800000}}`
	const origins = `{"day.requests":{"source":"key","scope":"near-limit"},"month.requests":{"source":"project_default","scope":"demo"}}`
	doc := `{"caller_id":"near-limit","quota":` + limits + `,"effective_quota":{"source":"key","scope":"near-limit","quota":` + limits + `,"origins":` + origins + `}}`
	raw, err := assistantCallerQuotaRows("near-limit", []byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := assistantReadProjections["getCallerQuota"].project(raw)
	if err != nil || len(rows.Rows) != 2 {
		t.Fatalf("project: %v, %v", rows, err)
	}
	for i, want := range []struct{ dim, value, source, scope string }{{"day.requests", "100", "key", "near-limit"}, {"month.requests", "800000", "project_default", "demo"}} {
		r := rows.Rows[i]
		if r["policy"] != "effective" || r["dimension"] != want.dim || r["value"] != json.Number(want.value) || r["source"] != want.source || r["scope"] != want.scope {
			t.Fatalf("row %d: %v", i, r)
		}
	}
	if _, err := assistantCallerQuotaRows("other", []byte(doc)); err == nil {
		t.Fatal("accepted another caller")
	}
	if _, err := assistantCallerQuotaRows("near-limit", []byte(strings.Replace(doc, "month.requests", "unknown", 1))); err == nil {
		t.Fatal("accepted missing monthly origin")
	}
	raw, err = assistantCallerQuotaRows("legacy", []byte(`{"caller_id":"legacy","quota":{}}`))
	if err != nil || string(raw) != `{"rows":[{"id":"legacy","policy":"declared"}]}` {
		t.Fatalf("empty declaration: %s %v", raw, err)
	}
}
