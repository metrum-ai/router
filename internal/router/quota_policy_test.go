// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestResolvedCallerQuotaMixedOrigins(t *testing.T) {
	cfg := Config{Server: ServerConfig{QuotaDefaults: &QuotaConfig{Day: BudgetConfig{Requests: 12}, SoftPct: 70}}, Projects: []ProjectConfig{{ID: "team", QuotaDefaults: &QuotaConfig{Day: BudgetConfig{Tokens: 200}}, Environments: []ProjectEnvironmentConfig{{ID: "prod", QuotaDefaults: &QuotaConfig{Month: BudgetConfig{Tokens: 900}}}}}}}
	caller := CallerConfig{ID: "alice", Project: "team", Environment: "prod", Quota: QuotaConfig{Month: BudgetConfig{Requests: 54}}, Key: KeyConfig{LifetimeTokens: 1234, SoftPct: 93}}
	r, err := cfg.ResolveCallerQuota(caller)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]QuotaOrigin{"day.requests": {"global_default", "global"}, "soft_pct": {"global_default", "global"}, "day.tokens": {"project_default", "team"}, "month.tokens": {"project_default", "team/prod"}, "month.requests": {"key", "alice"}, "lifetime_tokens": {"key", "alice"}, "key_soft_pct": {"key", "alice"}}
	if !reflect.DeepEqual(r.Origins, want) || r.Source != "key" || r.Scope != "alice" {
		t.Fatalf("resolved %+v", r)
	}
	effective := r.apply(caller)
	if effective.Quota.Day.Requests != 12 || effective.Quota.Day.Tokens != 200 || effective.Quota.Month.Requests != 54 || effective.Quota.Month.Tokens != 900 || effective.Key.LifetimeTokens != 1234 || effective.Key.SoftPct != 93 || effective.Quota.SoftPct != 70 {
		t.Fatalf("effective %+v", effective.Quota)
	}
	caller.Key = KeyConfig{}
	caller.Quota = QuotaConfig{Unlimited: true}
	r, err = cfg.ResolveCallerQuota(caller)
	if err != nil || !r.Quota.Unlimited || r.Quota.finite() || len(r.Origins) != 0 || r.Source != "key" {
		t.Fatalf("explicit unlimited %+v, %v", r, err)
	}
	data, err := json.Marshal(r)
	if err != nil || !strings.Contains(string(data), `"origins":{}`) {
		t.Fatalf("wire %s, %v", data, err)
	}
}

func TestMissingCallerQuotaRejected(t *testing.T) {
	cfg := Config{Callers: []CallerConfig{{ID: "zed"}, {ID: "alice"}}}
	_, err := cfg.resolveCallerQuotas()
	if !errors.Is(err, errMissingCallerQuota) || !strings.Contains(err.Error(), "alice, zed") {
		t.Fatalf("missing declarations: %v", err)
	}
}

func TestQuotaStartupAndAdmissionUseDeclaredDefaults(t *testing.T) {
	cfg := testConfig(t, "http://localhost", "test", t.TempDir())
	cfg.Callers[0].Quota = QuotaConfig{}
	cfg.Callers[0].Key = KeyConfig{}
	cfg.Server.QuotaDefaults = nil
	if err := cfg.ValidateForImport(); !errors.Is(err, errMissingCallerQuota) {
		t.Fatalf("import accepted missing policy or returned unexpected error: %v", err)
	}
	if _, err := newQuotaStore(cfg.StatePath, cfg); !errors.Is(err, errMissingCallerQuota) {
		t.Fatalf("startup error = %v", err)
	}
	cfg.Server.QuotaDefaults = &QuotaConfig{Day: BudgetConfig{Requests: 1}}
	cfg.Callers[0].Quota.Month.Requests = 9
	q, err := newQuotaStore(cfg.StatePath, cfg)
	if err != nil {
		t.Fatal(err)
	}
	caller := q.callers[cfg.Callers[0].ID]
	if ad := q.Admit(caller, 0); !ad.OK {
		t.Fatalf("first request rejected: %+v", ad)
	}
	if ad := q.Admit(caller, 0); ad.Reason != "quota-exhausted" {
		t.Fatalf("second request: %+v", ad)
	}
	if cfg.Callers[0].Quota.Day.Requests != 0 {
		t.Fatal("startup materialized inherited daily limit in declaration")
	}
}

func TestQuotaActivationRechecksStampedValidDocument(t *testing.T) {
	db := callerAdminTestDB(t)
	configControlPlaneSeedSet(t, db, "stale", "staging", "old", "draft", "valid")
	if err := db.Exec("INSERT INTO router_config_documents (config_set_id,canonical_yaml,content_sha256,updated_at) VALUES (?,?,?,?)", "stale", "callers: [{id: legacy}]", "old", "2026-01-01T00:00:00Z").Error; err != nil {
		t.Fatal(err)
	}
	if err := ActivateConfigSet(db, "staging", "stale", "test"); !errors.Is(err, errMissingCallerQuota) {
		t.Fatalf("activation error = %v", err)
	}
	var id string
	if err := db.Raw("SELECT id FROM router_config_sets WHERE status='active' AND runtime_scope='staging'").Scan(&id).Error; err != nil || id != "set-1" {
		t.Fatalf("active set %q, error %v", id, err)
	}
}
