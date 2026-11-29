// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"time"
)

func assistantIncidentOperation(name string) bool {
	switch name {
	case "getSecurityEvents", "listRequests", "getRequest":
		return true
	}
	return false
}

func assistantIncidentDefinitions() []map[string]any {
	var definitions []map[string]any
	for _, tool := range []struct{ name, description string }{
		{"getSecurityEvents", "Read scoped security events with UTC timestamp, HTTP status and outcome. Defaults to today since midnight UTC. Use from/to RFC3339 timestamps or a relative since window. Returns at most 100 recent events."},
		{"listRequests", "List recent requests visible to the operator. Returns request IDs, UTC timestamps, HTTP status, latency in milliseconds and tokens. Use from/to RFC3339 timestamps or a relative since window."},
		{"getRequest", "Read one visible request by its exact request ID. Returns UTC timestamp, HTTP status, latency in milliseconds and tokens."},
	} {
		props := map[string]any{}
		schema := map[string]any{"type": "object", "additionalProperties": false, "properties": props}
		if tool.name == "getRequest" {
			props["request_id"] = map[string]any{"type": "string", "pattern": visualRequestID.String()}
			schema["required"] = []string{"request_id"}
		} else {
			props["since"] = map[string]any{"type": "string", "pattern": visualSince.String()}
			props["from"] = map[string]any{"type": "string", "format": "date-time"}
			props["to"] = map[string]any{"type": "string", "format": "date-time"}
			props["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 100}
		}
		definitions = append(definitions, map[string]any{"type": "function", "function": map[string]any{
			"name": tool.name, "description": tool.description, "parameters": schema,
		}})
	}
	return definitions
}

func (s *Service) assistantIncidentRead(r *http.Request, sub adminAuthSubject, name string, args json.RawMessage) (any, error) {
	if !assistantIncidentOperation(name) {
		return nil, missingToolData
	}
	global := sub.domain == AdminGlobalDomain
	project, env := splitAuthzDomain(sub.domain)
	if sub.subject == "" || (!global && (project == "" || env == "")) {
		return nil, forbiddenTool
	}
	if status, _, denied := s.reportsAuthorize(r, sub, "admin:assistant", "use", global); denied {
		return nil, assistantToolHTTPError(status)
	}
	object, action, _ := sandboxPermission(name)
	if status, _, denied := s.reportsAuthorize(r, sub, object, action, global); denied {
		return nil, assistantToolHTTPError(status)
	}
	validated, err := visualSourceArgs(name, string(args))
	if err != nil {
		return nil, invalidToolArgs
	}
	cfg := s.cfg.Server.AdminReports
	if !cfg.Enabled || s.usage == nil || (name == "getSecurityEvents" && !cfg.Security.Enabled) {
		return nil, unavailableTool
	}
	// Use the sandbox's validated list contract and honor smaller deployment caps.
	// An explicit window always takes precedence over the security calendar-day default.
	if name != "getRequest" {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal([]byte(validated), &fields); err != nil {
			return nil, invalidToolArgs
		}
		defaultLimit := 20
		if name == "getSecurityEvents" {
			defaultLimit = 100
			if fields["from"] == nil && fields["to"] == nil && fields["since"] == nil {
				fields["from"], _ = json.Marshal(time.Now().UTC().Truncate(24 * time.Hour).Format(time.RFC3339))
			}
		}
		if fields["limit"] == nil {
			fields["limit"], _ = json.Marshal(min(defaultLimit, cfg.MaxRows))
		}
		args, err = json.Marshal(fields)
		if err != nil {
			return nil, internalToolError
		}
	}
	result, status := s.sandboxReadResult(r, sub, global, name, args)
	if status != http.StatusOK {
		return nil, assistantToolHTTPError(status)
	}
	return result, nil
}
