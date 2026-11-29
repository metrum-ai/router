// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"net/http"
	"strings"
)

const assistantReadBytes = 16 << 10

// These aggregate reads also support the chart tool.
var assistantAggregateReads = []string{"requestedModels", "providerModelMix", "errorsFallbacks", "latencyThroughput"}

type assistantReportReader struct {
	service *Service
	request *http.Request
	subject adminAuthSubject
}

func (reader assistantReportReader) admitted() bool {
	s, r, sub := reader.service, reader.request, reader.subject
	if !s.cfg.Server.AdminReports.Enabled || !s.cfg.Server.AdminAuth.Authorization.Enabled || sub.subject == "" || sub.domain == "" || (sub.source != "basic" && sub.source != "oidc_session") {
		return false
	}
	if sub.domain != AdminGlobalDomain {
		p, e := splitAuthzDomain(sub.domain)
		if p == "" || e == "" || strings.Contains(sub.domain, "*") {
			return false
		}
	}
	_, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false)
	return !denied
}

func (reader assistantReportReader) allowed(name string) (Operation, bool) {
	if !reader.admitted() {
		return Operation{}, false
	}
	s, r, sub := reader.service, reader.request, reader.subject
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return Operation{}, false
	}
	op, ok := reg.Lookup(name)
	if !ok || !assistantReviewedGET(op) || !s.assistantReadAllowed(r, sub, op) {
		return Operation{}, false
	}
	return op, true
}

func (reader assistantReportReader) definitions() []any {
	var defs []any
	if !reader.admitted() {
		return nil
	}
	s := reader.service
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return nil
	}
	for _, op := range reg.Operations() {
		name := op.ID
		if assistantReviewedGET(op) && s.assistantReadAllowed(reader.request, reader.subject, op) {
			defs = append(defs, assistantReadProjections[name].definition(op, reader.subject.domain))
		}
	}
	return defs
}
