// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type assistantKeyContract struct {
	name, object, action, arg, description string
	global                                 bool
}

var callerQuotaNotFound = assistantToolError{"not-found", "No visible caller matched that exact ID. If listCallers is available, match the requested status, environment and project against its rows. Retry getCallerQuota with the unique matching row’s id. If several match, ask which caller ID the user means. If none match or listing is unavailable, ask for the exact caller ID."}

var assistantKeyContracts = []assistantKeyContract{
	{"listCallers", authzObjectAdminCallers, authzActionList, "", "Inference API-key directory. Lists caller IDs, owners, status, environment, project and the key’s configured model-group allowlist. The server default selects a model for an omitted model name and grants no group access.", false},
	{"getCallerQuota", authzObjectAdminQuotas, authzActionRead, "id", "Read one caller’s effective daily, monthly and lifetime policy by caller ID (id). For example, effective_quota.quota.month.requests is the monthly cap and effective_quota.origins[\"month.requests\"] gives its source and scope. Look up each requested dimension separately. For a descriptive reference or a not-found result, use listCallers to match status, environment and project. Retry with the matching row’s id, or ask which ID if several match.", false},
	{"listAdminClients", adminClientsObject, "list", "", "Administrative API-key directory. Lists administrative clients and each credential ID with its owner, status and UTC expiry.", true},
	{"getAdminClient", adminClientsObject, "get", "client", "Read the authoritative detail for a named administrative client. Its credential rows contain credential IDs, status, creation, expiration and last use in UTC when recorded. The client argument is the administrative client ID.", true},
	{"getAdminClientAccessReview", adminClientsObject, "review", "", "Review admin machine credentials and their effective permissions.", true},
}

func assistantKeyContractFor(name string) (assistantKeyContract, bool) {
	for _, c := range assistantKeyContracts {
		if c.name == name {
			return c, true
		}
	}
	return assistantKeyContract{}, false
}
func assistantKeyOperation(name string) bool { _, ok := assistantKeyContractFor(name); return ok }
func assistantKeyDefinitions() []map[string]any {
	defs := make([]map[string]any, 0, len(assistantKeyContracts))
	for _, c := range assistantKeyContracts {
		props := map[string]any{}
		schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
		if c.arg != "" {
			props[c.arg] = map[string]any{"type": "string", "minLength": 1, "maxLength": 128}
			schema["required"] = []string{c.arg}
		}
		defs = append(defs, map[string]any{"type": "function", "function": map[string]any{"name": c.name, "description": c.description, "parameters": schema}})
	}
	return defs
}

// These are the only fields that may cross either the browser or the model boundary.
type assistantKeyRow struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Owner       string `json:"owner"`
	Project     string `json:"project"`
	Environment string `json:"environment"`
	Status      string `json:"status"`
	Created     string `json:"created"`
	Expiry      string `json:"expiry"`
	LastUsed    string `json:"lastUsed"`
	Permissions string `json:"permissions"`
	Groups      string `json:"groups"`
	Honeytoken  *bool  `json:"honeytoken,omitempty"`
	Quota       string `json:"quota,omitempty"`
}
type assistantKeyResult struct {
	truncated      bool
	Rows           []assistantKeyRow    `json:"rows"`
	EffectiveQuota *ResolvedCallerQuota `json:"effective_quota,omitempty"`
}

const assistantKeyMaxRows = 100

