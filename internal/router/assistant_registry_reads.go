// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

//go:embed admindist/web/src/sandbox/registry.json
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

func (p assistantReadProjection) definition(op Operation) map[string]any {
	props := map[string]any{}
	for _, id := range slices.Concat(p.IDs, p.OptionalIDs) {
		props[id] = map[string]any{"type": "string", "pattern": visualRequestID.String(), "description": "Exact " + id + " identifier supplied by the user or returned by an authorized inventory."}
	}
	if p.Window {
		props["since"] = map[string]any{"type": "string", "pattern": visualSince.String(), "description": "Lookback duration ending now, for example 24h. Use from/to for an absolute window."}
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
	if op.ID == "simulatePolicySet" {
		description += " Supply the exact Casbin object and action to evaluate for your own console principal."
	}
	if op.ID == "listPolicySets" {
		description += " Supply project to list distinct applicable rules from the active set, including wildcard and project environment domains."
	}
	return map[string]any{"type": "function", "function": map[string]any{"name": op.ID, "description": description, "parameters": params}}
}

func (s *Service) assistantRegistryReadDefinitions(r *http.Request, sub adminAuthSubject) []map[string]any {
	reg, err := s.adminV1ProductionRegistry()
	if err != nil || sub.subject == "" || sub.domain == "" {
		return nil
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return nil
	}
	var defs []map[string]any
	lists := map[string]map[string]any{}
	details := map[string]string{}
	for _, op := range reg.Operations() {
		p, ok := assistantReadProjections[op.ID]
		if !ok || !assistantReviewedRead(op) || !s.assistantReadAllowed(r, sub, op) {
			continue
		}
		if policyPreviewRead(op) || adminKeyRead(op) {
			if _, bound := s.consoleSessionBinding(r, sub); !bound || s.consoleAdminMux == nil {
				continue
			}
		}
		def := p.definition(op)
		fn := def["function"].(map[string]any)
		if strings.HasPrefix(op.ID, "list") {
			lists[op.Path] = fn
		}
		if strings.HasPrefix(op.ID, "get") && len(p.IDs) == 1 {
			if collection, ok := strings.CutSuffix(op.Path, "/{"+p.IDs[0]+"}"); ok {
				details[collection] = op.ID
				fn["description"] = fn["description"].(string) + " For a known identifier, read this record directly without listing the collection."
			}
		}
		defs = append(defs, def)
	}
	for path, fn := range lists {
		if detail := details[path]; detail != "" {
			fn["description"] = fn["description"].(string) + " Use this collection to browse or find identifiers. For one identified record, use " + detail + "."
		}
	}
	return defs
}

func assistantReviewedRead(op Operation) bool {
	return (op.Method == http.MethodGet || policyPreviewRead(op)) && !op.SensitiveResponse && assistantOperationPolicies[op.ID].Class == assistantRead
}

func (s *Service) assistantReadAllowed(r *http.Request, sub adminAuthSubject, op Operation) bool {
	if op.Domain == AdminDomainProject && strings.Contains(sub.domain, "/") {
		return false
	}
	global := false
	switch op.Domain {
	case AdminDomainGlobal, AdminDomainGlobalWildcard:
		global = true
	case AdminDomainHandler, AdminDomainCredential, AdminDomainProject, AdminDomainProjectEnvironment:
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
	fields, err := visualObject(raw)
	if err != nil || len(raw) > 512 {
		return nil, nil, invalidToolArgs
	}
	ids := map[string]string{}
	for _, id := range slices.Concat(p.IDs, p.OptionalIDs) {
		if fields[id] == nil && slices.Contains(p.OptionalIDs, id) {
			continue
		}
		var v string
		if json.Unmarshal(fields[id], &v) != nil || !visualRequestID.MatchString(v) || v == "." || v == ".." {
			return nil, nil, invalidToolArgs
		}
		ids[id] = v
		delete(fields, id)
	}
	query := url.Values{}
	if len(fields) > 0 {
		if !p.Window {
			return nil, nil, invalidToolArgs
		}
		window, _ := json.Marshal(fields)
		if _, err := visualSourceArgs("listRequests", string(window)); err != nil {
			return nil, nil, invalidToolArgs
		}
		for k, v := range fields {
			if k == "limit" {
				query.Set(k, string(v))
				continue
			}
			var text string
			if json.Unmarshal(v, &text) != nil {
				return nil, nil, invalidToolArgs
			}
			query.Set(k, text)
		}
	}
	if v := ids["against"]; v != "" {
		query.Set("against", v)
	}
	return ids, query, nil
}

type assistantRegistryRows struct {
	Rows []map[string]any `json:"rows"`
}

func (p assistantReadProjection) project(data []byte) (assistantRegistryRows, error) {
	result := assistantRegistryRows{Rows: []map[string]any{}}
	var doc map[string]any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if decoder.Decode(&doc) != nil {
		return result, unavailableTool
	}
	items := []any{doc}
	if p.Root != "" {
		v, found := doc[p.Root]
		if !found {
			return result, unavailableTool
		}
		switch rows := v.(type) {
		case []any:
			items = rows
		case map[string]any:
			items = []any{rows}
		case nil:
			return result, nil
		default:
			return result, unavailableTool
		}
	}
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
					return result, unavailableTool
				}
				row[key] = sandboxText(cell)
			case json.Number:
				if p.Columns[key] != "number" {
					return result, unavailableTool
				}
				row[key] = cell
			case bool:
				if p.Columns[key] != "boolean" {
					return result, unavailableTool
				}
				row[key] = cell
			}
		}
		if len(row) == 0 {
			return result, unavailableTool
		}
		result.Rows = append(result.Rows, row)
	}
	data, err := json.Marshal(result)
	if err != nil || len(data) > sandboxResultBytes {
		return assistantRegistryRows{}, unavailableTool
	}
	return result, nil
}

