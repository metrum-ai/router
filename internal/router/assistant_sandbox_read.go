// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"strconv"

	"io"
	"net/http"
	"net/http/httptest"
	"net/url"

	"strings"
	"unicode/utf8"
)

const (
	sandboxInputBytes  = 4096
	sandboxResultBytes = 64 << 10
)

func sandboxPermission(name string) (string, string, bool) {
	if assistantRegistryReadOperation(name) || assistantKeyOperation(name) {
		op, ok := sandboxRegistryRead(name)
		return op.Object, op.Action, ok
	}
	switch name {
	case "getCallerQuotaPivot":
		return authzObjectAdminQuotas, authzActionRead, true
	case "getMetricSeries", "getReportSummary", "listRequests":
		return authzObjectAdminReports, authzActionRead, true
	case "getRequest":
		return authzObjectAdminReports, authzActionDrilldown, true
	case "getSecurityEvents":
		return authzObjectSecurityReports, authzActionRead, true
	}
	return "", "", false
}

// sandboxSourceAccess checks the source grants at layout time and again on fetch.
func (s *Service) sandboxSourceAccess(r *http.Request, subject adminAuthSubject, name string) (localOnly bool, status int) {
	localOnly, status = s.sandboxSourceGrant(r, subject, name)
	if status == http.StatusOK && s.assistantSourceDisabled(name) {
		return false, http.StatusServiceUnavailable
	}
	return localOnly, status
}

func (s *Service) sandboxSourceGrant(r *http.Request, subject adminAuthSubject, name string) (localOnly bool, status int) {
	object, action, known := sandboxPermission(name)
	if !known {
		return false, http.StatusBadRequest
	}
	if assistantRegistryReadOperation(name) && !assistantKeyOperation(name) {
		op, ok := sandboxRegistryRead(name)
		if !ok || !s.assistantReadAllowed(r, subject, op) {
			return false, http.StatusForbidden
		}
	} else {
		key, _ := assistantKeyContractFor(name)
		if status, _, denied := s.reportsAuthorize(r, subject, object, action, key.global); denied {
			return false, status
		}
	}
	if name == "getCallerQuotaPivot" && !s.assistantQuotaPivotGrants(r, subject) {
		return false, http.StatusForbidden
	}
	_, _, localOnly = s.reportsAuthorize(r, subject, object, action, true)
	project, env := splitAuthzDomain(subject.domain)
	if localOnly && project == "" && env == "" {
		return false, http.StatusForbidden
	}
	return localOnly, http.StatusOK
}

func (s *Service) handleSandboxRead(w http.ResponseWriter, r *http.Request, subject adminAuthSubject) {
	recorder := &adminReportStatusWriter{ResponseWriter: w}
	w = recorder
	w.Header().Set("Cache-Control", "no-store")
	audit := "sandbox-read"
	defer func() { s.recordAdminSecurityAccess(r, subject, recorder.status, audit, "admin:assistant", "read") }()
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST required", 405)
		return
	}
	cfg := s.cfg.Server.AdminReports
	if !cfg.Enabled || !cfg.Assistant.Enabled {
		http.NotFound(w, r)
		return
	}
	if _, admission := s.assistantLimits.reserve(cfg.Assistant, 0); admission.class != "" {
		w.Header().Set("X-Assistant-Error-Class", admission.class)
		http.Error(w, admission.reason, 429)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, sandboxInputBytes))
	if err != nil {
		http.Error(w, "invalid read size", 413)
		return
	}
	if !utf8.Valid(raw) {
		http.Error(w, "invalid read", 400)
		return
	}
	fields, err := visualObject(raw)
	var name string
	if err != nil || len(fields) != 2 || fields["args"] == nil || json.Unmarshal(fields["name"], &name) != nil {
		http.Error(w, "invalid read", 400)
		return
	}
	localOnly, status := s.sandboxSourceAccess(r, subject, name)
	if status == http.StatusBadRequest {
		http.Error(w, "unknown read", status)
		return
	}
	audit = "sandbox-" + name
	if status == http.StatusServiceUnavailable {
		http.Error(w, "read unavailable", status)
		return
	}
	if status != http.StatusOK {
		http.Error(w, "read denied", status)
		return
	}
	args, err := visualSourceArgs(name, string(fields["args"]))
	if err != nil {
		http.Error(w, "invalid read arguments", 400)
		return
	}
	if s.usage == nil && !assistantKeyOperation(name) && !assistantRegistryReadOperation(name) && name != "getCallerQuotaPivot" {
		http.Error(w, "read unavailable", 503)
		return
	}
	result, status := s.sandboxReadResult(r, subject, !localOnly, name, json.RawMessage(args))
	if status != 200 {
		http.Error(w, "read unavailable", status)
		return
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > sandboxResultBytes {
		http.Error(w, "read exceeds result limit", 422)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(data)
}

type sandboxRequestRow struct {
	RequestID string `json:"requestId,omitempty"`
	TimeUTC   string `json:"timeUtc"`
	Status    int    `json:"status"`
	LatencyMS int64  `json:"latencyMs"`
	Tokens    int    `json:"tokens"`
}
type sandboxEventRow struct {
	TimeUTC string `json:"timeUtc"`
	Status  int    `json:"status"`
	Outcome string `json:"outcome"`
}

func sandboxText(value string) string {
	if len(value) > 128 {
		return ""
	}
	safe, err := assistantFilterText(value)
	if err != nil || safe != value {
		return ""
	}
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 || strings.ContainsRune("<>&", r) {
			return -1
		}
		return r
	}, value)
}

