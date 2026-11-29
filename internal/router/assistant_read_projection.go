// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed assistant_read_manifest.json
var assistantReadManifest []byte

type assistantReadProjection struct {
	Root        string
	Fields      []string
	IDs         []string
	Window      bool
	OptionalIDs []string
	Columns     map[string]string
}

var assistantReadProjections = func() map[string]assistantReadProjection {
	var manifest map[string]assistantReadProjection
	if err := json.Unmarshal(assistantReadManifest, &manifest); err != nil {
		panic(err)
	}
	return manifest
}()

// assistantRegistryReadColumnTypes returns serialized row keys and JSON scalar types for chart transforms.
func assistantRegistryReadColumnTypes(name string) map[string]string {
	return maps.Clone(assistantReadProjections[name].Columns)
}

func assistantRegistryReadOperation(name string) bool {
	_, ok := assistantReadProjections[name]
	return ok
}

func (p assistantReadProjection) definition(op Operation, domain string) map[string]any {
	props := map[string]any{}
	for _, id := range slices.Concat(p.IDs, p.OptionalIDs) {
		props[id] = map[string]any{"type": "string", "pattern": assistantReadRequestID.String(), "description": "Exact " + id + " identifier from the corresponding inventory."}
	}
	if p.Window {
		props["since"] = map[string]any{"type": "string", "pattern": assistantReadSince.String(), "description": "Lookback duration ending now, for example 24h. Use from/to for an absolute window."}
		for _, key := range []string{"from", "to"} {
			props[key] = map[string]any{"type": "string", "format": "date-time", "description": "RFC3339 " + key + " boundary for the report window."}
		}
		props["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 100, "description": "Maximum rows returned."}
	}
	params := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(p.IDs) > 0 {
		params["required"] = p.IDs
	}
	description := op.Summary + ". Returns bounded rows of " + strings.Join(slices.Sorted(maps.Keys(p.Columns)), ", ") + "."
	if slices.Contains(assistantAggregateReads, op.ID) {
		description += " The result includes the actual period and pagination.has_more."
		if domain == AdminGlobalDomain {
			description += " The report covers the global report scope."
		} else {
			description += " The report filters usage to the authorized project and environment before grouping."
		}
	}
	if op.ID == "getCallerQuota" {
		description += " For one exact caller ID. Each effective dimension has its own value, source and scope. A declared row reports configuration only."
	}
	if op.ID == "listPolicySets" {
		description += " Supply project to list distinct applicable rules from the active set, including wildcard and project environment domains."
	}
	return map[string]any{"type": "function", "function": map[string]any{"name": op.ID, "description": description, "parameters": params}}
}

func assistantReviewedGET(op Operation) bool {
	return op.Method == http.MethodGet && !op.SensitiveResponse && assistantRegistryReadOperation(op.ID)
}

func (s *Service) assistantReadAllowed(r *http.Request, sub adminAuthSubject, op Operation) bool {
	if op.ID == "listCallers" && s.configControlPlane == nil {
		return false
	}
	if strings.HasPrefix(op.HandlerKey, "admin.clients.") && s.adminClients == nil {
		return false
	}
	if op.Adapter == "reports" && s.usage == nil {
		return false
	}
	if op.Object == authzObjectSecurityReports && !s.cfg.Server.AdminReports.Security.Enabled {
		return false
	}
	global := false
	switch op.Domain {
	case AdminDomainGlobal, AdminDomainGlobalWildcard:
		global = true
	case AdminDomainCallerTarget:
		if op.ID != "listCallers" && op.ID != "getCallerQuota" {
			return false
		}
	case AdminDomainHandler, AdminDomainCredential, AdminDomainProjectEnvironment:
	default:
		return false
	}
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, global); denied {
		return false
	}
	for _, extra := range op.ExtraChecks {
		if extra.When != AdminCheckAlways {
			return false
		}
		if _, _, denied := s.reportsAuthorize(r, sub, extra.Object, extra.Action, global); denied {
			return false
		}
	}
	return true
}

