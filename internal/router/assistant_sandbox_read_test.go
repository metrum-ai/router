// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSandboxReadFunctions(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, true)
	defer svc.Close()
	setSandboxTestGrants(t, svc, append(svc.cfg.Server.AdminAuth.Authorization.Policy, "p, basic:admin, local/test, admin:assistant, use"))
	svc.cfg.Server.AdminReports.Assistant = AssistantConfig{Enabled: true, RequestsPerMinute: 100, DailyTokenBudget: 100}
	now := time.Now().UTC().Add(-time.Minute)
	for _, project := range []string{"local", "other"} {
		emitUsageForTest(t, svc, logRecord{TS: now.Format(time.RFC3339), RequestID: project + "-request", CallerProject: project, CallerEnvironment: "test", CallerID: "private-caller", Status: 200, Attempts: 1})
		svc.recordSecurityAccessEvent(securityAccessEvent{TS: now, EventType: "caller_auth_failed", CallerProject: project, CallerEnvironment: "test", Outcome: "forbidden", ReasonCode: "private-reason", IPAddress: "192.0.2.1", StatusCode: 403})
	}
	flushUsageForTest(t, svc)
	sub := adminAuthSubject{subject: "basic:admin", domain: "local/test", source: "basic"}
	for _, tc := range []struct {
		name, args string
		status     int
		want       string
	}{
		{"getMetricSeries", `{"metric":"requests"}`, 200, `"series"`},
		{"getReportSummary", `{}`, 200, `"requests":1`},
		{"listRequests", `{"limit":1}`, 200, "local-request"},
		{"usageByCaller", `{"limit":1}`, 200, `"requests":1`},
		{"getRequest", `{"request_id":"local-request"}`, 200, "local-request"},
		{"getRequest", `{"request_id":"other-request"}`, 404, ""},
		{"getSecurityEvents", `{"limit":10}`, 200, `"outcome":"forbidden"`},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/assistant/sandbox/read?caller_project=other", strings.NewReader(`{"name":"`+tc.name+`","args":`+tc.args+`}`))
		svc.handleSandboxRead(w, r, sub)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s status=%d body=%s", tc.name, w.Code, w.Body.String())
		}
		for _, private := range []string{"other-request", "private-caller", "private-reason", "192.0.2.1", "evidenceBundle", "authSubject", "callerIp", "tokenId"} {
			if (tc.name != "usageByCaller" || private != "private-caller") && strings.Contains(w.Body.String(), private) {
				t.Errorf("%s disclosed %s", tc.name, private)
			}
		}
		if tc.name == "getSecurityEvents" {
			var data struct{ Events []sandboxEventRow }
			if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil || len(data.Events) != 1 {
				t.Errorf("scoped events=%d err=%v", len(data.Events), err)
			}
		}
	}
}

func TestSandboxReadRejectsAndAudits(t *testing.T) {
	svc := newAdminReportPaginationTestService(t, true)
	defer svc.Close()
	const valid = `{"name":"getReportSummary","args":{}}`
	cases := []struct {
		body   string
		status int
	}{
		{valid, 403},
		{`{"name":"listRequests","args":{"caller_project":"other"}}`, 400},
		{`{"name":"listRequests","args":{"url":"http://example.invalid","method":"GET"}}`, 400},
		{`{"name":"listRequests","args":{"limit":101}}`, 400},
		{`{"name":"listRequests","args":{"limit":1,"limit":2}}`, 400},
		{`{"name":"listRequests","args":null}`, 400},
		{`{"name":"listRequests","args":{},"name":"getRequest"}`, 400},
		{`{"Name":"listRequests","args":{}}`, 400},
		{`{"name":"private-operation","args":{}}`, 400},
		{valid + valid, 400},
		{strings.Repeat("x", sandboxInputBytes+1), 413},
	}
	svc.cfg.Server.AdminReports.Assistant = AssistantConfig{Enabled: true, RequestsPerMinute: len(cases), DailyTokenBudget: 100}
	for i, tc := range append(cases, struct {
		body   string
		status int
	}{valid, 429}) {
		sub := adminAuthSubject{subject: "basic:admin", domain: "local/test", source: "basic"}
		if i == 0 {
			sub.subject = "basic:viewer"
		}
		r := httptest.NewRequest("POST", "/api/assistant/sandbox/read", strings.NewReader(tc.body))
		w := httptest.NewRecorder()
		svc.handleSandboxRead(w, r, sub)
		if w.Code != tc.status {
			t.Errorf("case %d = %d want %d", i, w.Code, tc.status)
		}
	}
	flushUsageForTest(t, svc)
	var audits []securityAccessEventRecord
	if err := svc.usage.db.Where("reason_code LIKE ?", "sandbox-%").Find(&audits).Error; err != nil || len(audits) != len(cases)+1 {
		t.Fatalf("audit count=%d err=%v", len(audits), err)
	}
	raw, _ := json.Marshal(audits)
	if strings.Contains(string(raw), "private-operation") || strings.Contains(string(raw), "example.invalid") {
		t.Error("audit included caller-supplied operation or arguments")
	}
}

