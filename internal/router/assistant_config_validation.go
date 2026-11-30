// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
)

func (s *Service) validationTargetSchema(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry, op Operation, params map[string]string, fields []string, suggestions map[string]json.RawMessage) (assistantFormSchema, error) {
	schema := assistantFormSchema{operation: op}
	if !slices.Equal(fields, []string{"targets"}) || len(suggestions) > 1 {
		return schema, invalidToolArgs
	}
	if _, _, err := s.inputTarget(r, sub, assistantInputRequest{Operation: op.ID, Params: params}); err != nil {
		return schema, err
	}
	if !s.validationCatalogAllowed(r, sub, reg) {
		return schema, forbiddenTool
	}
	cfg, _, err := s.assistantQuotaConfig(r)
	if err != nil {
		return schema, unavailableTool
	}
	f := assistantFormField{Name: "targets", Type: "multi-choice", Label: "targets", Required: true}
	for provider, p := range cfg.Provider {
		if !validCatalogSegment(provider) {
			continue
		}
		for ref := range p.Models {
			if validCatalogSegment(ref) && len(provider)+len(ref)+1 <= 256 {
				f.Choices = append(f.Choices, provider+"/"+ref)
				if len(f.Choices) > 1024 {
					return schema, unavailableTool
				}
			}
		}
	}
	if len(f.Choices) == 0 {
		return schema, unavailableTool
	}
	slices.Sort(f.Choices)
	for k, raw := range suggestions {
		if k != f.Name {
			return schema, invalidToolArgs
		}
		if _, code := f.value(raw); code != "" {
			return schema, invalidToolArgs
		}
		f.Suggestion = slices.Clone(raw)
	}
	schema.Fields = []assistantFormField{f}
	return schema, nil
}

func validCatalogSegment(value string) bool {
	return consoleResourceID.MatchString(value) && !strings.HasPrefix(value, "sk-") && !strings.HasPrefix(value, "rtr_") && !jsonContainsSecretShape(value)
}

func (s *Service) validationCatalogAllowed(r *http.Request, sub adminAuthSubject, reg *AdminV1Registry) bool {
	read, ok := reg.Lookup("listModelCatalog")
	if !ok {
		return false
	}
	_, _, denied := s.reportsAuthorize(r, sub, read.Object, read.Action, true)
	return !denied
}

type validationCatalogTarget struct {
	Provider string `json:"provider"`
	ModelRef string `json:"model_ref"`
}

func validationTargetsBody(raw json.RawMessage) (json.RawMessage, bool) {
	var body struct {
		Targets []validationCatalogTarget `json:"targets"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if len(raw) > 16384 || d.Decode(&body) != nil || d.Decode(&struct{}{}) != io.EOF || len(body.Targets) == 0 || len(body.Targets) > maxAdminGroupTargets {
		return nil, false
	}
	for _, target := range body.Targets {
		if !validCatalogSegment(target.Provider) || !validCatalogSegment(target.ModelRef) {
			return nil, false
		}
	}
	result, err := json.Marshal(body)
	return result, err == nil
}