func (c assistantKeyContract) parseArgs(raw json.RawMessage) (string, error) {
	if len(raw) > 1024 || !json.Valid(raw) {
		return "", invalidToolArgs
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	start, _ := d.Token()
	if start != json.Delim('{') {
		return "", invalidToolArgs
	}
	var id string
	if d.More() {
		key, _ := d.Token()
		if c.arg == "" || key != c.arg || d.Decode(&id) != nil || id == "" || len(id) > 128 || strings.TrimSpace(id) != id || d.More() {
			return "", invalidToolArgs
		}
	} else if c.arg != "" {
		return "", invalidToolArgs
	}
	return id, nil
}

func (s *Service) assistantKeyRead(r *http.Request, sub adminAuthSubject, name string, args json.RawMessage) (any, error) {
	c, ok := assistantKeyContractFor(name)
	if !ok {
		return nil, missingToolData
	}
	if sub.subject == "" || sub.domain == "" {
		return nil, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", false); denied {
		return nil, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, c.object, c.action, c.global); denied {
		return nil, forbiddenTool
	}
	id, err := c.parseArgs(args)
	if err != nil {
		return nil, err
	}
	var result assistantKeyResult
	if c.global {
		result, err = s.assistantClientKeyRows(r, name, id)
	} else {
		result, err = s.assistantCallerKeyRows(r, sub, c, id)
	}
	if err != nil {
		return nil, err
	}
	// The browser receives this projection directly, before the Pi transport filter.
	raw, err := json.Marshal(result)
	if err != nil || len(raw) > assistantModelBytes {
		return nil, unavailableTool
	}
	safe, err := assistantFilterText(string(raw))
	if err != nil {
		return nil, internalToolError
	}
	if err := json.Unmarshal([]byte(safe), &result); err != nil {
		return nil, internalToolError
	}
	return result, nil
}
func keyTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}
func keyField(v string) string {
	if len(v) > 512 {
		v = v[:512]
		for !utf8.ValidString(v) && len(v) > 0 {
			v = v[:len(v)-1]
		}
	}
	return v
}

// Describe the key allowlist only. Credential status and request policies
// can further restrict routing. Never infer group names from the model catalog.
func callerGroupSummary(caller callerAdminCallerView) string {
	if len(caller.Allow) > 0 {
		return keyField(strings.Join(caller.Allow, ", "))
	}
	if caller.canonicalHasGroups {
		return "Group access unverified (caller directory and active declaration disagree)"
	}
	return "No model groups granted by the caller key allowlist"
}

func (s *Service) assistantCallerKeyRows(r *http.Request, sub adminAuthSubject, c assistantKeyContract, id string) (assistantKeyResult, error) {
	result := assistantKeyResult{Rows: []assistantKeyRow{}}
	if c.name == "listCallers" {
		if s.configControlPlane == nil {
			return result, callerDirectoryFileMode
		}
		if s.cfg == nil {
			return result, callerDirectoryUnavailable
		}
		handler := newCallerAdminHandler(CallerAdminDeps{DB: s.configControlPlane.WithContext(r.Context()), RuntimeScope: s.cfg.Server.ConfigSource.RuntimeScope})
		callers, failure := handler.listCallers(func(domain string) bool {
			if sub.domain != AdminGlobalDomain && domain != sub.domain {
				return false
			}
			scoped := sub
			scoped.domain = domain
			_, _, denied := s.reportsAuthorize(r, scoped, c.object, c.action, false)
			return !denied
		}, true)
		if failure != nil {
			return result, callerDirectoryUnavailable
		}
		result.truncated = len(callers.Callers) > assistantKeyMaxRows
		for _, caller := range callers.Callers {
			row := assistantKeyRow{ID: keyField(caller.ID), Kind: "caller", Project: keyField(caller.Project), Environment: keyField(caller.Environment), Owner: keyField(caller.OwnerUser), Created: keyField(caller.TokenIssuedAt), Status: keyField(caller.Status), Groups: callerGroupSummary(caller)}
			scoped := sub
			scoped.domain = authzDomainForProjectEnvironment(caller.Project, caller.Environment)
			if _, _, denied := s.reportsAuthorize(r, scoped, authzObjectSecurityReports, authzActionRead, false); !denied {
				flag := caller.HoneytokenLabel != ""
				row.Honeytoken = &flag
			}
			var permissions []string
			if caller.MetricsAdmin {
				permissions = append(permissions, "metrics_admin")
			}
			if caller.ContentAdmin {
				permissions = append(permissions, "content_admin")
			}
			row.Permissions = strings.Join(permissions, ", ")
			result.Rows = append(result.Rows, row)
			if len(result.Rows) == assistantKeyMaxRows {
				break
			}
		}
		return result, nil
	}
	cfg, _, err := s.assistantQuotaConfig(r)
	if err != nil {
		return result, err
	}
	for _, caller := range cfg.Callers {
		if caller.ID != id || !s.assistantQuotaDomainAllows(r, sub, caller.Project, caller.Environment, c.object, c.action) {
			continue
		}

		effective, err := cfg.ResolveCallerQuota(caller)
		if err != nil {
			return result, quotaStatusUnavailable
		}
		result.EffectiveQuota = &effective
		result.Rows = append(result.Rows, assistantKeyRow{ID: keyField(id), Kind: "caller", Project: keyField(caller.Project), Environment: keyField(caller.Environment), Quota: assistantQuotaSummary(effective)})
		return result, nil
	}
	return result, callerQuotaNotFound
}