func TestSandboxReadConsoleMount(t *testing.T) {
	dir := t.TempDir()
	cfg := testConfig(t, "http://127.0.0.1:1", "fixture", dir)
	cfg.Server.UsageDB = freshSQLiteUsageDBConfigForTest(filepath.Join(dir, "usage.sqlite"))
	t.Setenv("SANDBOX_TEST_KEY", "fixture")
	t.Setenv("SANDBOX_TEST_HASH", mustBcryptHash(t, "test-password"))
	cfg.Server.AdminReports = AdminReportsConfig{Enabled: true, PathPrefix: "/admin", Assistant: AssistantConfig{Enabled: true, APIKeyEnv: "SANDBOX_TEST_KEY"}}
	cfg.Server.AdminAuth.Basic = AdminBasicAuthConfig{Enabled: true, AllowInsecureHTTP: true}
	for _, user := range []string{"reader", "chat", "reports-only"} {
		cfg.Server.AdminAuth.Basic.Users = append(cfg.Server.AdminAuth.Basic.Users, AdminBasicAuthUser{Username: user, Subject: "basic:" + user, Domain: "local/test", PasswordHashEnv: "SANDBOX_TEST_HASH"})
	}
	cfg.Server.AdminAuth.Authorization = AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, basic:reader, local/test, admin:assistant, use", "p, basic:reader, local/test, admin:reports, read",
		"p, basic:chat, local/test, admin:assistant, use", "p, basic:reports-only, local/test, admin:reports, read",
	}}
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	for _, tc := range []struct {
		user, name, args string
		csrf             bool
		status           int
	}{
		{"", "getReportSummary", "{}", true, 401},
		{"reports-only", "getReportSummary", "{}", true, 403},
		{"reader", "getReportSummary", "{}", false, 403},
		{"chat", "listRequests", "{}", true, 403},
		{"reader", "getSecurityEvents", "{}", true, 403},
		{"reader", "getRequest", `{"request_id":"sample"}`, true, 403},
		{"reader", "getReportSummary", "{}", true, 200},
	} {
		req := httptest.NewRequest("POST", "http://example.test/admin/api/assistant/sandbox/read", strings.NewReader(`{"name":"`+tc.name+`","args":`+tc.args+`}`))
		req.Header.Set("Origin", "http://example.test")
		if tc.user != "" {
			req.SetBasicAuth(tc.user, "test-password")
		}
		if tc.csrf {
			req.AddCookie(&http.Cookie{Name: adminReportsCSRFCookie, Value: "fixture"})
			req.Header.Set("X-CSRF-Token", "fixture")
		}
		w := httptest.NewRecorder()
		svc.Handler().ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s: got %d, want %d", tc.user, tc.name, w.Code, tc.status)
		}
	}
}