func (s *Service) assistantRegistryRead(r *http.Request, sub adminAuthSubject, name string, raw json.RawMessage) (result any, readErr error) {
	projection, ok := assistantReadProjections[name]
	if !ok {
		return nil, missingToolData
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return nil, unavailableTool
	}
	op, ok := reg.Lookup(name)
	if !ok || !assistantReviewedRead(op) {
		return nil, missingToolData
	}
	defer func() {
		s.recordAdminSecurityAccess(r, sub, assistantSandboxStatus(readErr), "assistant-read-"+op.ID, op.Object, op.Action)
	}()
	if sub.subject == "" || sub.domain == "" {
		return nil, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return nil, forbiddenTool
	}
	ids, query, err := projection.arguments(raw)
	if err != nil {
		return nil, err
	}
	if policyPreviewRead(op) || adminKeyRead(op) {
		return s.assistantMountedRead(r, sub, op, ids, projection)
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
	target := sub
	if op.Domain == AdminDomainProject || op.Domain == AdminDomainProjectEnvironment {
		requestedDomain := authzDomainForProjectEnvironment(normalizeAccountID(ids["project"]), normalizeAccountID(ids["environment"]))
		if sub.domain != AdminGlobalDomain && requestedDomain != sub.domain {
			return nil, forbiddenTool
		}
		domain, err := AdminV1CallerResourceDomain(s.configControlPlane, s.cfg.Server.ConfigSource.RuntimeScope, req)
		if err != nil {
			return nil, unavailableTool
		}
		if domain == "" {
			return nil, missingToolData
		}
		if domain != requestedDomain {
			return nil, forbiddenTool
		}
		target.domain = domain
	}
	if !s.assistantReadAllowed(r, target, op) {
		return nil, forbiddenTool
	}
	if s.assistantSourceDisabled(name) {
		return nil, unavailableTool
	}
	discard := httptest.NewRecorder()
	discard.Body = nil
	out := newAdminCaptureWriter(discard, nil, 1<<20)
	switch {
	case op.Adapter == "reports":
		if !s.cfg.Server.AdminReports.Enabled {
			return nil, unavailableTool
		}
		if sub.domain != AdminGlobalDomain {
			project, env := splitAuthzDomain(sub.domain)
			if project == "" || env == "" {
				return nil, forbiddenTool
			}
		}
		s.serveAuthorizedAdminReport(out, req, "/admin/reports", strings.TrimPrefix(path, "/admin/reports"), sub, sub.domain == AdminGlobalDomain)
	case name == "getAdminMetrics":
		s.writeMetricsPayload(out, req, nil)
	case strings.HasPrefix(op.HandlerKey, "policy."):
		if s.usage == nil {
			return nil, unavailableTool
		}
		handler := newPolicyAdminHandlersWithAudit(s.usage, s.policyAdminDeps(), policyMutationAuditWriter)[op.HandlerKey]
		if handler == nil {
			return nil, unavailableTool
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
			return nil, unavailableTool
		}
		handler(out, req)
	}
	if out.Status() != 200 {
		return nil, assistantToolHTTPError(out.Status())
	}
	if out.Overflowed() {
		return nil, unavailableTool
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
				return nil, unavailableTool
			}
			rows.Rows = append(rows.Rows, map[string]any{"metric": fields[0], "value": count})
		}
		return rows, nil
	}
	data := out.buffer.Bytes()
	switch name {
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
		return nil, err
	}
	return projection.project(data)
}
