// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

type assistantKeyContract struct {
	name, object, action, arg, description string
	global                                 bool
}

var assistantKeyContracts = []assistantKeyContract{
	{"listCallers", authzObjectAdminCallers, authzActionList, "", "List caller API key metadata and allowed model groups in your domain.", false},
	{"getCallerQuota", authzObjectAdminQuotas, authzActionRead, "id", "Read the configured daily, monthly and lifetime quota limits for one caller ID.", false},
	{"listAdminClients", adminClientsObject, "list", "", "List registered admin machine clients and their credential metadata.", true},
	{"getAdminClient", adminClientsObject, "get", "client", "Read one admin machine client and its credential metadata by client ID.", true},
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
	Honeytoken  bool   `json:"honeytoken"`
	Quota       string `json:"quota,omitempty"`
}
type assistantKeyResult struct {
	Rows []assistantKeyRow `json:"rows"`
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
func (s *Service) assistantCallerKeyRows(r *http.Request, sub adminAuthSubject, c assistantKeyContract, id string) (assistantKeyResult, error) {
	result := assistantKeyResult{Rows: []assistantKeyRow{}}
	if s.configSnapshot == nil {
		return result, unavailableTool
	}
	cfg := s.configSnapshot.Load()
	if cfg == nil {
		return result, unavailableTool
	}
	for _, caller := range cfg.Callers {
		if id != "" && id != caller.ID {
			continue
		}
		domain := authzDomainForProjectEnvironment(caller.Project, caller.Environment)
		if sub.domain != AdminGlobalDomain && sub.domain != domain {
			continue
		}
		scoped := sub
		scoped.domain = domain
		if _, _, denied := s.reportsAuthorize(r, scoped, c.object, c.action, false); denied {
			continue
		}
		row := assistantKeyRow{ID: keyField(caller.ID), Kind: "caller", Project: keyField(caller.Project), Environment: keyField(caller.Environment)}
		if c.name == "getCallerQuota" {
			q := caller.Quota
			row.Quota = fmt.Sprintf("Daily: %d requests, %d tokens; monthly: %d requests, %d tokens; lifetime: %d tokens; quota soft threshold: %d%%; lifetime soft threshold: %d%%.", q.Day.Requests, q.Day.Tokens, q.Month.Requests, q.Month.Tokens, caller.Key.LifetimeTokens, q.SoftPct, caller.Key.SoftPct)
		} else {
			row.Owner = keyField(callerUser(caller))
			row.Status = normalizeStatusDefault(caller.Status)
			row.Created = keyField(caller.TokenIssuedAt)
			row.Groups = keyField(strings.Join(caller.Allow, ", "))
			row.Honeytoken = caller.Honeytoken != nil
			var permissions []string
			if caller.MetricsAdmin {
				permissions = append(permissions, "metrics_admin")
			}
			if caller.ContentAdmin {
				permissions = append(permissions, "content_admin")
			}
			row.Permissions = strings.Join(permissions, ", ")
		}
		result.Rows = append(result.Rows, row)
		if len(result.Rows) == assistantKeyMaxRows {
			break
		}
	}
	if id != "" && len(result.Rows) == 0 {
		return result, missingToolData
	}
	return result, nil
}

func (s *Service) assistantClientKeyRows(r *http.Request, name, id string) (assistantKeyResult, error) {
	result := assistantKeyResult{Rows: []assistantKeyRow{}}
	if s.adminClients == nil || s.adminClients.db == nil {
		return result, unavailableTool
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
		return result, unavailableTool
	}
	now := time.Now()
	for _, client := range clients {
		result.Rows = append(result.Rows, assistantKeyRow{ID: keyField(client.ID), Kind: "client", Status: client.Status, Created: keyTime(client.CreatedAt)})
		if len(result.Rows) == assistantKeyMaxRows {
			break
		}
		for _, cred := range client.Credentials {
			row := assistantKeyRow{ID: keyField(cred.ID), Kind: "credential", Owner: keyField(client.ID), Status: cred.Status, Created: keyTime(cred.CreatedAt), Expiry: keyTime(cred.ExpiresAt)}
			if cred.LastUsedAt != nil {
				row.LastUsed = keyTime(*cred.LastUsedAt)
			}
			if name == "getAdminClientAccessReview" && client.Status == "active" && cred.Status == "active" && cred.ExpiresAt.After(now) {
				generation := s.machineGeneration.Load()
				if generation == nil || generation.authorizer == nil || generation.authorizer.enforcer == nil {
					return assistantKeyResult{}, unavailableTool
				}
				grants, err := adminImplicitPermissionsAcrossDomains(generation.authorizer.enforcer, cred.Subject)
				if err != nil {
					return assistantKeyResult{}, unavailableTool
				}
				var perms []string
				for _, grant := range grants {
					if len(grant) == 4 {
						perms = append(perms, strings.Join(grant[1:4], " "))
					}
				}
				row.Permissions = keyField(strings.Join(perms, ", "))
			}
			result.Rows = append(result.Rows, row)
			if len(result.Rows) == assistantKeyMaxRows {
				return result, nil
			}
		}
	}
	return result, nil
}