func TestSandboxInventoryAndPolicyReads(t *testing.T) {
	s := assistantKeysTestService(t)
	s.cfg.Server.AdminReports.Enabled = true
	s.cfg.Server.AdminReports.Assistant = AssistantConfig{Enabled: true, RequestsPerMinute: 100, DailyTokenBudget: 100}
	sub := adminAuthSubject{source: "basic", domain: "local/test", subject: "basic:operator"}
	for _, tc := range []struct {
		name, args string
		status     int
		want       string
	}{
		{"listCallers", "{}", 200, "visible"},
		{"getCallerQuota", `{"id":"visible"}`, 200, "effective_quota"},
		{"getCallerQuota", `{"id":"hidden"}`, 404, ""},
		{"listCallers", `{"project":"other"}`, 400, ""},
		{"getCallerQuota", `{"id":"../hidden"}`, 400, ""},
		{"listPolicySets", "{}", 403, ""},
		{"getCallerQuotaPivot", "{}", 403, ""},
		{"updateCallerQuota", "{}", 400, ""},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/assistant/sandbox/read?project=other", strings.NewReader(`{"name":"`+tc.name+`","args":`+tc.args+`}`))
		s.handleSandboxRead(w, r, sub)
		if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) || strings.Contains(w.Body.String(), "hidden") || strings.Contains(w.Body.String(), "private-") {
			t.Errorf("%s: %d %s", tc.name, w.Code, w.Body.String())
		}
	}
}

func TestAssistantPolicySetProjection(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	auth, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, basic:operator, local/test, admin:assistant, use",
		"p, basic:operator, *, admin:policy, read",
		"p, basic:local, local/test, admin:assistant, use",
		"p, basic:local, local/test, admin:policy, read",
	}}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(auth)
	s.machineGeneration.Store(&adminMachineGeneration{authorizer: auth})
	if err := s.usage.db.Create(&authzPolicySetRecord{ID: "draft-1", Name: "preview", Version: 7, Status: "draft", CreatedBy: "private-creator"}).Error; err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/?path=/other", nil)
	sub := adminAuthSubject{subject: "basic:local", domain: "local/test", source: "basic"}
	if _, err := s.assistantPolicyRead(r, sub, "listPolicySets", json.RawMessage("{}")); err != forbiddenTool {
		t.Fatalf("local grant: %v", err)
	}
	sub.subject = "basic:operator"
	v, err := s.assistantPolicyRead(r, sub, "listPolicySets", json.RawMessage("{}"))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(v)
	if !strings.Contains(string(raw), `"id":"draft-1"`) || !strings.Contains(string(raw), `"version":7`) || strings.Contains(string(raw), "private-creator") {
		t.Fatal(string(raw))
	}
	if err := s.usage.db.Create(&authzPolicySetRecord{ID: "active-1", Name: "active", Status: "active", Version: 8}).Error; err != nil {
		t.Fatal(err)
	}
	for i, domain := range []string{"*", "demo", "demo/dev", "demo-other/dev", "demo/dev"} {
		if err := s.usage.db.Create(&authzPolicyRuleRecord{PolicySetID: "active-1", Sequence: i + 1, PType: "p", SubjectOrRole: "private-role", Domain: domain, Object: "admin:reports", Action: "read"}).Error; err != nil {
			t.Fatal(err)
		}
	}
	v, err = s.assistantPolicyRead(r, sub, "listPolicySets", json.RawMessage(`{"project":"demo"}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := v.(assistantRegistryRows).Rows
	if len(rows) != 3 {
		t.Fatalf("effective rules: %v", rows)
	}
	for i, domain := range []string{"*", "demo", "demo/dev"} {
		if rows[i]["domain"] != domain || rows[i]["object"] != "admin:reports" || rows[i]["action"] != "read" {
			t.Fatalf("rule %d: %v", i, rows[i])
		}
	}
	var drafts []authzPolicySetRecord
	for i := 0; i < 101; i++ {
		id := fmt.Sprintf("000-draft-%03d", i)
		drafts = append(drafts, authzPolicySetRecord{ID: id, Name: id, Status: "draft", Version: 1})
	}
	if err := s.usage.db.Create(&drafts).Error; err != nil {
		t.Fatal(err)
	}
	if err := s.usage.db.Model(&policyMutationRevision{}).Where("id = ?", 1).Update("active_set_id", "active-1").Error; err != nil {
		t.Fatal(err)
	}
	v, err = s.assistantPolicyRead(r, sub, "listPolicySets", json.RawMessage(`{"project":"demo"}`))
	if err != nil || len(v.(assistantRegistryRows).Rows) != 3 {
		t.Fatalf("active set beyond first page: %v %v", v, err)
	}
	if _, err := s.assistantPolicyRead(r, sub, "listPolicySets", json.RawMessage(`{"rows":[]}`)); err != invalidToolArgs {
		t.Fatal(err)
	}
}