func (p assistantReadProjection) arguments(raw json.RawMessage) (map[string]string, url.Values, error) {
	fields, err := assistantReadObject(raw)
	if err != nil || len(raw) > 512 {
		return nil, nil, errAssistantInput
	}
	ids := map[string]string{}
	for _, id := range slices.Concat(p.IDs, p.OptionalIDs) {
		if fields[id] == nil && slices.Contains(p.OptionalIDs, id) {
			continue
		}
		var v string
		if json.Unmarshal(fields[id], &v) != nil || !assistantReadRequestID.MatchString(v) || v == "." || v == ".." {
			return nil, nil, errAssistantInput
		}
		ids[id] = v
		delete(fields, id)
	}
	query := url.Values{}
	if len(fields) > 0 {
		if !p.Window {
			return nil, nil, errAssistantInput
		}
		window, _ := json.Marshal(fields)
		if !validReadWindow(window) {
			return nil, nil, errAssistantInput
		}
		for k, v := range fields {
			if k == "limit" {
				query.Set(k, string(v))
				continue
			}
			var text string
			if json.Unmarshal(v, &text) != nil {
				return nil, nil, errAssistantInput
			}
			query.Set(k, text)
		}
	}
	if p.Window && query.Get("limit") == "" {
		query.Set("limit", "25")
	}
	if v := ids["against"]; v != "" {
		query.Set("against", v)
	}
	return ids, query, nil
}

type assistantReadPage struct {
	HasMore *bool `json:"has_more"`
}

type assistantRegistryRows struct {
	Scope      map[string]string  `json:"scope,omitempty"`
	Period     *adminReportPeriod `json:"period,omitempty"`
	Pagination *assistantReadPage `json:"pagination,omitempty"`
	Rows       []map[string]any   `json:"rows"`
	Truncated  bool               `json:"truncated,omitempty"`
}

func (p assistantReadProjection) project(data []byte) (assistantRegistryRows, error) {
	result := assistantRegistryRows{Rows: []map[string]any{}}
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&doc) != nil {
		return result, errAssistantModel
	}
	items := []any{doc}
	if p.Root != "" {
		v, found := doc[p.Root]
		if !found {
			return result, errAssistantModel
		}
		switch rows := v.(type) {
		case []any:
			items = rows
		case map[string]any:
			items = []any{rows}
		case nil:
			return result, nil
		default:
			return result, errAssistantModel
		}
	}
	size := 64
	result.Truncated = len(items) > 100
	for _, item := range items[:min(100, len(items))] {
		row := map[string]any{}
		for _, field := range p.Fields {
			key := strings.TrimPrefix(field, "#")
			var v any = item
			for _, part := range strings.Split(key, ".") {
				m, _ := v.(map[string]any)
				v = m[part]
			}
			if strings.HasPrefix(field, "#") {
				if values, ok := v.([]any); ok {
					row[key+"Count"] = len(values)
				}
				continue
			}
			if _, leaf, nested := strings.Cut(key, "."); nested {
				key = leaf
			}
			switch cell := v.(type) {
			case string:
				if p.Columns[key] != "string" {
					return result, errAssistantModel
				}
				row[key] = assistantProjectedText(cell)
			case json.Number:
				if p.Columns[key] != "number" {
					return result, errAssistantModel
				}
				row[key] = cell
			case bool:
				if p.Columns[key] != "boolean" {
					return result, errAssistantModel
				}
				row[key] = cell
			}
		}
		if len(row) == 0 {
			return result, errAssistantModel
		}
		encoded, err := json.Marshal(row)
		if err != nil {
			return result, errAssistantModel
		}
		if size+len(encoded)+1 > assistantReadBytes {
			result.Truncated = true
			break
		}
		size += len(encoded) + 1
		result.Rows = append(result.Rows, row)
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > assistantReadBytes {
		return assistantRegistryRows{}, errAssistantModel
	}
	return result, nil
}

