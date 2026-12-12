// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/metrum-ai/router/internal/router"
	"github.com/metrum-ai/router/internal/smartrouterctl"
)

const honeytokenActivationUnknown = "Activation status is unknown. Keep the token file private and verify the caller and verifier before planting or retrying."

const honeytokenInactive = "The saved token is inactive. Keep the file private."

func dieHoneytokenActivation(err error, status int) {
	var apiErr *smartrouterctl.AdminAPIError
	if !errors.As(err, &apiErr) {
		cause := "admin API request failed"
		if errors.Is(err, context.DeadlineExceeded) {
			cause = "admin API deadline exceeded"
		} else if status != 0 {
			cause = fmt.Sprintf("could not read admin API response (HTTP %d)", status)
		}
		die("%s. %s", cause, honeytokenActivationUnknown)
	}
	var problem router.AdminProblem
	_ = json.Unmarshal([]byte(apiErr.Raw), &problem)
	code := problem.Code
	if code == "" {
		code = apiErr.Type
	}
	message := honeytokenActivationUnknown
	switch status {
	case 400, 401, 403, 404, 412, 422, 428, 429:
		message = honeytokenInactive
	case 409:
		if code == "callers-already-exists" || code == "idempotency-key-conflict" || code == "conflict" {
			message = honeytokenInactive
		}
	}
	cause := http.StatusText(status)
	switch code {
	case "callers-already-exists", "callers-invalid-request", "callers-reload-failed", "idempotent-request-in-doubt", "idempotency-key-conflict":
		cause = code
	}
	fmt.Fprintf(os.Stderr, "admin API HTTP %d (%s). %s\n", status, cause, message)
	os.Exit(1)
}

func honeytokenConfigWriteFailure(err error) string {
	if errors.Is(err, smartrouterctl.ErrConfigReplaced) {
		return "config was replaced but verification failed. " + honeytokenActivationUnknown
	}
	var errno syscall.Errno
	if errors.As(err, &errno) {
		return fmt.Sprintf("config write failed before replacement (%s). %s", errno, honeytokenInactive)
	}
	return "config write failed before replacement. " + honeytokenInactive
}

func honeytokenCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl honeytoken <issue|report> [flags]")
	}
	switch args[0] {
	case "issue":
		fs := flag.NewFlagSet("honeytoken issue", flag.ExitOnError)
		label := fs.String("label", "", "where the decoy key will be planted")
		owner := fs.String("owner-user", "", "caller owner user id")
		project := fs.String("project", "", "caller project name")
		environment := fs.String("env", "dev", "caller environment")
		key := fs.String("key", "honeytoken", "visible key slug")
		canaryGroups := fs.String("canary-groups", "", "comma-separated canary model groups to allow")
		tokenOut := fs.String("token-out", "", "new mode-0600 token file; must not already exist")
		configPath := routerConfigFlag(fs, "router configuration path")
		writeConfig := fs.Bool("write", false, "merge the honeytoken caller and canary visibility into config")
		routerURL := fs.String("router-url", "", "database-backed router admin API URL (or ROUTER_URL)")
		adminKeyFile := fs.String("admin-key-file", "", "mode-0600 admin key file (or ROUTER_ADMIN_KEY)")
		ifMatch := fs.String("if-match", "", "If-Match runtime revision precondition")
		idempotencyKey := fs.String("idempotency-key", "", "idempotency key (generated if omitted)")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*label) == "" || strings.TrimSpace(*tokenOut) == "" {
			die("honeytoken issue requires --label and --token-out")
		}
		groups := splitCSV(*canaryGroups)
		generated, err := router.GenerateCallerToken(router.TokenGenerateOptions{
			OwnerUser: *owner, Project: *project, Environment: *environment, KeySlug: *key,
			Allow: groups, HoneytokenLabel: *label,
		})
		if err != nil {
			die("generate honeytoken: %v", err)
		}
		api := &adminAPIFlags{routerURL: routerURL, adminKeyFile: adminKeyFile, ifMatch: ifMatch, idempotencyKey: idempotencyKey}
		if strings.TrimSpace(*routerURL) != "" || strings.TrimSpace(os.Getenv("ROUTER_URL")) != "" {
			if *writeConfig || flagProvided(fs, "config") {
				die("database-backed honeytoken issuance cannot be combined with --config or --write")
			}
			client := mustAdminAPIClient(api)
			headers := api.revisionMutationHeaders()
			if err := writeNewPrivateFile(*tokenOut, []byte(generated.Token+"\n")); err != nil {
				die("write honeytoken: %v", err)
			}
			body, status, err := client.Do(http.MethodPost, "/admin/v1/honeytokens/issue", map[string]any{
				"owner_user": *owner, "project": *project, "environment": *environment, "key_slug": *key,
				"allow": groups, "honeytoken_label": *label, "token_hash": generated.TokenHash, "token_id": generated.TokenID,
			}, headers)
			if err != nil {
				dieHoneytokenActivation(err, status)
			}
			var issued struct {
				Caller  map[string]any `json:"caller"`
				TokenID string         `json:"token_id"`
			}
			if err := json.Unmarshal(body, &issued); err != nil || issued.TokenID != generated.TokenID || issued.Caller["id"] != generated.Caller.ID {
				die("invalid honeytoken activation response. %s", honeytokenActivationUnknown)
			}
			writeJSON(map[string]any{"schema": "metrum.ai/router-honeytoken/v1", "caller_id": issued.Caller["id"], "caller_record": issued.Caller, "label": *label, "token_id": issued.TokenID, "token_file": filepath.Base(*tokenOut), "activation": "database-config-committed"})
			return
		}
		var cfg *router.Config
		if *writeConfig {
			if strings.TrimSpace(*configPath) == "" {
				die("--write requires --config")
			}
			cfg = loadConfigRaw(*configPath)
		}
		if *writeConfig {
			for _, existing := range cfg.Callers {
				if existing.ID == generated.Caller.ID {
					die("caller %q already exists in %s; use a distinct owner, project, or environment", generated.Caller.ID, *configPath)
				}
			}
			for _, groupName := range groups {
				group, ok := cfg.Models[groupName]
				if !ok || group.Canary == nil {
					die("model group %q is not configured as a canary", groupName)
				}
				group.Canary.Callers = append(group.Canary.Callers, generated.Caller.ID)
				cfg.Models[groupName] = group
			}
		}
		backup := ""
		if *writeConfig {
			if err := smartrouterctl.MergeCaller(cfg, generated.Caller); err != nil {
				die("merge honeytoken caller: %v", err)
			}
		}
		if err := writeNewPrivateFile(*tokenOut, []byte(generated.Token+"\n")); err != nil {
			die("write honeytoken: %v", err)
		}
		if *writeConfig {
			backup, err = smartrouterctl.WriteConfigAtomic(*configPath, cfg)
			if err != nil {
				die("%s", honeytokenConfigWriteFailure(err))
			}
		}
		out := map[string]any{
			"schema":            "metrum.ai/router-honeytoken/v1",
			"caller_id":         generated.Caller.ID,
			"label":             *label,
			"canary_groups":     groups,
			"token_file":        filepath.Base(*tokenOut),
			"activation":        "configuration-controller-required",
			"token_hash_format": tokenHashFormat(),
			"caller_record":     generated.Caller,
		}
		if backup != "" {
			out["config_backup"] = filepath.Base(backup)
		}
		if *writeConfig {
			out["activation"] = "local-config-written-restart-required"
		}
		writeJSON(out)
	case "report":
		fs := flag.NewFlagSet("honeytoken report", flag.ExitOnError)
		configPath := routerConfigFlag(fs, "router configuration path")
		routerURL := fs.String("router-url", "", "database-backed router admin API URL (or ROUTER_URL)")
		adminKeyFile := fs.String("admin-key-file", "", "mode-0600 admin key file (or ROUTER_ADMIN_KEY)")
		ifMatch := fs.String("if-match", "", "If-Match runtime revision precondition")
		idempotencyKey := fs.String("idempotency-key", "", "idempotency key (generated if omitted)")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		api := &adminAPIFlags{routerURL: routerURL, adminKeyFile: adminKeyFile, ifMatch: ifMatch, idempotencyKey: idempotencyKey}
		if strings.TrimSpace(*routerURL) != "" || strings.TrimSpace(os.Getenv("ROUTER_URL")) != "" {
			client := mustAdminAPIClient(api)
			body, _, err := client.Do(http.MethodGet, "/admin/v1/callers", nil, nil)
			if err != nil {
				dieAdmin(err)
			}
			var response struct {
				Callers []struct {
					ID        string `json:"id"`
					Label     string `json:"honeytoken_label"`
					PlantedAt string `json:"honeytoken_planted_at"`
					LastSeen  string `json:"honeytoken_last_seen"`
				} `json:"callers"`
			}
			if err := json.Unmarshal(body, &response); err != nil {
				die("decode database honeytoken report: %v", err)
			}
			rows := make([]router.HoneytokenStatus, 0)
			for _, caller := range response.Callers {
				if caller.Label == "" {
					continue
				}
				rows = append(rows, router.HoneytokenStatus{CallerID: caller.ID, Label: caller.Label, PlantedAt: caller.PlantedAt, LastSeen: caller.LastSeen})
			}
			writeJSON(map[string]any{"schema": "metrum.ai/router-honeytoken-report/v1", "data": rows})
			return
		}
		if strings.TrimSpace(*configPath) == "" {
			die("honeytoken report requires --config or --router-url")
		}
		cfg := loadConfigRaw(*configPath)
		rows, err := router.HoneytokenReport(cfg)
		if err != nil {
			die("honeytoken report: %v", err)
		}
		writeJSON(map[string]any{"schema": "metrum.ai/router-honeytoken-report/v1", "data": rows})
	default:
		die("unsupported honeytoken command %q", args[0])
	}
}

func flagProvided(fs *flag.FlagSet, name string) bool {
	var present bool
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			present = true
		}
	})
	return present
}
