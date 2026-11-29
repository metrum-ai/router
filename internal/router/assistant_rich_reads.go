// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
)

// Expand the already-authorized handler response, preserving target order and
// JSON number precision. Only manifest columns survive the final projection.
func richCatalogRows(name string, data []byte) ([]byte, error) {
	var doc map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if d.Decode(&doc) != nil {
		return nil, errAssistantModel
	}
	rows := []map[string]any{}
	if name == "listModelCatalog" {
		items, ok := doc["models"].([]any)
		if !ok {
			return nil, errAssistantModel
		}
		for _, item := range items {
			row, ok := item.(map[string]any)
			if !ok {
				return nil, errAssistantModel
			}
			model, ok := row["model"].(map[string]any)
			if !ok {
				return nil, errAssistantModel
			}
			reasoning, _ := model["reasoning"].(map[string]any)
			supported, _ := reasoning["supported"].(bool)
			mode, _ := reasoning["mode"].(string)
			control, _ := reasoning["control"].(string)
			row["reasoningSupported"], row["reasoningMode"], row["reasoningControl"] = supported, mode, control
			row["upstreamModel"] = model["model"]
			for _, price := range []string{"inputPricePerMillionUsd", "outputPricePerMillionUsd", "cachedInputPricePerMillionUsd", "cacheWritePricePerMillionUsd", "contextTokens"} {
				row[price] = model[price]
			}
			rows = append(rows, row)
		}
	} else {
		items := []any{doc}
		if name == "listConfigGroups" {
			var ok bool
			items, ok = doc["groups"].([]any)
			if !ok {
				return nil, errAssistantModel
			}
		}
		for _, item := range items {
			group, ok := item.(map[string]any)
			if !ok {
				return nil, errAssistantModel
			}
			targets, ok := group["targets"].([]any)
			if !ok {
				return nil, errAssistantModel
			}
			if len(targets) == 0 {
				group["targetsCount"] = 0
				rows = append(rows, group)
			}
			for i, item := range targets {
				target, ok := item.(map[string]any)
				if !ok {
					return nil, errAssistantModel
				}
				ref := target["model_ref"]
				if ref == nil || ref == "" {
					ref = target["model"]
				}
				row := map[string]any{"name": group["name"], "strategy": group["strategy"], "revision": group["revision"], "targetsCount": len(targets), "position": i + 1, "provider": target["provider"], "model_ref": ref, "weight": target["weight"]}
				rows = append(rows, row)
			}
		}
	}
	return json.Marshal(map[string]any{"rows": rows})
}

func (s *Service) projectPolicyRules(reg *AdminV1Registry, r *http.Request, sub adminAuthSubject, project string, data []byte) ([]byte, error) {
	op, ok := reg.Lookup("getPolicySet")
	if !ok || !assistantReviewedGET(op) || !s.assistantReadAllowed(r, sub, op) {
		return nil, errAssistantInput
	}
	var list policySetListDocument
	if json.Unmarshal(data, &list) != nil {
		return nil, errAssistantModel
	}
	// A sorted listing can put the active set beyond the first page. The
	// runtime pointer is revision-bound; the detail read below verifies it.
	if len(list.Items) >= 100 {
		var state policyMutationRevision
		if err := s.usage.db.WithContext(r.Context()).First(&state, 1).Error; err != nil || state.Revision != list.Revision {
			return nil, errAssistantModel
		}
		if state.ActiveSetID != "" {
			list.Items = []policySetSummary{{ID: state.ActiveSetID, Status: "active"}}
		} else {
			return nil, errAssistantModel
		}
	}
	for _, set := range list.Items {
		if set.Status != "active" {
			continue
		}
		req := r.Clone(r.Context())
		req.SetPathValue("set_id", set.ID)
		discard := httptest.NewRecorder()
		discard.Body = nil
		out := newAdminCaptureWriter(discard, nil, 1<<20)
		(&policyAdminHandler{store: s.usage}).get(out, req)
		if out.Status() != 200 || out.Overflowed() {
			return nil, errAssistantModel
		}
		var doc policySetDocument
		if json.Unmarshal(out.buffer.Bytes(), &doc) != nil || doc.ID != set.ID || doc.Status != "active" || doc.Revision != list.Revision {
			return nil, errAssistantModel
		}
		rows := []map[string]any{}
		seen := map[[3]string]bool{}
		for _, rule := range doc.Rules {
			if rule.Domain != "*" && rule.Domain != project && !strings.HasPrefix(rule.Domain, project+"/") {
				continue
			}
			key := [3]string{rule.Domain, rule.Object, rule.Action}
			if seen[key] {
				continue
			}
			seen[key] = true
			rows = append(rows, map[string]any{"id": doc.ID, "name": doc.Name, "version": doc.Version, "status": doc.Status, "domain": rule.Domain, "object": rule.Object, "action": rule.Action})
		}
		return json.Marshal(map[string]any{"rows": rows})
	}
	return []byte(`{"rows":[]}`), nil
}
