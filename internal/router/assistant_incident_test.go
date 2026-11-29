// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAssistantIncidentReads(t *testing.T) {
	s := newAdminReportPaginationTestService(t, true)
	defer s.Close()
	auth, err := newAuthorizer(AdminAuthorizationConfig{Enabled: true, Policy: []string{
		"p, basic:operator, *, admin:assistant, use",
		"p, basic:operator, *, admin:security_reports, read",
		"p, basic:operator, *, admin:reports, read|drilldown",
		"p, basic:viewer, local/test, admin:assistant, use",
		"p, basic:viewer, local/test, admin:reports, read",
		"p, basic:no-chat, local/test, admin:security_reports, read",
	}}, nil, nil, AdminAuthConfig{})
	if err != nil {
		t.Fatal(err)
	}
	s.authorizerSnapshot.Store(auth)
	s.machineGeneration.Store(&adminMachineGeneration{authorizer: auth})

	now := time.Now().UTC()
	for _, project := range []string{"local", "other"} {
		emitUsageForTest(t, s, logRecord{TS: now.Format(time.RFC3339Nano), RequestID: project + "-request", CallerProject: project, CallerEnvironment: "test", CallerID: "private-caller", Status: 200, Attempts: 1})
		for _, ts := range []time.Time{now, now.Truncate(24 * time.Hour).Add(-time.Minute)} {
			s.recordSecurityAccessEvent(securityAccessEvent{TS: ts, RequestID: "private-id", EventType: "caller_auth_failed", CallerProject: project, CallerEnvironment: "test", Outcome: "forbidden", ReasonCode: "private-reason", IPAddress: "192.0.2.1", StatusCode: 403})
		}
	}
	flushUsageForTest(t, s)
	r := httptest.NewRequest("POST", "/?caller_project=other", nil)
	sub := adminAuthSubject{source: "basic", subject: "basic:operator", domain: "local/test"}
	for _, tc := range []struct {
		name, args string
		want       error
	}{
		{"getSecurityEvents", `{"domain":"other/test"}`, invalidToolArgs},
		{"getSecurityEvents", `{"limit":1,"limit":2}`, invalidToolArgs},
		{"listRequests", `{"limit":101}`, invalidToolArgs},
		{"getRequest", `{"request_id":"../other"}`, invalidToolArgs},
		{"getRequest", `{"request_id":"other-request"}`, missingToolData},
		{"getReportSummary", `{}`, missingToolData},
	} {
		if value, err := s.assistantIncidentRead(r, sub, tc.name, json.RawMessage(tc.args)); value != nil || !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	for _, tc := range []struct {
		domain, args string
		count        int
	}{
		{"local/test", `{}`, 1}, {"*", `{}`, 2}, {"local/test", `{"since":"2d"}`, 2}, {"*", `{"since":"2d","limit":1}`, 1},
	} {
		sub.domain = tc.domain
		result, err := s.assistantIncidentRead(r, sub, "getSecurityEvents", json.RawMessage(tc.args))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(result)
		var body struct{ Events []map[string]any }
		if err := json.Unmarshal(data, &body); err != nil || len(body.Events) != tc.count {
			t.Fatalf("domain %s window %s: %s", tc.domain, tc.args, data)
		}
		for _, event := range body.Events {
			if len(event) != 3 || event["timeUtc"] == nil || event["status"] != float64(403) || event["outcome"] != "forbidden" {
				t.Fatal("incorrect event projection", event)
			}
		}
	}
	sub.domain = "local/test"
	for _, tc := range []struct{ name, args string }{{"listRequests", `{}`}, {"getRequest", `{"request_id":"local-request"}`}} {
		value, err := s.assistantIncidentRead(r, sub, tc.name, json.RawMessage(tc.args))
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(value)
		if !strings.Contains(string(data), "local-request") || strings.Contains(string(data), "other-request") || strings.Contains(string(data), "private-caller") {
			t.Fatal("incorrect request projection", string(data))
		}
	}
	for _, tc := range []struct{ subject, domain, name string }{
		{"basic:no-chat", "local/test", "getSecurityEvents"}, {"basic:viewer", "local/test", "getRequest"},
		{"basic:viewer", "local/test", "getSecurityEvents"}, {"basic:viewer", "other/test", "listRequests"},
		{"basic:operator", "", "listRequests"},
	} {
		actor := adminAuthSubject{subject: tc.subject, domain: tc.domain, source: "basic"}
		if _, err := s.assistantIncidentRead(r, actor, tc.name, json.RawMessage(`{}`)); !errors.Is(err, forbiddenTool) {
			t.Errorf("%s %s: %v", tc.subject, tc.name, err)
		}
	}
	s.cfg.Server.AdminReports.Security.Enabled = false
	if _, err := s.assistantIncidentRead(r, sub, "getSecurityEvents", json.RawMessage(`{}`)); !errors.Is(err, unavailableTool) {
		t.Fatal(err)
	}
}

func TestAssistantIncidentDefinitions(t *testing.T) {
	defs := assistantIncidentDefinitions()
	if len(defs) != 3 {
		t.Fatal("wrong incident tool count")
	}
	seen := map[string]bool{}
	for _, def := range defs {
		fn := def["function"].(map[string]any)
		name := fn["name"].(string)
		_, _, allowed := sandboxPermission(name)
		if seen[name] || !assistantIncidentOperation(name) || !allowed {
			t.Fatal(name)
		}
		seen[name] = true
	}
}
