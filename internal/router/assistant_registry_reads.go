// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
)

const assistantReadBytes = 16 << 10

// Only these aggregate handlers share the reviewed scalar projection.
var assistantAggregateReads = []string{"requestedModels", "providerModelMix", "errorsFallbacks", "latencyThroughput"}

type assistantReportReader struct {
	service *Service
	request *http.Request
	subject adminAuthSubject
}

func (reader assistantReportReader) allowed(name string) (Operation, bool) {
	s, r, sub := reader.service, reader.request, reader.subject
	if !s.cfg.Server.AdminReports.Enabled || !s.cfg.Server.AdminAuth.Authorization.Enabled || s.usage == nil || sub.subject == "" || sub.domain == "" || (sub.source != "basic" && sub.source != "oidc_session") {
		return Operation{}, false
	}
	if sub.domain != AdminGlobalDomain {
		p, e := splitAuthzDomain(sub.domain)
		if p == "" || e == "" || strings.Contains(sub.domain, "*") {
			return Operation{}, false
		}
	}
	if !slices.Contains(assistantAggregateReads, name) {
		return Operation{}, false
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return Operation{}, false
	}
	op, ok := reg.Lookup(name)
	if !ok || op.Method != http.MethodGet || op.Adapter != "reports" || op.Domain != AdminDomainHandler || op.SensitiveResponse || len(op.ExtraChecks) != 0 || op.Object != authzObjectAdminReports || op.Action != authzActionRead {
		return Operation{}, false
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return Operation{}, false
	}
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, false); denied {
		return Operation{}, false
	}
	return op, true
}

func (reader assistantReportReader) definitions() []any {
	defs := reader.policyDefinitions()
	for _, name := range assistantAggregateReads {
		if op, ok := reader.allowed(name); ok {
			scope := " The report covers the global report scope."
			if reader.subject.domain != AdminGlobalDomain {
				scope = " The report filters usage to the authorized project and environment before grouping."
			}
			defs = append(defs, map[string]any{"type": "function", "function": map[string]any{"name": name, "description": op.Summary + " for the configured report window (up to 25 rows). The result includes the actual interval and whether more groups exist." + scope, "parameters": map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}}})
		}
	}
	return defs
}

type assistantAggregateRow struct {
	Key          string   `json:"key"`
	SecondaryKey string   `json:"secondaryKey,omitempty"`
	Requests     *int64   `json:"requests,omitempty"`
	Errors       *int64   `json:"errors,omitempty"`
	Fallbacks    *int64   `json:"fallbacks,omitempty"`
	InputTokens  *int64   `json:"inputTokens,omitempty"`
	OutputTokens *int64   `json:"outputTokens,omitempty"`
	TotalTokens  *int64   `json:"totalTokens,omitempty"`
	CostUSD      *float64 `json:"costUsd,omitempty"`
	AvgLatencyMS *int64   `json:"avgLatencyMs,omitempty"`
}

func (reader assistantReportReader) read(name, args string) (string, error) {
	s, r, sub := reader.service, reader.request, reader.subject
	reason := "assistant-aggregate-read"
	status := http.StatusForbidden
	defer func() {
		s.recordAdminSecurityAccess(r, sub, status, reason, authzObjectAdminReports, authzActionRead)
	}()
	if slices.Contains(policyPreviewOperations, name) {
		data, err := reader.service.assistantRegistryRead(reader.request, reader.subject, name, json.RawMessage(args))
		if err != nil {
			return "", err
		}
		raw, err := json.Marshal(data)
		return string(raw), err
	}
	op, ok := reader.allowed(name)
	if !ok {
		return "", errAssistantInput
	}
	reason += "-" + op.ID
	status = http.StatusBadRequest
	var compact bytes.Buffer
	if len(args) > 512 || json.Compact(&compact, []byte(args)) != nil || compact.String() != "{}" {
		return "", errAssistantInput
	}
	path := strings.TrimPrefix(op.LegacyPath, "/admin/reports")
	spec, ok := adminScalarEndpointSpecs(path)
	if !ok {
		return "", errAssistantModel
	}
	req := r.Clone(r.Context())
	req.Method, req.Body, req.ContentLength = http.MethodGet, http.NoBody, 0
	req.Header = make(http.Header)
	req.URL = &url.URL{Path: op.LegacyPath, RawQuery: "limit=25"}
	req.RequestURI = req.URL.RequestURI()
	global := sub.domain == AdminGlobalDomain
	discard := httptest.NewRecorder()
	discard.Body = nil
	out := newAdminCaptureWriter(discard, nil, 1<<20)
	s.handleAdminScalarEndpoint(out, req, spec, sub, global)
	status = out.Status()
	if status != 200 || out.Overflowed() {
		return "", errAssistantModel
	}
	var data struct {
		Rows       []assistantAggregateRow `json:"rows"`
		Period     adminReportPeriod       `json:"period"`
		Pagination struct {
			HasMore *bool `json:"has_more"`
		} `json:"pagination"`
		Scope map[string]string `json:"scope"`
	}
	if json.Unmarshal(out.buffer.Bytes(), &data) != nil || len(data.Rows) > 25 || data.Pagination.HasMore == nil || data.Period.From == "" || data.Period.To == "" {
		status = 500
		return "", errAssistantModel
	}
	data.Scope = map[string]string{"kind": "global"}
	if !global {
		project, env := splitAuthzDomain(sub.domain)
		data.Scope = map[string]string{"kind": "domain", "project": project, "environment": env}
	}
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > assistantReadBytes {
		status = 500
		return "", errAssistantLimit
	}
	filtered, err := assistantFilterText(string(raw))
	if err != nil || len(filtered) > assistantReadBytes {
		status = 500
		return "", errAssistantLimit
	}
	return filtered, nil
}