func (reader assistantReportReader) read(name, args string) (result string, readErr error) {
	s, r, sub := reader.service, reader.request, reader.subject
	op, ok := reader.allowed(name)
	status := 403
	reason := "assistant-read-denied"
	if ok {
		reason = "assistant-read-" + op.ID
	}
	defer func() { s.recordAdminSecurityAccess(r, sub, status, reason, op.Object, op.Action) }()
	if !ok {
		return "", errAssistantInput
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return "", errAssistantModel
	}
	projection := assistantReadProjections[name]
	raw := json.RawMessage(args)
	status = 400
	ids, query, err := projection.arguments(raw)
	if err != nil {
		return "", err
	}
	req := r.Clone(r.Context())
	req.Method, req.Body, req.ContentLength = http.MethodGet, http.NoBody, 0
	req.Header = make(http.Header)
	path := op.Path
	if op.Adapter == "reports" {
		path = op.LegacyPath
	}
	for key, id := range ids {
		req.SetPathValue(key, id)
		path = strings.ReplaceAll(path, "{"+key+"}", id)
	}
	req.URL = &url.URL{Path: path, RawQuery: query.Encode()}
	req.RequestURI = req.URL.RequestURI()
	status = 403
	target := sub
	if op.Domain == AdminDomainProjectEnvironment {
		requestedDomain := authzDomainForProjectEnvironment(normalizeAccountID(ids["project"]), normalizeAccountID(ids["environment"]))
		if sub.domain != AdminGlobalDomain && requestedDomain != sub.domain {
			return "", errAssistantInput
		}
		domain, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, req)
		if err != nil {
			return "", errAssistantModel
		}
		if domain == "" {
			return "", errAssistantInput
		}
		if domain != requestedDomain {
			return "", errAssistantInput
		}
		target.domain = domain
	}
	if !s.assistantReadAllowed(r, target, op) {
		return "", errAssistantInput
	}
	status = 503
	discard := httptest.NewRecorder()
	discard.Body = nil
	out := newAdminCaptureWriter(discard, nil, 1<<20)
	switch {
	case op.Adapter == "reports":
		if !s.cfg.Server.AdminReports.Enabled {
			return "", errAssistantModel
		}
		if sub.domain != AdminGlobalDomain {
			project, env := splitAuthzDomain(sub.domain)
			if project == "" || env == "" {
				return "", errAssistantInput
			}
		}
		s.serveAuthorizedAdminReport(out, req, "/admin/reports", strings.TrimPrefix(path, "/admin/reports"), sub, sub.domain == AdminGlobalDomain)
	case name == "listCallers":
		if s.configControlPlane == nil {
			return "", errAssistantModel
		}
		h := newCallerAdminHandler(CallerAdminDeps{DB: s.configControlPlane.WithContext(req.Context()), RuntimeScope: s.cfg.Server.ConfigSource.RuntimeScope, Authorize: func(r *http.Request, object, action string) bool {
			_, _, denied := s.reportsAuthorize(r, sub, object, action, false)
			return !denied
		}, AuthorizeDomain: func(r *http.Request, domain, object, action string) bool {
			if sub.domain != AdminGlobalDomain && sub.domain != domain {
				return false
			}
			scoped := sub
			scoped.domain = domain
			_, _, denied := s.reportsAuthorize(r, scoped, object, action, false)
			return !denied
		}})
		h.listWithDomainChecks(out, req, true)
	case name == "getCallerQuota":
		h := newConfigAdminHandler(ConfigAdminDeps{DB: s.configControlPlane, RuntimeScope: s.cfg.Server.ConfigSource.RuntimeScope, FileMode: s.configControlPlane == nil, CurrentConfig: func() *Config { return s.configSnapshot.Load() }, Authenticate: func(http.ResponseWriter, *http.Request) (adminAuthSubject, bool) { return sub, true }, Authorize: func(subject adminAuthSubject, perm string) bool {
			obj, act, ok := adminPermissionObjectAction(perm)
			_, _, denied := s.reportsAuthorize(req, subject, obj, act, false)
			return ok && !denied
		}})
		h.readCallerQuota(out, req, func(c CallerConfig) bool {
			domain := authzDomainForProjectEnvironment(c.Project, c.Environment)
			if sub.domain != AdminGlobalDomain && sub.domain != domain {
				return false
			}
			scoped := sub
			scoped.domain = domain
			_, _, denied := s.reportsAuthorize(req, scoped, op.Object, op.Action, false)
			return !denied
		})
	case strings.HasPrefix(op.HandlerKey, "admin.clients."):
		s.adminClientHandlers()[op.HandlerKey](out, req)
	case name == "getAdminMetrics":
		s.writeMetricsPayload(out, req, nil)
	case strings.HasPrefix(op.HandlerKey, "policy."):
		if s.usage == nil {
			return "", errAssistantModel
		}
		handler := newPolicyAdminHandlersWithAudit(s.usage, s.policyAdminDeps(), policyMutationAuditWriter)[op.HandlerKey]
		if handler == nil {
			return "", errAssistantModel
		}
		handler(out, req)
	default:
		global := op.Domain == AdminDomainGlobal || op.Domain == AdminDomainGlobalWildcard
		h := newConfigAdminHandler(ConfigAdminDeps{
			DB:             s.configControlPlane,
			RuntimeScope:   s.cfg.Server.ConfigSource.RuntimeScope,
			FileMode:       s.configControlPlane == nil,
			InstanceID:     s.configInstanceID,
			LoadedRevision: s.loadedConfigRevision,
			UsageDB:        s.usageDBHandle,
			CurrentConfig:  func() *Config { return s.configSnapshot.Load() },
			Authenticate:   func(http.ResponseWriter, *http.Request) (adminAuthSubject, bool) { return target, true },
			Authorize: func(subject adminAuthSubject, perm string) bool {
				obj, act, ok := adminPermissionObjectAction(perm)
				if !ok {
					return false
				}
				_, _, denied := s.reportsAuthorize(req, subject, obj, act, global)
				return !denied
			},
		})
		handler := h.handlerKeys()[op.HandlerKey]
		if handler == nil {
			return "", errAssistantModel
		}
		handler(out, req)
	}
	status = out.Status()
	if out.Status() != 200 {
		return "", errAssistantModel
	}
	status = 500
	if out.Overflowed() {
		return "", errAssistantModel
	}
	if name == "getAdminMetrics" {
		rows := assistantRegistryRows{Rows: []map[string]any{}}
		for _, line := range strings.Split(out.buffer.String(), "\n") {
			fields := strings.Fields(line)
			if len(fields) != 2 || !slices.Contains([]string{"metrum_ai_router_detector_dropped_total", "metrum_ai_router_detector_invalid_dropped_total", "metrum_ai_router_honeytoken_events_deduplicated_total"}, fields[0]) {
				continue
			}
			count, err := strconv.ParseUint(fields[1], 10, 64)
			if err != nil {
				return "", errAssistantModel
			}
			rows.Rows = append(rows.Rows, map[string]any{"metric": fields[0], "value": count})
		}
		data, err := json.Marshal(rows)
		if err != nil {
			return "", errAssistantModel
		}
		status = 200
		return string(data), nil
	}
	data := out.buffer.Bytes()
	switch name {
	case "getCallerQuota":
		data, err = assistantCallerQuotaRows(ids["id"], data)
	case "getAdminClient", "listAdminClients", "getAdminClientAccessReview":
		data, err = assistantClientRows(name, data)
	case "listProviders", "getProvider":
		data, err = assistantProviderRows(name, data)
		projection.Root = "rows"
	case "listModelCatalog", "listConfigGroups", "getConfigGroup":
		data, err = richCatalogRows(name, data)
		projection.Root = "rows"
	case "listPolicySets":
		if project := ids["project"]; project != "" {
			data, err = s.projectPolicyRules(reg, req, sub, project, data)
			projection.Root = "rows"
		}
	}
	if err != nil {
		return "", err
	}
	rows, err := projection.project(data)
	if err != nil {
		return "", err
	}
	if slices.Contains(assistantAggregateReads, name) {
		var metadata struct {
			Period     adminReportPeriod
			Pagination assistantReadPage
		}
		if json.Unmarshal(data, &metadata) != nil || metadata.Period.From == "" || metadata.Period.To == "" || metadata.Pagination.HasMore == nil {
			return "", errAssistantModel
		}
		rows.Period, rows.Pagination = &metadata.Period, &metadata.Pagination
		rows.Scope = map[string]string{"kind": "global"}
		if sub.domain != AdminGlobalDomain {
			project, environment := splitAuthzDomain(sub.domain)
			rows.Scope = map[string]string{"kind": "domain", "project": project, "environment": environment}
		}
	}
	encoded, err := json.Marshal(rows)
	if err != nil || len(encoded) > assistantReadBytes {
		return "", errAssistantModel
	}
	status = 200
	return string(encoded), nil
}
func assistantReadObject(raw []byte) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, errAssistantInput
	}
	fields := map[string]json.RawMessage{}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		if err != nil || !ok || len(fields) >= 8 || fields[name] != nil {
			return nil, errAssistantInput
		}
		var v json.RawMessage
		if err := d.Decode(&v); err != nil {
			return nil, errAssistantInput
		}
		fields[name] = v
	}
	if _, err := d.Token(); err != nil {
		return nil, errAssistantInput
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errAssistantInput
	}
	return fields, nil
}

