// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

func providerFormURL(value string) bool {
	u, err := url.Parse(value)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil && !strings.ContainsAny(value, "?#%\\") && !jsonContainsSecretShape(value)
}

func providerFormField(op Operation, name string) (assistantFormField, bool) {
	f := assistantFormField{Name: name, Required: true, Type: "text"}
	t, ok := inputRequestType(op, name)
	if !ok || t.Kind() != reflect.String {
		return f, false
	}
	switch name {
	case "api_key_env":
		f.Label = "Credential environment variable"
	case "base_url":
		f.Label = "Provider base URL"
	case "dialect":
		f.Label = "Provider dialect"
		f.Type = "single-choice"
		f.Choices = []string{"openai", "openai-chat", "openai-responses", "anthropic", "gemini-generate-content", "replicate"}
	default:
		return f, false
	}
	return f, true
}

func providerFormBody(op Operation, raw json.RawMessage) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if len(raw) > 8192 || json.Unmarshal(raw, &fields) != nil || (op.ID == "putProvider" && fields["api_key_env"] == nil) || (op.ID == "validateProvider" && (fields["base_url"] == nil || fields["dialect"] == nil)) {
		return nil, false
	}
	for name, data := range fields {
		f, ok := providerFormField(op, name)
		if !ok {
			return nil, false
		}
		if _, code := f.value(data); code != "" {
			return nil, false
		}
	}
	body, err := json.Marshal(fields)
	return body, err == nil
}

func (s *Service) providerInputSchema(r *http.Request, sub adminAuthSubject, operation string, params map[string]string, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	var schema assistantFormSchema
	if !validInputParams(operation, params) || len(suggestions) > 0 || len(fields) > 3 || (operation == "putProvider" && !slices.Contains(fields, "api_key_env")) || (operation == "validateProvider" && (!slices.Contains(fields, "base_url") || !slices.Contains(fields, "dialect"))) {
		return schema, invalidToolArgs
	}
	reg, err := s.adminV1ProductionRegistry()
	if err != nil {
		return schema, unavailableTool
	}
	op, ok := reg.Lookup(operation)
	if !ok || op.Domain != AdminDomainGlobal || len(op.ExtraChecks) != 0 || assistantOperationPolicies[op.ID].Class != assistantPropose {
		return schema, forbiddenTool
	}
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, op.Action, true); denied {
		return schema, forbiddenTool
	}
	var existing ProviderConfig
	if _, _, denied := s.reportsAuthorize(r, sub, op.Object, authzActionRead, true); !denied {
		cfg, _, err := s.assistantQuotaConfig(r)
		if err != nil {
			return schema, unavailableTool
		}
		var found bool
		existing, found = cfg.Provider[params["provider"]]
		if !found && (!slices.Contains(fields, "base_url") || !slices.Contains(fields, "dialect")) {
			return schema, invalidToolArgs
		}
	}
	seen := map[string]bool{}
	schema.operation = op
	for _, name := range fields {
		f, ok := providerFormField(op, name)
		if !ok || seen[name] {
			return assistantFormSchema{}, invalidToolArgs
		}
		seen[name] = true
		var prefill string
		switch name {
		case "base_url":
			prefill = existing.BaseURL
		case "dialect":
			prefill = normalizeDialect(existing.Dialect)
		}
		if prefill != "" {
			raw, _ := json.Marshal(prefill)
			if _, code := f.value(raw); code == "" {
				f.Prefill = prefill
			}
		}
		schema.Fields = append(schema.Fields, f)
	}
	return schema, nil
}

// Modify the unexpanded canonical document inside the admin revision transaction.
// Re-encoding Config would materialize defaults throughout unrelated resources.
func patchProviderReference(raw []byte, name string, body adminProviderWriteRequest) ([]byte, *Config, error) {
	return patchProviderReferenceMode(raw, name, body, false)
}

func patchProviderReferenceMode(raw []byte, name string, body adminProviderWriteRequest, existingOnly bool) ([]byte, *Config, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	if doc == nil {
		return nil, nil, configAdminError(http.StatusUnprocessableEntity, "config-invalid", "the active configuration is invalid")
	}
	if doc["providers"] == nil {
		doc["providers"] = map[string]any{}
	}
	providers, ok := doc["providers"].(map[string]any)
	if !ok {
		return nil, nil, configAdminError(http.StatusUnprocessableEntity, "config-invalid", "the active provider configuration is invalid")
	}
	provider, ok := providers[name].(map[string]any)
	if !ok && existingOnly {
		return nil, nil, configAdminError(http.StatusNotFound, "provider-not-found", "provider is not in the active configuration")
	}
	if !ok {
		provider = map[string]any{}
		providers[name] = provider
	}
	delete(provider, "api_key")
	provider["api_key_env"] = body.APIKeyEnv
	if body.BaseURL != "" {
		provider["base_url"] = body.BaseURL
	}
	if body.Dialect != "" {
		provider["dialect"] = body.Dialect
	}
	patched, err := yaml.Marshal(doc)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := validateAdminDocument(patched)
	if err != nil {
		return nil, nil, configAdminError(http.StatusUnprocessableEntity, "config-invalid", "the proposed provider is invalid")
	}
	return patched, cfg, nil
}