func (s *Service) sandboxReadResult(r *http.Request, sub adminAuthSubject, global bool, name string, args json.RawMessage) (any, int) {
	var result any
	var readErr error
	switch {
	case assistantKeyOperation(name):
		result, readErr = s.assistantKeyRead(r, sub, name, args)
	case assistantRegistryReadOperation(name):
		result, readErr = s.assistantRegistryRead(r, sub, name, args)
	case name == "getCallerQuotaPivot":
		result, readErr = s.assistantQuotaPivot(r, sub, args)
	}
	if readErr != nil {
		return nil, assistantSandboxStatus(readErr)
	}
	if result != nil {
		return result, 200
	}
	if name == "getReportSummary" || name == "getMetricSeries" {
		tool := "getAdminReportSummary"
		if name == "getMetricSeries" {
			tool = "chart_metrics"
		}
		data, err := s.assistantReadTool(r, sub, tool, args)
		if err != nil {
			return nil, 400
		}
		switch v := data.(type) {
		case assistantReportSummary:
			t := v.Summary
			return map[string]any{"requests": t.Requests, "errors": t.Errors, "tokens": t.Tokens, "costUsd": t.CostUSD}, 200
		case adminReportChart:
			series := v.Series[:min(len(v.Series), 16)]
			for i := range series {
				series[i].Name = sandboxText(series[i].Name)
				series[i].Unit = sandboxText(series[i].Unit)
				series[i].ColorKey = sandboxText(series[i].ColorKey)
				series[i].Points = series[i].Points[:min(len(series[i].Points), 128)]
				for j := range series[i].Points {
					series[i].Points[j].X = sandboxText(series[i].Points[j].X)
				}
			}
			return map[string]any{"metric": v.ChartID, "series": series}, 200
		}
		return nil, 500
	}
	req := r.Clone(r.Context())
	req.Method = http.MethodGet
	req.URL.RawPath = ""
	// Only the time window and row cap enter report queries.
	var filters struct {
		Since, From, To string
		Limit           int
		RequestID       string `json:"request_id"`
	}
	if err := json.Unmarshal(args, &filters); err != nil {
		return nil, 400
	}
	if filters.Limit == 0 {
		filters.Limit = 20
	}
	q := url.Values{"limit": {strconv.Itoa(filters.Limit)}}
	for key, value := range map[string]string{"since": filters.Since, "from": filters.From, "to": filters.To} {
		if value != "" {
			q.Set(key, value)
		}
	}
	req.URL.RawQuery = q.Encode()
	root := cleanAdminReportsPrefix(s.cfg.Server.AdminReports.PathPrefix)
	discard := httptest.NewRecorder()
	discard.Body = nil
	recorder := newAdminCaptureWriter(discard, nil, 1<<20)
	// Only decode fields exposed by this sandbox. In particular the evidence
	// bundle, audit metadata, caller identity and upstream errors are omitted.
	var projection struct {
		Requests []sandboxRequestRow `json:"requests"`
		Request  sandboxRequestRow   `json:"request"`
		Rows     []sandboxEventRow   `json:"rows"`
	}
	switch name {
	case "listRequests":
		req.URL.Path = root + "/api/requests"
		s.handleAdminReportRequests(recorder, req, sub, global)
	case "getRequest":
		req.URL.Path = root + "/api/request/" + filters.RequestID
		s.handleAdminReportRequestDetail(recorder, req, filters.RequestID, sub, global)
	case "getSecurityEvents":
		req.URL.Path = root + "/api/security/events"
		s.handleAdminSecurityEvents(recorder, req, sub, global)
	default:
		return nil, 400
	}
	if recorder.Overflowed() {
		return nil, 422
	}
	if recorder.Status() != 200 {
		return nil, recorder.Status()
	}
	if json.Unmarshal(recorder.buffer.Bytes(), &projection) != nil {
		return nil, 500
	}
	if name == "getSecurityEvents" {
		for i := range projection.Rows {
			row := &projection.Rows[i]
			row.TimeUTC = sandboxText(row.TimeUTC)
			switch row.Outcome {
			case "allowed", "denied", "forbidden", "unauthorized", "error":
			default:
				row.Outcome = "other"
			}
		}
		return map[string]any{"events": projection.Rows}, 200
	}
	rows := projection.Requests
	if name == "getRequest" {
		rows = []sandboxRequestRow{projection.Request}
	}
	for i := range rows {
		row := &rows[i]
		row.TimeUTC = sandboxText(row.TimeUTC)
		if !visualRequestID.MatchString(row.RequestID) || sandboxText(row.RequestID) != row.RequestID {
			row.RequestID = ""
		}
	}
	if name == "getRequest" {
		return rows[0], 200
	}
	return map[string]any{"requests": rows}, 200
}

func assistantSandboxStatus(err error) int {
	if err == nil {
		return http.StatusOK
	}
	switch classifyAssistantToolError(err).Class {
	case "forbidden":
		return http.StatusForbidden
	case "not-found":
		return http.StatusNotFound
	case "invalid-arguments":
		return http.StatusBadRequest
	case "unavailable":
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}