var assistantReadSince = regexp.MustCompile(`^[1-9][0-9]{0,3}[mhd]$`)
var assistantReadRequestID = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)
var assistantReadTimestamp = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-][0-9]{2}:[0-9]{2})$`)

func assistantProjectedText(value string) string {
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

func validReadWindow(raw json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	var from, to time.Time
	for key, value := range fields {
		switch key {
		case "limit":
			var n int
			if json.Unmarshal(value, &n) != nil || n < 1 || n > 100 {
				return false
			}
		case "since":
			var v string
			if json.Unmarshal(value, &v) != nil || !assistantReadSince.MatchString(v) || fields["from"] != nil {
				return false
			}
		case "from", "to":
			var v string
			if json.Unmarshal(value, &v) != nil || !assistantReadTimestamp.MatchString(v) {
				return false
			}
			ts, err := time.Parse(time.RFC3339, v)
			if err != nil {
				return false
			}
			if key == "from" {
				from = ts
			} else {
				to = ts
			}
		default:
			return false
		}
	}
	return from.IsZero() || to.IsZero() || from.Before(to)
}

func assistantClientRows(name string, data []byte) ([]byte, error) {
	var doc struct {
		Clients []adminClient
		Client  adminClient
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil, errAssistantModel
	}
	if name == "getAdminClient" {
		doc.Clients = []adminClient{doc.Client}
	}
	rows := []map[string]any{}
	for _, c := range doc.Clients {
		if c.ID == "" {
			return nil, errAssistantModel
		}
		rows = append(rows, map[string]any{"id": c.ID, "kind": "client", "status": c.Status})
		for _, cred := range c.Credentials {
			row := map[string]any{"id": cred.ID, "kind": "credential", "owner": c.ID, "status": cred.Status}
			if !cred.ExpiresAt.IsZero() {
				row["expiry"] = cred.ExpiresAt.UTC().Format(time.RFC3339)
			}
			if cred.LastUsedAt != nil {
				row["lastUsed"] = cred.LastUsedAt.UTC().Format(time.RFC3339)
			}
			if name == "getAdminClientAccessReview" {
				var grants []string
				for _, grant := range cred.EffectiveGrants {
					if len(grant) == 4 {
						grants = append(grants, strings.Join(grant[1:], " "))
					}
				}
				row["permissions"] = strings.Join(grants, ", ")
			}
			rows = append(rows, row)
		}
	}
	return json.Marshal(map[string]any{"rows": rows})
}
