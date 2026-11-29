// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"time"
)

const savePostureReport = "saveAdminSecurityPostureReport"

// The console accepts only observed doctor checks. The unlimited-caller check
// comes from live, reader-scoped data when the report is retrieved.
var postureReportChecks = []string{
	"admin-listener", "admin-plaintext", "caller-key-age", "caller-key-environment", "caller-key-format", "caller-limits", "db-stored-callers", "engine-pin-advisories", "legacy-acme-cache", "metrics-auth", "metrics-auth-config", "provider-key-source", "provider-spend-ceiling", "security-reports", "sensitive-group-dlp", "serving-tls", "target-url",
}

func (s *Service) postureSchema(r *http.Request, sub adminAuthSubject, op Operation, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	if !s.cfg.Server.AdminReports.Security.Enabled || !consoleProposalContract(op) {
		return assistantFormSchema{}, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, false); denied {
		return assistantFormSchema{}, forbiddenTool
	}
	if !slices.Equal(fields, []string{"report"}) || len(suggestions) != 0 {
		return assistantFormSchema{}, invalidToolArgs
	}
	schema := assistantFormSchema{operation: op, Fields: []assistantFormField{{Name: "generated_at", Label: "Report generation time (RFC 3339)", Type: "text", Required: true}}}
	for _, check := range postureReportChecks {
		schema.Fields = append(schema.Fields, assistantFormField{Name: check, Label: check, Type: "single-choice", Choices: []string{"pass", "warn", "fail"}})
	}
	return schema, nil
}

func postureFormBody(values map[string]json.RawMessage) (json.RawMessage, map[string]string) {
	report := SecurityPostureReport{Schema: securityPostureReportSchema, Outcome: "pass"}
	if json.Unmarshal(values["generated_at"], &report.GeneratedAt) != nil || len(report.GeneratedAt) > 35 {
		return nil, map[string]string{"generated_at": "invalid"}
	}
	generated, err := time.Parse(time.RFC3339Nano, report.GeneratedAt)
	if err != nil {
		return nil, map[string]string{"generated_at": "invalid"}
	}
	report.GeneratedAt = generated.UTC().Format(time.RFC3339Nano)
	for _, check := range postureReportChecks {
		raw, ok := values[check]
		if !ok {
			continue
		}
		f := SecurityPostureReportCheck{Check: check}
		if json.Unmarshal(raw, &f.Status) != nil {
			return nil, map[string]string{check: "invalid"}
		}
		switch f.Status {
		case "fail":
			f.Severity = "high"
			report.Outcome = "fail"
		case "warn":
			f.Severity = "medium"
			if report.Outcome == "pass" {
				report.Outcome = "warn"
			}
		case "pass":
			f.Severity = "info"
		default:
			return nil, map[string]string{check: "invalid"}
		}
		report.Findings = append(report.Findings, f)
	}
	if len(values) != len(report.Findings)+1 || validateSecurityPostureReport(report) != nil {
		return nil, map[string]string{"report": "invalid"}
	}
	body, _ := json.Marshal(report)
	return body, nil
}

func canonicalPostureBody(raw json.RawMessage) (json.RawMessage, bool) {
	var report SecurityPostureReport
	if len(raw) > 8192 || json.Unmarshal(raw, &report) != nil || validateSecurityPostureReport(report) != nil {
		return nil, false
	}
	for _, finding := range report.Findings {
		if !slices.Contains(postureReportChecks, finding.Check) {
			return nil, false
		}
	}
	canonical, _ := json.Marshal(report)
	return canonical, bytes.Equal(raw, canonical)
}