var callerDirectoryFileMode = assistantToolError{"unavailable", "This deployment uses file configuration. The caller directory requires database configuration."}
var clientDirectoryFileMode = assistantToolError{"unavailable", "This deployment uses file configuration. The admin client directory requires database configuration."}
var callerDirectoryUnavailable = assistantToolError{"unavailable", "The configured database could not supply a validated caller directory."}
var clientDirectoryUnavailable = assistantToolError{"unavailable", "The admin client directory store could not be opened or read. Check the database migrations."}

func (s *Service) assistantClientKeyRows(r *http.Request, name, id string) (assistantKeyResult, error) {
	result := assistantKeyResult{Rows: []assistantKeyRow{}}
	if s.configControlPlane == nil {
		return result, clientDirectoryFileMode
	}
	if s.adminClients == nil || s.adminClients.db == nil {
		return result, clientDirectoryUnavailable
	}
	var clients []adminClient
	var err error
	if name == "getAdminClient" {
		var client adminClient
		client, err = s.adminClients.get(r.Context(), id)
		clients = []adminClient{client}
	} else {
		clients, err = s.adminClients.list(r.Context())
	}
	if errors.Is(err, errAdminClientNotFound) {
		return result, missingToolData
	}
	if err != nil {
		return result, clientDirectoryUnavailable
	}
	if name == "getAdminClientAccessReview" {
		if err := applyAdminClientAccessReview(clients, time.Now().UTC(), s.adminClientGrantResolver()); err != nil {
			return result, assistantToolError{"unavailable", "The admin client access review is unavailable."}
		}
	}
	for _, client := range clients {
		if len(result.Rows) == assistantKeyMaxRows {
			result.truncated = true
			break
		}
		result.Rows = append(result.Rows, assistantKeyRow{ID: keyField(client.ID), Kind: "client", Status: client.Status, Created: keyTime(client.CreatedAt)})
		for _, cred := range client.Credentials {
			if len(result.Rows) == assistantKeyMaxRows {
				result.truncated = true
				return result, nil
			}
			row := assistantKeyRow{ID: keyField(cred.ID), Kind: "credential", Owner: keyField(client.ID), Status: cred.Status, Created: keyTime(cred.CreatedAt), Expiry: keyTime(cred.ExpiresAt)}
			if cred.LastUsedAt != nil {
				row.LastUsed = keyTime(*cred.LastUsedAt)
			}
			if name == "getAdminClientAccessReview" {
				var perms []string
				for _, grant := range cred.EffectiveGrants {
					if len(grant) == 4 {
						perms = append(perms, strings.Join(grant[1:4], " "))
					}
				}
				row.Permissions = keyField(strings.Join(perms, ", "))
			}
			result.Rows = append(result.Rows, row)
		}
	}
	return result, nil
}

// Inventory coverage is model context for the current run. The canonical rows
// and chart references remain projections of the individual source.
func (s *Service) addInventoryCoverage(r *http.Request, sub adminAuthSubject, offered map[string]bool, status map[string]string, name string, rows assistantKeyResult, fields map[string]json.RawMessage) {
	if name != "listCallers" && name != "listAdminClients" {
		return
	}
	status[name] = "read"
	if rows.truncated {
		status[name] = "truncated"
	}
	type source struct {
		Scope     string `json:"scope"`
		Operation string `json:"operation"`
		Status    string `json:"status"`
	}
	var sources []source
	complete := true
	for _, entry := range []source{{Scope: "inference_callers", Operation: "listCallers"}, {Scope: "administrative_clients_and_credentials", Operation: "listAdminClients"}} {
		if !offered[entry.Operation] {
			continue
		}
		c, _ := assistantKeyContractFor(entry.Operation)
		if _, _, denied := s.reportsAuthorize(r, sub, c.object, c.action, c.global); denied {
			continue
		}
		entry.Status = status[entry.Operation]
		if entry.Status == "" {
			entry.Status = "unread"
		}
		complete = complete && entry.Status == "read"
		sources = append(sources, entry)
	}
	if len(sources) > 0 {
		fields["inventory_coverage"], _ = json.Marshal(map[string]any{"inventory": "api_keys", "current_operation": name, "granted_sources": sources, "complete_for_granted_sources": complete})
	}
}
