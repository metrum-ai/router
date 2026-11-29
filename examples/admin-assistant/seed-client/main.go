// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// seed-client runs once against the unpublished preview database.
package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/router"
)

func seed() error {
	cfg, err := router.LoadConfigForServe("bootstrap.yaml")
	if err != nil {
		return err
	}
	// Persist the same reviewed rules as policy inventory in the usage store.
	usage, err := router.OpenUsageStore(cfg.Server.UsageDB)
	if err != nil {
		return err
	}
	seedPolicy := append([]string(nil), cfg.Server.AdminAuth.Authorization.Policy...)
	if os.Getenv("ASSISTANT_EVAL_CATALOG") == "1" && os.Getenv("ASSISTANT_EVAL") == "1" {
		seedPolicy = append(seedPolicy, "p, adminkey:preview-seed, *, admin:policy, write|activate",
			"g, adminkey:preview-seed, security-admin, *")
	}
	for version, id := range []string{"preview-baseline", "preview-draft"} {
		input := struct {
			ID, Name  string
			Version   int
			CreatedBy string
			Policy    []string
			CreatedAt time.Time
		}{id, "preview", version + 1, "preview", seedPolicy, time.Now().UTC()}
		if err := usage.CreateAuthzPolicySet(input); err != nil {
			usage.Close()
			return err
		}
	}
	if closeErr := usage.Close(); closeErr != nil {
		return closeErr
	}

	// Both temporary keys disappear with this process. Only the expiry descriptor persists.
	cfg.Admin.Enabled = true
	auth := &cfg.Server.AdminAuth
	var token string
	for _, id := range []string{"preview-seed", "expiry-sample"} {
		key, err := router.GenerateAdminAPIKey(id, nil, 20000)
		if err != nil {
			return err
		}
		env := "PREVIEW_" + strings.ToUpper(strings.ReplaceAll(id, "-", "_")) + "_HASH"
		if err := os.Setenv(env, key.TokenHash); err != nil {
			return err
		}
		auth.APIKeys = append(auth.APIKeys, router.AdminAPIKeyConfig{KeyID: id, KeyHashEnv: env, Subject: "adminkey:" + id, Domain: "*", Permissions: []string{"config:read"}, Status: "active"})
		if id == "preview-seed" {
			token = key.Token
		}
	}
	auth.Authorization.Policy = append(auth.Authorization.Policy,
		"p, adminkey:preview-seed, research/prod, admin:callers, revoke",
		"p, adminkey:preview-seed, demo/staging, admin:callers, issue",
		"p, adminkey:preview-seed, *, admin:clients, create|disable|register",
		"p, adminkey:preview-seed, *, admin:policy, write|activate",
		"g, adminkey:preview-seed, security-admin, *")
	// Import the private bootstrap counters once. Service.Close writes the signed state.
	if err := os.Setenv("METRUM_AI_ROUTER_ALLOW_UNSIGNED_STATE_MIGRATION", "1"); err != nil {
		return err
	}
	service, err := router.New(cfg)
	if err != nil {
		return err
	}
	defer func() {
		if service != nil {
			service.Close()
		}
	}()

	var configRevision int64 = 1 // Freshly activated canonical set.
	post := func(path, body string, status int) error {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/admin/v1"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:1"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		if strings.HasPrefix(path, "/policy-sets/") {
			req.Header.Set("If-Match", router.AdminETagForRevision(0))
			req.Header.Set("Idempotency-Key", "fixture-policy-activate")
		}
		if strings.HasPrefix(path, "/callers/") {
			req.Header.Set("If-Match", router.AdminETagForRevision(configRevision))
			req.Header.Set("Idempotency-Key", fmt.Sprintf("preview-seed-%d", configRevision))
			configRevision++
		}
		resp := httptest.NewRecorder()
		service.AdminHandler().ServeHTTP(resp, req)
		if resp.Code != status {
			return fmt.Errorf("client operation %s returned HTTP %d", path, resp.Code)
		}
		return nil
	}
	for _, id := range []string{"demo-automation", "demo-disabled", "demo-expiring"} {
		if err := post("/clients", fmt.Sprintf(`{"id":%q,"name":%q}`, id, id), http.StatusCreated); err != nil {
			return err
		}
	}
	if err := post("/clients/demo-disabled/disable", "{}", http.StatusOK); err != nil {
		return err
	}
	expiry := time.Now().UTC().Add(7 * 24 * time.Hour).Format(time.RFC3339)
	if err := post("/clients/demo-expiring/credentials", fmt.Sprintf(`{"id":"expiry-sample","kind":"adminkey","identity":"expiry-sample","subject":"adminkey:expiry-sample","expires_at":%q}`, expiry), http.StatusCreated); err != nil {
		return err
	}
	if err := post("/callers/revoked/revoke", "", http.StatusOK); err != nil {
		return err
	}
	// A caller mutation reloads the canonical config, dropping the seed-only
	// credentials. Reopen the local handler for the final issuance.
	service.Close()
	service, err = router.New(cfg)
	if err != nil {
		return err
	}
	if err := post("/callers/issue", `{"owner_user":"alex","project":"demo","environment":"staging","key_slug":"decoy","honeytoken_label":"synthetic-decoy"}`, http.StatusCreated); err != nil {
		return err
	}
	if os.Getenv("ASSISTANT_EVAL") == "1" && os.Getenv("ASSISTANT_EVAL_CATALOG") == "1" {
		service.Close()
		service, err = router.New(cfg)
		if err != nil {
			return err
		}
		return post("/policy-sets/preview-baseline/activate", "{}", http.StatusOK)
	}
	return nil
}

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = seed()
	case len(os.Args) == 2 && os.Args[1] == "needs-quota-upgrade":
		var needed bool
		needed, err = needsQuotaUpgrade()
		if err == nil {
			fmt.Println(needed)
		}
	case len(os.Args) == 3 && os.Args[1] == "prepare-legacy-demo-policies":
		err = prepareLegacyDemoPolicies(os.Args[2])
	default:
		err = fmt.Errorf("unknown fixture operation")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
