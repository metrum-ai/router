// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
)

type configGroupPut struct {
	Strategy         *string           `json:"strategy,omitempty"`
	AttemptTimeoutMS *int              `json:"attempt_timeout_ms,omitempty"`
	Targets          []GroupTargetSpec `json:"targets,omitempty"`
}

func groupReferenced(cfg *Config, name string) bool {
	if cfg.Server.DefaultModelGroup == name || slices.Contains(cfg.Server.ResponsesAffinity.EnabledGroups, name) {
		return true
	}
	for _, caller := range cfg.Callers {
		if slices.Contains(caller.Allow, name) {
			return true
		}
	}
	for _, p := range cfg.MCP.Policies {
		if p.ModelGroup == name {
			return true
		}
	}
	for _, p := range cfg.Server.ExperimentProfiles {
		if slices.Contains(p.Groups, name) {
			return true
		}
	}
	for _, c := range cfg.Server.Hierarchy.Parent.Children {
		if slices.Contains(c.AllowedGroups, name) {
			return true
		}
	}
	for _, i := range cfg.Security.TokenExchange.Issuers {
		for _, s := range i.Subjects {
			if slices.Contains(s.AllowedGroups, name) {
				return true
			}
		}
	}
	return false
}

func (h *configAdminHandler) handleGroupMutation(w http.ResponseWriter, r *http.Request) {
	subject, ok := h.authenticate(w, r)
	if !ok || !h.authorize(w, r, subject, adminPermissionConfigWrite) || !h.writeGate(w) {
		return
	}
	name := r.PathValue("group")
	if strings.TrimSpace(name) == "" || strings.ContainsAny(name, "/\r\n") {
		writeConfigAdminError(w, 400, "invalid-group", "invalid group name")
		return
	}
	put := r.Method == http.MethodPut
	var body configGroupPut
	if put && !decodeConfigAdminBody(w, r, &body) {
		return
	}
	rev, valid := parseIfMatch(r)
	if !valid || rev == nil {
		writeConfigAdminError(w, 400, "config-invalid-request", "If-Match revision is required")
		return
	}
	audit, err := adminAuditMetaForWrite(r, subject, authzObjectAdminConfig, "write")
	if err != nil {
		writeConfigAdminError(w, 503, "audit-unavailable", "the audit store is unavailable")
		return
	}
	now := h.now()
	result, err := writeAdminDocumentRevisionTx(h.deps.DB, h.deps.RuntimeScope, subject.subject, *rev, audit, "admin-api:group:"+name, now, func(tx *gorm.DB, raw []byte) ([]byte, *Config, error) {
		var cfg Config
		var doc map[string]any
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return nil, nil, err
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			return nil, nil, err
		}
		models, _ := doc["models"].(map[string]any)
		if models == nil {
			models = map[string]any{}
			doc["models"] = models
		}
		var err error
		if put {
			err = body.apply(&cfg, models, name, h.policy(), now)
		} else {
			err = deleteUnreferencedGroup(tx, &cfg, models, h.deps.RuntimeScope, name)
		}
		if err != nil {
			return nil, nil, err
		}
		patched, err := yaml.Marshal(doc)
		if err != nil {
			return nil, nil, err
		}
		var candidate Config
		if err := yaml.Unmarshal(patched, &candidate); err != nil {
			return nil, nil, err
		}
		candidate.setDefaults()
		if err := candidate.ValidateForImport(); err != nil {
			return nil, nil, configAdminError(422, "config-invalid", "the proposed configuration is invalid")
		}
		return patched, &candidate, nil
	})
	if err != nil {
		var conflict *ConfigAdminError
		if errors.As(err, &conflict) && conflict.Type == "config-revision-conflict" {
			conflict.Status = http.StatusPreconditionFailed
		}
		h.mapWriteError(w, err)
		return
	}
	if h.deps.Reload != nil && h.deps.Reload() != nil {
		writeConfigAdminError(w, 503, "config-reload-failed", "configuration saved but replica reload failed")
		return
	}
	writeJSON(w, 200, map[string]any{"group": name, "revision": result.Revision, "set_id": result.SetID})
}

func deleteUnreferencedGroup(tx *gorm.DB, cfg *Config, models map[string]any, scope, name string) error {
	_, exists := cfg.Models[name]
	if !exists {
		return configAdminError(404, "group-not-found", "group does not exist")
	}
	var active int64
	if err := tx.Table(configControlPlaneShadowRunsTable).Where("runtime_scope = ? AND group_name = ? AND status = ?", scope, name, shadowRunStatusActive).Count(&active).Error; err != nil {
		return err
	}
	if active > 0 || groupReferenced(cfg, name) {
		return configAdminError(409, "group-referenced", "remove live group references before deleting")
	}
	delete(models, name)
	return nil
}

func (body configGroupPut) apply(cfg *Config, models map[string]any, name string, policy GroupWritePolicy, now time.Time) error {
	group, exists := cfg.Models[name]
	if len(body.Targets) > maxAdminGroupTargets {
		return configAdminError(422, "too-many-targets", "initial targets exceed the group limit")
	}
	row, _ := models[name].(map[string]any)
	if !exists {
		row = map[string]any{}
		models[name] = row
	}
	if row == nil || (exists && body.Targets != nil) || (!exists && len(body.Targets) == 0) || (body.Strategy == nil && body.AttemptTimeoutMS == nil && body.Targets == nil) {
		return configAdminError(422, "invalid-group", "new groups require targets and existing groups accept only attributes")
	}
	if body.Strategy != nil {
		group.Strategy = *body.Strategy
		row["strategy"] = group.Strategy
	}
	if body.AttemptTimeoutMS != nil {
		if *body.AttemptTimeoutMS < 0 {
			return configAdminError(422, "invalid-group", "attempt timeout must be nonnegative")
		}
		row["attempt_timeout_ms"] = *body.AttemptTimeoutMS
	}
	if !exists {
		cfg.setDefaults()
		reports, _ := validateGroupTargetSpecs(cfg, name, group, body.Targets, policy, now)
		if e := groupWriteEligibilityError(reports, false, policy); e != nil {
			return e
		}
		// Keep catalog references symbolic so future catalog updates apply.
		initial := make([]Target, 0, len(body.Targets))
		for _, spec := range body.Targets {
			initial = append(initial, Target{Provider: spec.Provider, Model: spec.Model, ModelRef: spec.ModelRef, Weight: spec.Weight, Region: spec.Region, Tags: spec.Tags, Validation: spec.Validation.toTargetValidation()})
		}
		row["targets"] = initial
	}
	return nil
}
