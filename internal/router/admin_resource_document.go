// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"reflect"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
)

func effectiveRetentionConfig(in RetentionConfig) RetentionConfig {
	in.Classes = slices.Clone(in.Classes)
	defaultRetentionConfig(&in)
	return in
}

// Validate complete proposals with the canonical limits. When the stored
// declaration inherits a batch size, an edit to a different field can leave
// that declaration absent. Resolve it for validation without persisting it.
func validateRetentionUpdate(before, after RetentionConfig) error {
	candidate := after
	candidate.Classes = slices.Clone(after.Classes)
	prior := effectiveRetentionConfig(before)
	if candidate.DefaultBatchSize == 0 && before.DefaultBatchSize == 0 {
		candidate.DefaultBatchSize = prior.DefaultBatchSize
	}
	if len(candidate.Classes) == 0 && len(before.Classes) == 0 {
		candidate.Classes = prior.Classes
	}
	for i, c := range candidate.Classes {
		if c.BatchSize != 0 {
			continue
		}
		for _, old := range before.Classes {
			if normalizeRetentionDataClass(old.DataClass) == normalizeRetentionDataClass(c.DataClass) && old.BatchSize == 0 {
				candidate.Classes[i].BatchSize = candidate.DefaultBatchSize
				break
			}
		}
		if len(before.Classes) == 0 && slices.ContainsFunc(prior.Classes, func(old RetentionClassConfig) bool { return old.DataClass == c.DataClass }) {
			candidate.Classes[i].BatchSize = candidate.DefaultBatchSize
		}
	}
	return validateRetentionConfig(candidate)
}

func projectRevisionFields(cfg *Config) map[string]any {
	return map[string]any{"projects": cfg.Projects, "users": cfg.Users, "project_memberships": cfg.ProjectMemberships}
}
func retentionRevisionFields(cfg *Config) map[string]any {
	return map[string]any{"server": map[string]any{"retention": cfg.Server.Retention}}
}

// Compare typed declarations before defaulting. Apply only their differences
// to the original document, including when an environment inherits its quota.
func writeScopedResourceRevision(db *gorm.DB, scope, actor string, expected int64, audit AdminAuditMeta, name string, fields func(*Config) map[string]any, now time.Time, mutate func(*Config) error) (adminConfigWriteResult, error) {
	return writeAdminDocumentRevision(db, scope, actor, expected, audit, name, now, func(raw []byte) ([]byte, *Config, error) {
		var cfg Config
		if err := yaml.Unmarshal(raw, &cfg); err != nil {
			return nil, nil, err
		}
		snapshot := func() (map[string]any, error) {
			data, err := yaml.Marshal(fields(&cfg))
			if err != nil {
				return nil, err
			}
			var tree map[string]any
			err = yaml.Unmarshal(data, &tree)
			return tree, err
		}
		before, err := snapshot()
		if err != nil {
			return nil, nil, err
		}
		if err = mutate(&cfg); err != nil {
			return nil, nil, err
		}
		after, err := snapshot()
		if err != nil {
			return nil, nil, err
		}
		var doc map[string]any
		if err = yaml.Unmarshal(raw, &doc); err != nil {
			return nil, nil, err
		}
		patched, err := yaml.Marshal(applyDeclarationChanges(doc, before, after))
		if err != nil {
			return nil, nil, err
		}
		var candidate Config
		if err = yaml.Unmarshal(patched, &candidate); err != nil {
			return nil, nil, err
		}
		candidate.setDefaults()
		if err = candidate.ValidateForImport(); err != nil {
			return nil, nil, configAdminError(422, "config-invalid", "the proposed resource is invalid")
		}
		return patched, &candidate, nil
	})
}

func applyDeclarationChanges(original, before, after any) any {
	if reflect.DeepEqual(before, after) {
		return original
	}
	switch next := after.(type) {
	case map[string]any:
		old, _ := before.(map[string]any)
		out, _ := original.(map[string]any)
		if out == nil {
			out = map[string]any{}
		}
		for key := range old {
			if _, ok := next[key]; !ok {
				delete(out, key)
			}
		}
		for key, v := range next {
			if !reflect.DeepEqual(old[key], v) {
				out[key] = applyDeclarationChanges(out[key], old[key], v)
			}
		}
		return out
	case []any:
		old, _ := before.([]any)
		out, _ := original.([]any)
		if len(out) != len(old) {
			return next
		}
		// Preserve each existing row by ID when a PUT reorders or appends rows.
		indexes := map[string]int{}
		for i, item := range old {
			key := declarationRowID(item)
			if key == "" {
				return next
			}
			indexes[key] = i
		}
		merged := make([]any, len(next))
		for i, item := range next {
			merged[i] = item
			if j, ok := indexes[declarationRowID(item)]; ok {
				merged[i] = applyDeclarationChanges(out[j], old[j], item)
			}
		}
		return merged
	}
	return after
}

func declarationRowID(item any) string {
	row, _ := item.(map[string]any)
	for _, key := range []string{"id", "data_class"} {
		if id, ok := row[key].(string); ok {
			return id
		}
	}
	return ""
}
