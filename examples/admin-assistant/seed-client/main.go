// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// seed-client runs once against the unpublished preview database.
package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/router"
)

func seed(upgrade string) error {
	cfg, err := router.LoadConfigForServe("bootstrap.yaml")
	if err != nil {
		return err
	}
	if upgrade != "" {
		local, err := filepath.Abs("usage.sqlite")
		if err != nil {
			return err
		}
		path, err := filepath.Abs(cfg.Server.UsageDB.Path)
		if err != nil {
			return err
		}
		if cfg.Server.UsageDB.Driver != "sqlite" || cfg.Server.UsageDB.DSN != "" || path != local {
			return nil
		}
		info, err := os.Lstat(local)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
	}
	// Persist the same reviewed rules as policy inventory in the usage store.
	usage, err := router.OpenUsageStore(cfg.Server.UsageDB)
	if err != nil {
		return err
	}
	seedPolicy := append([]string(nil), cfg.Server.AdminAuth.Authorization.Policy...)
	seedPolicy = append(seedPolicy, "p, adminkey:preview-seed, *, admin:policy, write|activate", "g, adminkey:preview-seed, security-admin, *")
	ids := []string{"preview-baseline", "preview-draft"}
	creator := "preview"
	if upgrade != "" {
		ids = []string{"preview-catalog"}
		creator = "preview-catalog-upgrade"
		if upgrade == "resume" {
			ids = nil
		}
	}
	for version, id := range ids {
		input := struct {
			ID, Name  string
			Version   int
			CreatedBy string
			Policy    []string
			CreatedAt time.Time
		}{id, creator, version + 1, creator, seedPolicy, time.Now().UTC()}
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
	keyIDs := []string{"preview-seed"}
	if upgrade == "" {
		keyIDs = append(keyIDs, "expiry-sample")
	}
	for _, id := range keyIDs {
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
	if upgrade == "" {
		auth.Authorization.Policy = append(auth.Authorization.Policy, "p, adminkey:preview-seed, research/prod, admin:callers, revoke", "p, adminkey:preview-seed, demo/staging, admin:callers, issue", "p, adminkey:preview-seed, *, admin:clients, create|disable|register")
	}
	auth.Authorization.Policy = append(auth.Authorization.Policy,
		"p, adminkey:preview-seed, *, admin:policy, write|activate",
		"g, adminkey:preview-seed, security-admin, *")
	// Import the private bootstrap counters once. Service.Close writes the signed state.
	if upgrade == "" {
		if err := os.Setenv("METRUM_AI_ROUTER_ALLOW_UNSIGNED_STATE_MIGRATION", "1"); err != nil {
			return err
		}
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
	if upgrade != "" {
		return post("/policy-sets/preview-catalog/activate", "{}", http.StatusOK)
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
	service.Close()
	service, err = router.New(cfg)
	if err != nil {
		return err
	}
	return post("/policy-sets/preview-baseline/activate", "{}", http.StatusOK)
}

func main() {
	var err error
	switch {
	case len(os.Args) == 1:
		err = seed("")
	case len(os.Args) == 3 && os.Args[1] == "activate-catalog" && (os.Args[2] == "create" || os.Args[2] == "resume"):
		err = seed(os.Args[2])
	case len(os.Args) == 3 && os.Args[1] == "prepare-demo-writes":
		err = prepareDemoWrites(os.Args[2], true)
	case len(os.Args) == 3 && os.Args[1] == "disable-demo-writes":
		err = prepareDemoWrites(os.Args[2], false)
	case len(os.Args) == 3 && os.Args[1] == "prepare-assistant-settings":
		err = prepareAssistantSettings(os.Args[2])
	case len(os.Args) == 5 && os.Args[1] == "prepare-catalog":
		err = prepareCatalog(os.Args[2], os.Args[3], os.Args[4])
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
