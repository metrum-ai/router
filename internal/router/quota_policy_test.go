// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package router

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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

func TestQuotaIssuePreservesCanonicalPartialDeclaration(t *testing.T) {
	db := callerAdminTestDB(t)
	var doc configControlPlaneDocumentRow
	if err := db.First(&doc).Error; err != nil {
		t.Fatal(err)
	}
	// A missing declaration must reject issuance before either representation changes.
	bare := strings.Replace(doc.CanonicalYAML, "  quota_defaults: {unlimited: true}\n", "", 1)
	update := func(raw string) {
		t.Helper()
		if err := db.Model(&doc).Update("canonical_yaml", raw).Error; err != nil {
			t.Fatal(err)
		}
	}
	update(bare)
	mux := callerAdminTestMux(t, db, nil)
	req := map[string]any{"owner_user": "alice", "project": "search", "allow": []string{"default"}}
	if got := callerAdminRequest(t, mux, "POST", "/admin/callers/issue", req, true).Code; got != 400 {
		t.Fatalf("unresolved issue status %d", got)
	}
	var n int64
	if err := db.Model(&callerRow{}).Count(&n).Error; err != nil || n != 0 {
		t.Fatalf("caller rows = %d, err = %v", n, err)
	}
	update(strings.Replace(bare, "server:\n", "server:\n  quota_defaults: {day: {requests: 11}}\n", 1))
	req["quota"] = QuotaConfig{Month: BudgetConfig{Requests: 50}}
	if got := callerAdminRequest(t, mux, "POST", "/admin/callers/issue", req, true).Code; got != 201 {
		t.Fatalf("partial issue status %d", got)
	}
	if err := db.First(&doc).Error; err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := yaml.Unmarshal([]byte(doc.CanonicalYAML), &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Callers) != 1 || cfg.Callers[0].Quota != (QuotaConfig{Month: BudgetConfig{Requests: 50}}) {
		t.Fatal("stored declaration differs from issued monthly limit")
	}
	policy, err := cfg.ResolveCallerQuota(cfg.Callers[0])
	if err != nil || policy.Quota.Day.Requests != 11 || policy.Origins["day.requests"].Source != "global_default" || policy.Origins["month.requests"].Source != "key" {
		t.Fatalf("reloaded policy %+v, %v", policy, err)
	}
}

func TestQuotaResolutionPrecedence(t *testing.T) {
	day := func(n int64) *QuotaConfig { return &QuotaConfig{Day: BudgetConfig{Requests: n}} }
	for _, tc := range []struct {
		name                              string
		global, project, environment, key *QuotaConfig
		origin                            QuotaOrigin
		limit                             int64
		unlimited                         bool
	}{
		{"global only", day(10), nil, nil, nil, QuotaOrigin{"global_default", "global"}, 10, false},
		{"project only", nil, day(20), nil, nil, QuotaOrigin{"project_default", "p"}, 20, false},
		{"environment override", day(10), day(20), day(30), nil, QuotaOrigin{"project_default", "p/dev"}, 30, false},
		{"key only", nil, nil, nil, day(40), QuotaOrigin{"key", "caller"}, 40, false},
		{"all finite", day(10), day(20), day(30), day(40), QuotaOrigin{"key", "caller"}, 40, false},
		{"unlimited project", day(10), &QuotaConfig{Unlimited: true}, nil, nil, QuotaOrigin{"project_default", "p"}, 0, true},
		{"finite after unlimited", &QuotaConfig{Unlimited: true}, nil, nil, day(40), QuotaOrigin{"key", "caller"}, 40, false},
		{"monthly only", &QuotaConfig{Unlimited: true}, nil, nil, &QuotaConfig{Month: BudgetConfig{Requests: 8}}, QuotaOrigin{"key", "caller"}, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Server: ServerConfig{QuotaDefaults: tc.global}, Projects: []ProjectConfig{{ID: "p", QuotaDefaults: tc.project, Environments: []ProjectEnvironmentConfig{{ID: "dev", QuotaDefaults: tc.environment}}}}}
			caller := CallerConfig{ID: "caller", Project: "p", Environment: "dev"}
			if tc.key != nil {
				caller.Quota = *tc.key
			}
			r, err := cfg.ResolveCallerQuota(caller)
			if err != nil || r.Quota.Unlimited != tc.unlimited || r.Quota.Day.Requests != tc.limit || (QuotaOrigin{r.Source, r.Scope}) != tc.origin {
				t.Fatalf("resolution %+v, err %v", r, err)
			}
			origin, ok := r.Origins["day.requests"]
			if ok != (tc.limit > 0) || ok && origin != tc.origin {
				t.Fatalf("daily origin %+v, present %t", origin, ok)
			}
		})
	}
}

func TestQuotaInvalidDeclarations(t *testing.T) {
	cfg := Config{Server: ServerConfig{QuotaDefaults: &QuotaConfig{Day: BudgetConfig{Requests: 3}}}}
	for _, caller := range []CallerConfig{
		{Quota: QuotaConfig{Unlimited: true, Month: BudgetConfig{Tokens: 1}}},
		{Quota: QuotaConfig{Day: BudgetConfig{Tokens: -1}}},
		{Quota: QuotaConfig{SoftPct: 101}},
		{Quota: QuotaConfig{LifetimeTokens: 6}, Key: KeyConfig{LifetimeTokens: 5}},
		{Quota: QuotaConfig{KeySoftPct: 75}, Key: KeyConfig{SoftPct: 85}},
	} {
		if _, err := cfg.ResolveCallerQuota(caller); err == nil {
			t.Fatalf("accepted conflicting or invalid policy %+v %+v", caller.Quota, caller.Key)
		}
	}
}
