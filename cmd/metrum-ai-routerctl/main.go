// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// metrum-ai-routerctl is the customer-local Router operations CLI. It may write
// local config.yaml and SQLite usage backups on file-owned installs. It has no
// cloud, Kubernetes API, or remote activation authority.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/metrum-ai/router/internal/buildinfo"
	"github.com/metrum-ai/router/internal/releaseverify"
	"github.com/metrum-ai/router/internal/router"
	"github.com/metrum-ai/router/internal/smartrouterctl"
	"gorm.io/gorm"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(buildinfo.Text())
		return
	}
	if len(os.Args) < 2 {
		die("usage: metrum-ai-routerctl <version|config|audit|callers|contain|release|honeytoken|adminkeys|policies|groups|providers|models|admin-resource|control-plane|status|usage|reports|blueprint|emergency> [flags]")
	}
	switch os.Args[1] {
	case "version":
		fmt.Println(buildinfo.Text())
	case "verify":
		verifyReleaseCommand(os.Args[2:])
	case "config":
		configCommand(os.Args[2:])
	case "audit":
		auditCommand(os.Args[2:])
	case "callers":
		callersCommand(os.Args[2:])
	case "contain":
		containmentCommand("suspend", os.Args[2:])
	case "release":
		containmentCommand("resume", os.Args[2:])
	case "honeytoken":
		honeytokenCommand(os.Args[2:])
	case "adminkeys":
		adminkeysCommand(os.Args[2:])
	case "policies":
		policiesCommand(os.Args[2:])
	case "groups":
		groupsCommand(os.Args[2:])
	case "providers":
		providersCommand(os.Args[2:])
	case "models":
		modelsCommand(os.Args[2:])
	case "admin-resource":
		adminResourceCommand(os.Args[2:])
	case "control-plane":
		controlPlaneCommand(os.Args[2:])
	case "status":
		statusCommand(os.Args[2:])
	case "usage":
		usageCommand(os.Args[2:])
	case "reports":
		reportsCommand(os.Args[2:])
	case "blueprint":
		blueprintCommand(os.Args[2:])
	case "emergency":
		emergencyCommand(os.Args[2:])
	case "doctor":
		if code := securityDoctorCommand(os.Args[2:], os.Stdout, os.Stderr); code != 0 {
			os.Exit(code)
		}
	default:
		die("unsupported command %q", os.Args[1])
	}
}

func auditCommand(args []string) {
	if len(args) < 2 || args[0] != "verify" {
		die("usage: metrum-ai-routerctl audit verify <export.json> [next-page.json ...]")
	}
	files := make([]*os.File, 0, len(args)-1)
	readers := make([]io.Reader, 0, len(args)-1)
	for _, path := range args[1:] {
		f, err := os.Open(path) // #nosec G304,G703 -- The audit command reads its operator-selected input file.
		if err != nil {
			for _, opened := range files {
				_ = opened.Close()
			}
			die("open audit export %q: %v", path, err)
		}
		files = append(files, f)
		readers = append(readers, f)
	}
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	if err := router.VerifyAdminAuditExportPages(readers...); err != nil {
		die("audit export verification failed: %v", err)
	}
	fmt.Println("audit export verified")
}

func controlPlaneCommand(args []string) {
	if len(args) == 0 || (args[0] != "backup" && args[0] != "restore") {
		die("usage: metrum-ai-routerctl control-plane <backup|restore> [flags]")
	}
	mode := args[0]
	fs, api := addAdminAPIFlags("control-plane " + mode)
	file := ""
	var offline bool
	var configPath, reason string
	if mode == "backup" {
		fs.StringVar(&file, "out", "", "new mode-0600 file for the control-plane backup")
	} else {
		fs.StringVar(&file, "in", "", "control-plane backup bundle file")
		fs.BoolVar(&offline, "offline", false, "restore directly into a stopped instance")
		fs.StringVar(&configPath, "config", "", "target instance bootstrap configuration")
		fs.StringVar(&reason, "reason", "disaster-recovery", "short audit reason code")
	}
	timeout := fs.Duration("timeout", 3*time.Minute, "maximum wait for the asynchronous operation")
	fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
	if fs.NArg() != 0 || strings.TrimSpace(file) == "" {
		die("control-plane %s requires --%s FILE", mode, map[string]string{"backup": "out", "restore": "in"}[mode])
	}
	var payload any
	if mode == "restore" {
		info, err := os.Stat(file)
		if err != nil || info.IsDir() || info.Size() > 32<<20 {
			die("backup input must be a readable file no larger than 32 MiB")
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			die("read backup input: %v", err)
		}
		if len(raw) > 32<<20 {
			die("backup input must be a readable file no larger than 32 MiB")
		}
		if err := router.VerifyControlPlaneBackup(raw); err != nil {
			die("control-plane backup integrity check failed")
		}
		if offline {
			if configPath == "" || flagProvided(fs, "router-url") || flagProvided(fs, "admin-key-file") || flagProvided(fs, "socket") {
				die("offline restore requires --config and local instance access")
			}
			if err := router.RestoreControlPlaneOffline(context.Background(), configPath, raw, reason); err != nil {
				die("offline restore: %v", err)
			}
			fmt.Println("control-plane restore completed")
			return
		}
		if configPath != "" || flagProvided(fs, "reason") {
			die("--config and --reason apply only to --offline restore")
		}
		payload = json.RawMessage(raw)
	}
	client := mustAdminAPIClient(api)
	path := "/admin/v1/control-plane/backups"
	if mode == "restore" {
		path = "/admin/v1/control-plane/restores"
	}
	body, status, err := client.Do(http.MethodPost, path, payload, api.mutationHeaders())
	if err != nil {
		dieAdmin(err)
	}
	if status != http.StatusAccepted {
		die("control-plane operation start returned HTTP %d: %s", status, string(body))
	}
	var accepted struct {
		Operation struct {
			ID string `json:"id"`
		} `json:"operation"`
		OperationURL string `json:"operation_url"`
	}
	if err := json.Unmarshal(body, &accepted); err != nil || accepted.Operation.ID == "" || accepted.OperationURL == "" {
		die("control-plane operation response is invalid")
	}
	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	defer cancel()
	for {
		select {
		case <-ctx.Done():
			die("control-plane operation %s did not finish before timeout", accepted.Operation.ID)
		default:
		}
		body, status, err = client.Do(http.MethodGet, accepted.OperationURL, nil, nil)
		if err != nil {
			dieAdmin(err)
		}
		if status != http.StatusOK {
			die("control-plane operation read returned HTTP %d: %s", status, string(body))
		}
		var state struct {
			Status    string `json:"status"`
			ErrorCode string `json:"error_code"`
		}
		if err := json.Unmarshal(body, &state); err != nil {
			die("control-plane operation status is invalid")
		}
		if state.Status == "failed" {
			die("control-plane operation failed: %s", state.ErrorCode)
		}
		if state.Status == "succeeded" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if mode == "backup" {
		body, status, err = client.Do(http.MethodGet, "/admin/v1/control-plane/backups/"+accepted.Operation.ID, nil, nil)
		if err != nil {
			dieAdmin(err)
		}
		if status != http.StatusOK {
			die("control-plane backup download returned HTTP %d: %s", status, string(body))
		}
		var downloaded struct {
			Bundle json.RawMessage `json:"bundle"`
		}
		if err := json.Unmarshal(body, &downloaded); err != nil || len(downloaded.Bundle) == 0 {
			die("control-plane backup response is invalid")
		}
		if err := router.VerifyControlPlaneBackup(downloaded.Bundle); err != nil {
			die("control-plane backup integrity check failed")
		}
		fileHandle, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			die("create backup output securely: %v", err)
		}
		if _, err := fileHandle.Write(downloaded.Bundle); err != nil {
			_ = fileHandle.Close()
			die("write backup output: %v", err)
		}
		if err := fileHandle.Close(); err != nil {
			die("close backup output: %v", err)
		}
	} else {
		fmt.Printf("control-plane restore completed (operation %s)\n", accepted.Operation.ID)
	}
}

// adminResourceCommand exposes the versioned resource API to operators without
// duplicating every route's request schema in the CLI.
func adminResourceCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl admin-resource <GET|POST|PUT|PATCH|DELETE> --path /admin/v1/... [--body JSON] [flags]")
	}
	method := strings.ToUpper(strings.TrimSpace(args[0]))
	if method != http.MethodGet && method != http.MethodPost && method != http.MethodPut && method != http.MethodDelete && method != http.MethodPatch {
		die("unsupported admin-resource method %q", method)
	}
	fs, api := addAdminAPIFlags("admin-resource")
	path := fs.String("path", "", "versioned Admin API path")
	bodyJSON := fs.String("body", "", "JSON request body for POST/PUT")
	webhookKey := fs.String("webhook-secret-file", "", "private secret file for the signed containment webhook")
	queries := stringListFlag(fs, "query", "query parameter key=value (repeatable)")
	all := fs.Bool("all", false, "write one JSON document per export page")
	pageInfo := fs.Bool("page-info", false, "wrap a JSON page with its next cursor")
	fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
	if fs.NArg() != 0 || !strings.HasPrefix(*path, "/admin/v1/") || strings.Contains(*path, "?") || strings.Contains(*path, "#") {
		die("admin-resource requires a clean --path under /admin/v1")
	}
	if (*all || *pageInfo) && method != http.MethodGet {
		die("pagination flags require GET")
	}
	if *all && *path != "/admin/v1/audit-events/export" {
		die("--all requires the paginated audit export")
	}
	query := url.Values{}
	for _, pair := range *queries {
		name, value, ok := strings.Cut(pair, "=")
		if !ok || name == "" {
			die("--query requires key=value")
		}
		query.Add(name, value)
	}
	var body any
	if strings.TrimSpace(*bodyJSON) != "" {
		if err := json.Unmarshal([]byte(*bodyJSON), new(json.RawMessage)); err != nil {
			die("invalid --body JSON: %v", err)
		}
		body = json.RawMessage(*bodyJSON)
	}
	if (method == http.MethodPost || method == http.MethodPut || method == http.MethodPatch) && body == nil {
		die("%s requires --body JSON", method)
	}
	var headers map[string]string
	if method != http.MethodGet {
		headers = api.mutationHeaders()
		// Reuse the server contract to identify configuration-revision writes.
		// This registry covers the built-in configuration operations.
		registry, err := router.AdminV1DefaultRegistry()
		if err != nil {
			die("admin operation registry: %v", err)
		}
		mux := http.NewServeMux()
		for _, operation := range registry.Operations() {
			mux.HandleFunc(operation.Pattern(), func(http.ResponseWriter, *http.Request) {})
		}
		request, err := http.NewRequest(method, "http://admin.local"+*path, nil)
		if err != nil {
			die("invalid admin resource path")
		}
		_, pattern := mux.Handler(request)
		operation, found := registry.LookupPattern(pattern)
		if found && operation.RequiredPrecondition() && operation.ETagSource == router.AdminETagConfig {
			headers = api.revisionMutationHeaders()
		}
	}
	client := mustAdminAPIClient(api)
	if *webhookKey != "" {
		if method != http.MethodPost || *path != "/admin/v1/containment/webhook" || len(query) != 0 {
			die("--webhook-secret-file requires POST /admin/v1/containment/webhook")
		}
		file, err := os.Open(*webhookKey)
		if err != nil {
			die("cannot open webhook secret file")
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
			die("webhook secret requires a private regular file")
		}
		secret, err := io.ReadAll(io.LimitReader(file, 4098))
		if len(secret) > 4097 {
			die("oversized webhook secret file")
		}
		secret = bytes.TrimSuffix(secret, []byte("\n"))
		if err != nil || len(secret) < 32 || len(secret) > 4096 {
			die("invalid webhook secret file")
		}
		nonce := make([]byte, 16)
		if _, err := rand.Read(nonce); err != nil {
			die("cannot generate webhook nonce")
		}
		timestamp := fmt.Sprint(time.Now().Unix())
		nonceText := hex.EncodeToString(nonce)
		raw, err := json.Marshal(body)
		if err != nil {
			die("invalid webhook body")
		}
		mac := hmac.New(sha256.New, secret)
		fmt.Fprintf(mac, "%s\n%s\n", timestamp, nonceText)
		mac.Write(raw)
		headers = map[string]string{"X-Containment-Timestamp": timestamp, "X-Containment-Nonce": nonceText, "X-Containment-Signature": "sha256=" + hex.EncodeToString(mac.Sum(nil))}
	}
	seen := map[string]bool{}
	for {
		target := *path
		if len(query) != 0 {
			target += "?" + query.Encode()
		}
		response, _, metadata, err := client.DoWithHeaders(method, target, body, headers)
		if err != nil {
			dieAdmin(err)
		}
		if !*all && !*pageInfo {
			writeRawJSON(response)
			return
		}
		next, err := adminNextCursor(metadata.Get("Link"), *path)
		if err != nil {
			die("%v", err)
		}
		var output any = json.RawMessage(response)
		if *pageInfo {
			output = struct {
				Data       json.RawMessage `json:"data"`
				NextCursor string          `json:"next_cursor,omitempty"`
			}{response, next}
		}
		if err := json.NewEncoder(os.Stdout).Encode(output); err != nil {
			die("could not write JSON export page")
		}
		if !*all || next == "" {
			return
		}
		if seen[next] || next == query.Get("cursor") {
			die("repeated pagination cursor")
		}
		seen[next] = true
		query.Set("cursor", next)
	}
}

// The server emits origin-relative next links. Only take the cursor from
// the link, preserving the operator's original resource and query filters.
func adminNextCursor(link, path string) (string, error) {
	if link == "" {
		return "", nil
	}
	location, ok := strings.CutSuffix(link, `>; rel="next"`)
	if !ok || !strings.HasPrefix(location, "<") {
		return "", errors.New("invalid next-page link")
	}
	u, err := url.Parse(location[1:])
	if err != nil || u.IsAbs() || u.Host != "" || u.Path != path || u.Fragment != "" || u.Query().Get("cursor") == "" {
		return "", errors.New("invalid next-page link")
	}
	return u.Query().Get("cursor"), nil
}

func containmentCommand(action string, args []string) {
	fs, api := addAdminAPIFlags(action)
	callerID := fs.String("caller-id", "", "caller key ID")
	reason := fs.String("reason", "", "short audit reason code")
	ttl := fs.String("ttl", "", "optional suspension duration")
	fs.Parse(args) // #nosec G104 -- This FlagSet exits on parse errors.
	if fs.NArg() != 0 || strings.TrimSpace(*callerID) == "" || strings.TrimSpace(*reason) == "" {
		die("%s requires --caller-id and --reason", action)
	}
	if action == "resume" && strings.TrimSpace(*ttl) != "" {
		die("release does not accept --ttl")
	}
	client := mustAdminAPIClient(api)
	body, _, err := client.Do(http.MethodPost, "/admin/v1/containment", map[string]any{
		"caller_id": strings.TrimSpace(*callerID), "action": action, "reason": strings.TrimSpace(*reason), "ttl": strings.TrimSpace(*ttl),
	}, api.revisionMutationHeaders())
	if err != nil {
		dieAdmin(err)
	}
	writeRawJSON(body)
}

// emergencyCommand runs the OFFLINE emergency activate/deactivate controller
// against the control-plane database. It is a local command: no URL, token or
// admin HTTP route is involved, and events commit with the lifecycle row.
func emergencyCommand(args []string) {
	if len(args) < 2 || (args[0] != "activate" && args[0] != "deactivate") {
		die("usage: metrum-ai-routerctl emergency <activate|deactivate> --config <file> --credential-id <id> --reason <text> [--until <rfc3339>]")
	}
	// One parse for bootstrap and lifecycle flags: the inner controller receives
	// only lifecycle arguments, so it never sees --config/--db.
	fs := flag.NewFlagSet("emergency", flag.ExitOnError)
	configPath := routerConfigFlag(fs, "router configuration file with emergency enrollments")
	credentialID := fs.String("credential-id", "", "enrolled credential ID")
	reason := fs.String("reason", "", "bounded activation/deactivation reason")
	until := fs.String("until", "", "absolute activation deadline (RFC3339)")
	opts := addConfigDBFlags(fs)
	fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
	if strings.TrimSpace(*configPath) == "" {
		die("emergency requires --config")
	}
	cfg, err := router.LoadConfig(*configPath)
	if err != nil {
		die("%v", err)
	}
	db, closer, err := openConfigDB(*opts, true)
	if err != nil {
		die("%v", err)
	}
	if err := recordOfflineConfigOperation(db, "emergency "+args[0], opts.RuntimeScope, opts.Actor); err != nil {
		die("record offline operation: %v", err)
	}
	defer closer()
	run, err := router.RouterctlEmergencyCommand(db, cfg, 1)
	if err != nil {
		die("%v", err)
	}
	inner := []string{args[0], "--credential-id", *credentialID, "--reason", *reason}
	if strings.TrimSpace(*until) != "" {
		inner = append(inner, "--until", *until)
	}
	if err := run(context.Background(), inner, os.Stdout); err != nil {
		die("%v", err)
	}
}

func configCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl config <validate|diff|patch-eligibility|import|export|activate|rollback> [flags]")
	}
	switch args[0] {
	case "migrate":
		if err := migrateQuotaDefaults(args[1:]); err != nil {
			die("%v", err)
		}
	case "patch-eligibility":
		fs := flag.NewFlagSet("config patch-eligibility", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		out := fs.String("output", "", "write patched config here (default stdout)")
		dry := fs.Bool("dry-run", false, "preview without writing")
		diff := fs.Bool("diff", false, "show before/after diff")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		cfg := loadConfig(*path)
		before, err := os.ReadFile(*path)
		if err != nil {
			die("%v", err)
		}
		after, err := router.PatchEligibility(before, cfg)
		if err != nil {
			die("%v", err)
		}
		if *diff {
			fmt.Println("--- original\n+++ patched")
			fmt.Printf("@@ -1,%d +1,%d @@\n", len(strings.Split(strings.TrimSuffix(string(before), "\n"), "\n")), len(strings.Split(strings.TrimSuffix(string(after), "\n"), "\n")))
			for _, line := range strings.Split(strings.TrimSuffix(string(before), "\n"), "\n") {
				fmt.Println("-" + line)
			}
			for _, line := range strings.Split(strings.TrimSuffix(string(after), "\n"), "\n") {
				fmt.Println("+" + line)
			}
		} else if *dry || *out == "" {
			fmt.Print(string(after))
		}
		if !*dry && *out != "" {
			if err := os.WriteFile(*out, after, 0600); err != nil { // #nosec G703 -- The operator selects the output configuration file.
				die("%v", err)
			}
		}
	case "validate":
		fs := flag.NewFlagSet("config validate", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		cfg, err := router.LoadConfigForServe(*path)
		if err != nil {
			die("load config: %v", err)
		}
		writeJSON(configSummary(cfg))
	case "diff":
		fs := flag.NewFlagSet("config diff", flag.ExitOnError)
		from := fs.String("from", "", "existing router configuration path (with --api: from set id, empty = prior)")
		to := fs.String("to", "", "candidate router configuration path (with --api: to set id, empty = active)")
		useAPI, api := addAPIFlag(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if *useAPI {
			client := mustAdminAPIClient(api)
			query := url.Values{}
			if strings.TrimSpace(*from) != "" {
				query.Set("from", strings.TrimSpace(*from))
			}
			if strings.TrimSpace(*to) != "" {
				query.Set("to", strings.TrimSpace(*to))
			}
			body, _, err := client.Do(http.MethodGet, "/admin/v1/config/diff?"+query.Encode(), nil, nil)
			if err != nil {
				dieAdmin(err)
			}
			writeRawJSON(body)
			return
		}
		before, after := loadConfig(*from), loadConfig(*to)
		writeJSON(configDiff(before, after))
	case "import":
		fs := flag.NewFlagSet("config import", flag.ExitOnError)
		yamlPath := fs.String("yaml", "", "canonical YAML path to import")
		name := fs.String("name", "", "config set name")
		offline := fs.Bool("offline", false, "access the config database directly (router must be stopped)")
		opts := addConfigDBFlags(fs)
		useAPI, api := addAPIFlag(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*yamlPath) == "" || strings.TrimSpace(*name) == "" {
			die("config import requires --yaml and --name")
		}
		if *offline && *useAPI {
			die("config import cannot combine --offline and --api")
		}
		raw, err := os.ReadFile(*yamlPath)
		if err != nil {
			die("%v", err)
		}
		if !*offline {
			client := mustAdminAPIClient(api)
			body, _, err := client.Do(http.MethodPost, "/admin/v1/config/sets",
				map[string]any{"name": *name, "yaml": string(raw)}, api.revisionMutationHeaders())
			if err != nil {
				dieAdmin(err)
			}
			writeRawJSON(body)
			return
		}
		db, closer, err := openConfigDB(*opts, true)
		if err != nil {
			die("%v", err)
		}
		defer closer()
		if err := recordOfflineConfigOperation(db, "config import", opts.RuntimeScope, opts.Actor); err != nil {
			die("record offline operation: %v", err)
		}
		setID, err := router.ImportCanonicalYAML(db, opts.RuntimeScope, *name, raw, opts.Actor)
		if err != nil {
			die("%v", err)
		}
		writeJSON(map[string]any{"set_id": setID, "runtime_scope": opts.RuntimeScope, "name": *name})
	case "export":
		fs := flag.NewFlagSet("config export", flag.ExitOnError)
		setID := fs.String("set-id", "", "config set id (empty = active)")
		outPath := fs.String("out", "", "output path (default: stdout)")
		offline := fs.Bool("offline", false, "access the config database directly (router must be stopped)")
		opts := addConfigDBFlags(fs)
		useAPI, api := addAPIFlag(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if *offline && *useAPI {
			die("config export cannot combine --offline and --api")
		}
		if !*offline {
			id := strings.TrimSpace(*setID)
			if id == "" {
				id = "active"
			}
			client := mustAdminAPIClient(api)
			body, _, err := client.Do(http.MethodGet, "/admin/v1/config/sets/"+id, nil, nil)
			if err != nil {
				dieAdmin(err)
			}
			if strings.TrimSpace(*outPath) == "" {
				_, _ = os.Stdout.Write(body)
				return
			}
			if err := os.WriteFile(*outPath, body, 0o600); err != nil {
				die("%v", err)
			}
			return
		}
		db, closer, err := openConfigDB(*opts, false)
		if err != nil {
			die("%v", err)
		}
		defer closer()
		var raw []byte
		if strings.TrimSpace(*setID) == "" {
			raw, err = router.LoadActiveCanonicalYAML(db, opts.RuntimeScope)
		} else {
			raw, err = router.ExportCanonicalYAML(db, *setID)
		}
		if err != nil {
			die("%v", err)
		}
		if strings.TrimSpace(*outPath) == "" {
			_, _ = os.Stdout.Write(raw)
			return
		}
		if err := os.WriteFile(*outPath, raw, 0o600); err != nil {
			die("%v", err)
		}
	case "activate":
		fs := flag.NewFlagSet("config activate", flag.ExitOnError)
		setID := fs.String("set-id", "", "config set id to activate")
		offline := fs.Bool("offline", false, "access the config database directly (router must be stopped)")
		opts := addConfigDBFlags(fs)
		useAPI, api := addAPIFlag(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*setID) == "" {
			die("config activate requires --set-id")
		}
		if *offline && *useAPI {
			die("config activate cannot combine --offline and --api")
		}
		if !*offline {
			client := mustAdminAPIClient(api)
			body, _, err := client.Do(http.MethodPost, "/admin/v1/config/sets/"+strings.TrimSpace(*setID)+"/activate",
				map[string]any{}, api.revisionMutationHeaders())
			if err != nil {
				dieAdmin(err)
			}
			writeRawJSON(body)
			return
		}
		db, closer, err := openConfigDB(*opts, true)
		if err != nil {
			die("%v", err)
		}
		defer closer()
		if err := recordOfflineConfigOperation(db, "config activate", opts.RuntimeScope, opts.Actor); err != nil {
			die("record offline operation: %v", err)
		}
		if err := router.ActivateConfigSet(db, opts.RuntimeScope, *setID, opts.Actor); err != nil {
			die("%v", err)
		}
		writeJSON(map[string]any{"set_id": *setID, "runtime_scope": opts.RuntimeScope, "status": "active"})
	case "rollback":
		fs := flag.NewFlagSet("config rollback", flag.ExitOnError)
		setID := fs.String("set-id", "", "prior config set id to reactivate")
		offline := fs.Bool("offline", false, "access the config database directly (router must be stopped)")
		opts := addConfigDBFlags(fs)
		useAPI, api := addAPIFlag(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*setID) == "" {
			die("config rollback requires --set-id")
		}
		if *offline && *useAPI {
			die("config rollback cannot combine --offline and --api")
		}
		if !*offline {
			client := mustAdminAPIClient(api)
			body, _, err := client.Do(http.MethodPost, "/admin/v1/config/rollback",
				map[string]any{"set_id": strings.TrimSpace(*setID)}, api.revisionMutationHeaders())
			if err != nil {
				dieAdmin(err)
			}
			writeRawJSON(body)
			return
		}
		db, closer, err := openConfigDB(*opts, true)
		if err != nil {
			die("%v", err)
		}
		defer closer()
		if err := recordOfflineConfigOperation(db, "config rollback", opts.RuntimeScope, opts.Actor); err != nil {
			die("record offline operation: %v", err)
		}
		if err := router.RollbackConfigSet(db, opts.RuntimeScope, *setID, opts.Actor); err != nil {
			die("%v", err)
		}
		writeJSON(map[string]any{"set_id": *setID, "runtime_scope": opts.RuntimeScope, "status": "active", "action": "rollback"})
	default:
		die("unsupported config command %q", args[0])
	}
}

// groupsCommand drives the Admin API group surface over HTTP (#395). The
// admin credential comes from ROUTER_ADMIN_KEY, ROUTER_ADMIN_KEY_FILE, or
// --admin-key-file; the router URL from --router-url or ROUTER_URL.
func groupsCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl groups <list|show|import-eval|set-targets|add-target|remove-target|bulk-targets|rollback|history|shadow> [flags]")
	}
	if args[0] == "shadow" {
		groupsShadowCommand(args[1:])
		return
	}
	switch args[0] {
	case "list":
		fs, api := addAdminAPIFlags("groups list")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		client := mustAdminAPIClient(api)
		body, _, err := client.Do(http.MethodGet, "/admin/v1/config/groups", nil, nil)
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "show":
		fs, api := addAdminAPIFlags("groups show")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		body, _, err := client.Do(http.MethodGet, "/admin/v1/config/groups/"+name, nil, nil)
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "history":
		fs, api := addAdminAPIFlags("groups history")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		body, _, err := client.Do(http.MethodGet, "/admin/v1/config/groups/"+name+"/history", nil, nil)
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "import-eval":
		virtualImportCommand(args[1:])
	case "set-targets":
		fs, api := addAdminAPIFlags("groups set-targets")
		targets := stringListFlag(fs, "target", "provider/model_ref target (repeatable, ordered)")
		strategy := fs.String("strategy", "", "optional strategy change")
		reason := fs.String("reason", "", "audit reason")
		dryRun := fs.Bool("dry-run", false, "validate and diff only; change nothing")
		force := fs.Bool("force", false, "override require_validation_status (needs config:force)")
		validationStatus := fs.String("validation-status", "", "attest target validation status (for example passed; required by require_validation_status policy)")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		specs := mustTargetSpecs(*targets)
		if v := strings.TrimSpace(*validationStatus); v != "" {
			for _, spec := range specs {
				spec["validation"] = map[string]any{"status": v, "workload": "routerctl-cli", "validated_at": time.Now().UTC().Format("2006-01-02")}
			}
		}
		body, _, err := client.Do(http.MethodPut, "/admin/v1/config/groups/"+name+"/targets", map[string]any{
			"targets": specs, "strategy": *strategy, "reason": *reason, "dry_run": *dryRun, "force": *force,
		}, api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "add-target":
		fs, api := addAdminAPIFlags("groups add-target")
		target := fs.String("target", "", "provider/model_ref to add")
		position := fs.Int("position", -1, "insert position (default: append)")
		reason := fs.String("reason", "", "audit reason")
		dryRun := fs.Bool("dry-run", false, "validate only")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		provider, ref := mustParseTargetFlag(*target)
		payload := map[string]any{
			"target": map[string]any{"provider": provider, "model_ref": ref},
			"reason": *reason, "dry_run": *dryRun,
		}
		if *position >= 0 {
			payload["position"] = *position
		}
		body, _, err := client.Do(http.MethodPost, "/admin/v1/config/groups/"+name+"/targets", payload, api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "bulk-targets":
		fs, api := addAdminAPIFlags("groups bulk-targets")
		changes := stringListFlag(fs, "change", "add=provider/model_ref or remove=provider/model_ref (repeatable, max 100)")
		reason := fs.String("reason", "", "audit reason")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		if len(*changes) == 0 || len(*changes) > 100 {
			die("groups bulk-targets requires between 1 and 100 --change values")
		}
		payload := make([]map[string]any, 0, len(*changes))
		for _, raw := range *changes {
			action, targetRaw, ok := strings.Cut(raw, "=")
			if !ok || (action != "add" && action != "remove") {
				die("invalid --change %q: expected add=provider/model_ref or remove=provider/model_ref", raw)
			}
			provider, ref := mustParseTargetFlag(targetRaw)
			payload = append(payload, map[string]any{"action": action, "target": map[string]any{"provider": provider, "model_ref": ref}})
		}
		body, _, err := mustAdminAPIClient(api).Do(http.MethodPost, "/admin/v1/config/groups/"+name+"/targets:bulk", map[string]any{"changes": payload, "reason": *reason}, api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "remove-target":
		fs, api := addAdminAPIFlags("groups remove-target")
		target := fs.String("target", "", "provider/model_ref to remove")
		reason := fs.String("reason", "", "audit reason")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		provider, ref := mustParseTargetFlag(*target)
		body, _, err := client.Do(http.MethodDelete, "/admin/v1/config/groups/"+name+"/targets/"+provider+"/"+ref,
			map[string]any{"reason": *reason}, api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "rollback":
		fs, api := addAdminAPIFlags("groups rollback")
		setID := fs.String("set-id", "", "prior set id (default: set active before the last change to this group)")
		reason := fs.String("reason", "", "audit reason")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		body, _, err := client.Do(http.MethodPost, "/admin/v1/config/groups/"+name+"/rollback",
			map[string]any{"set_id": *setID, "reason": *reason}, api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	default:
		die("unsupported groups command %q", args[0])
	}
}

func groupsShadowCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl groups shadow <start|status|promote|stop> GROUP [flags]")
	}
	sub := args[0]
	switch sub {
	case "start":
		fs, api := addAdminAPIFlags("groups shadow start")
		target := fs.String("target", "", "provider/model_ref shadow candidate")
		sampleRate := fs.Float64("sample-rate", 0, "fraction of group traffic to shadow, (0,1]")
		maxRequests := fs.Int64("max-requests", 0, "stop after N shadowed requests")
		duration := fs.Int64("duration-seconds", 0, "stop after this many seconds")
		costCap := fs.Float64("cost-cap-usd", 0, "stop at this estimated shadow cost")
		reason := fs.String("reason", "", "audit reason")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		provider, ref := mustParseTargetFlag(*target)
		body, _, err := client.Do(http.MethodPost, "/admin/v1/config/groups/"+name+"/shadow", map[string]any{
			"provider": provider, "model_ref": ref, "sample_rate": *sampleRate,
			"max_requests": *maxRequests, "duration_seconds": *duration, "cost_cap_usd": *costCap, "reason": *reason,
		}, api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	case "status", "promote", "stop":
		fs, api := addAdminAPIFlags("groups shadow " + sub)
		reason := fs.String("reason", "", "audit reason")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		name := groupNameArg(fs)
		client := mustAdminAPIClient(api)
		var body []byte
		var err error
		switch sub {
		case "status":
			body, _, err = client.Do(http.MethodGet, "/admin/v1/config/groups/"+name+"/shadow", nil, nil)
		case "promote":
			body, _, err = client.Do(http.MethodPost, "/admin/v1/config/groups/"+name+"/shadow/promote",
				map[string]any{"reason": *reason}, api.revisionMutationHeaders())
		case "stop":
			body, _, err = client.Do(http.MethodDelete, "/admin/v1/config/groups/"+name+"/shadow",
				map[string]any{"reason": *reason}, api.revisionMutationHeaders())
		}
		if err != nil {
			dieAdmin(err)
		}
		writeRawJSON(body)
	default:
		die("unsupported groups shadow command %q", sub)
	}
}

// adminAPIFlags bundles the shared Admin API flags.
type adminAPIFlags struct {
	routerURL      *string
	socketPath     *string
	adminKeyFile   *string
	ifMatch        *string
	idempotencyKey *string
}

func addAdminAPIFlags(name string) (*flag.FlagSet, *adminAPIFlags) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	api := &adminAPIFlags{
		routerURL:      fs.String("router-url", "", "router base URL (or ROUTER_URL)"),
		socketPath:     fs.String("socket", "", "admin Unix socket path"),
		adminKeyFile:   fs.String("admin-key-file", "", "mode-0600 file holding the admin key (or ROUTER_ADMIN_KEY)"),
		ifMatch:        fs.String("if-match", "", "If-Match runtime revision precondition"),
		idempotencyKey: fs.String("idempotency-key", "", "idempotency key (default: generated for mutations)"),
	}
	return fs, api
}

// mutationHeaders builds If-Match / Idempotency-Key headers for writes.
func (f *adminAPIFlags) mutationHeaders() map[string]string {
	headers := map[string]string{}
	if v := strings.TrimSpace(*f.ifMatch); v != "" {
		headers["If-Match"] = v
	}
	if v := strings.TrimSpace(*f.idempotencyKey); v != "" {
		headers["Idempotency-Key"] = v
	} else {
		headers["Idempotency-Key"] = smartrouterctl.NewIdempotencyKey()
	}
	return headers
}

// revisionMutationHeaders discovers the current revision only when the operator
// has not supplied one. A concurrent change still fails the subsequent write.
func (f *adminAPIFlags) revisionMutationHeaders() map[string]string {
	headers := f.mutationHeaders()
	if headers["If-Match"] != "" {
		return headers
	}
	etag, err := mustAdminAPIClient(f).CurrentConfigETag()
	if err != nil {
		dieAdmin(err)
	}
	headers["If-Match"] = etag
	return headers
}

func mustAdminAPIClient(api *adminAPIFlags) *smartrouterctl.AdminAPIClient {
	socketPath := ""
	if api.socketPath != nil {
		socketPath = *api.socketPath
	}
	client, err := smartrouterctl.NewAdminAPIClientWithSocket(*api.routerURL, *api.adminKeyFile, socketPath)
	if err != nil {
		die("%v", err)
	}
	return client
}

func groupNameArg(fs *flag.FlagSet) string {
	if fs.NArg() != 1 || strings.TrimSpace(fs.Arg(0)) == "" {
		die("%s requires exactly one group name", fs.Name())
	}
	return strings.TrimSpace(fs.Arg(0))
}

func mustParseTargetFlag(raw string) (provider, ref string) {
	provider, ref, err := smartrouterctl.ParseGroupTargetFlag(raw)
	if err != nil {
		die("%v", err)
	}
	return provider, ref
}

func mustTargetSpecs(raw []string) []map[string]any {
	if len(raw) == 0 {
		die("at least one --target is required")
	}
	specs := make([]map[string]any, 0, len(raw))
	for _, value := range raw {
		provider, ref := mustParseTargetFlag(value)
		specs = append(specs, map[string]any{"provider": provider, "model_ref": ref})
	}
	return specs
}

// stringListFlag collects a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

func stringListFlag(fs *flag.FlagSet, name, usage string) *[]string {
	list := &stringList{}
	fs.Var(list, name, usage)
	return (*[]string)(list)
}

func writeRawJSON(body []byte) {
	var out bytes.Buffer
	if err := json.Indent(&out, body, "", "  "); err != nil {
		fmt.Print(string(body))
		return
	}
	fmt.Println(out.String())
}

func dieAdmin(err error) {
	var apiErr *smartrouterctl.AdminAPIError
	if errors.As(err, &apiErr) {
		fmt.Fprintln(os.Stderr, apiErr.Error())
		os.Exit(1)
	}
	die("%v", err)
}

// addAPIFlag adds --api plus the Admin API connection flags to a config
// subcommand, switching it from direct database access to HTTP (#395).
func addAPIFlag(fs *flag.FlagSet) (*bool, *adminAPIFlags) {
	useAPI := fs.Bool("api", false, "run this online operation through the Admin API over HTTP")
	api := &adminAPIFlags{
		routerURL:      fs.String("router-url", "", "router base URL (or ROUTER_URL)"),
		socketPath:     fs.String("socket", "", "admin Unix socket path"),
		adminKeyFile:   fs.String("admin-key-file", "", "mode-0600 file holding the admin key (or ROUTER_ADMIN_KEY)"),
		ifMatch:        fs.String("if-match", "", "If-Match runtime revision precondition"),
		idempotencyKey: fs.String("idempotency-key", "", "idempotency key (default: generated for mutations)"),
	}
	return useAPI, api
}

func addConfigDBFlags(fs *flag.FlagSet) *smartrouterctl.ConfigDBOptions {
	opts := &smartrouterctl.ConfigDBOptions{}
	fs.StringVar(&opts.Driver, "driver", "sqlite", "config control-plane driver")
	fs.StringVar(&opts.Path, "db", "", "sqlite config control-plane path")
	fs.StringVar(&opts.DSN, "dsn", "", "postgres config control-plane dsn (prefer --dsn-env)")
	fs.StringVar(&opts.DSNEnv, "dsn-env", "", "environment variable holding the postgres dsn")
	fs.StringVar(&opts.RuntimeScope, "scope", "prod", "runtime scope")
	fs.StringVar(&opts.Actor, "actor", "operator", "audit actor")
	return opts
}

func offlineConfigOperationUnsupported(goos, driver string, exclusive bool) bool {
	driver = strings.ToLower(strings.TrimSpace(driver))
	if driver == "" {
		driver = "sqlite"
	}
	return goos == "windows" && exclusive && driver == "sqlite"
}

func openConfigDB(opts smartrouterctl.ConfigDBOptions, exclusive bool) (*gorm.DB, func() error, error) {
	if offlineConfigOperationUnsupported(runtime.GOOS, opts.Driver, exclusive) {
		return nil, nil, fmt.Errorf("offline SQLite mutations are unavailable on Windows; use the Admin API")
	}
	// --dsn-env keeps the DSN out of the process argument list.
	if opts.DSNEnv != "" {
		opts.DSN = os.Getenv(opts.DSNEnv)
	}
	if err := opts.Validate(); err != nil {
		return nil, nil, err
	}
	var lock *os.File
	var pgUnlock func() error
	if strings.EqualFold(strings.TrimSpace(opts.Driver), "sqlite") {
		var err error
		lock, err = router.AcquireUsageRuntimeLock(opts.Path, exclusive)
		if err != nil {
			return nil, nil, err
		}
	}
	db, closer, err := router.OpenConfigControlPlaneDB(opts.UsageDBConfig())
	if err != nil {
		if lock != nil {
			_ = lock.Close()
		}
		return nil, nil, err
	}
	if !strings.EqualFold(strings.TrimSpace(opts.Driver), "sqlite") {
		pgUnlock, err = router.AcquirePostgresConfigRuntimeLock(db, !exclusive)
		if err != nil {
			_ = closer()
			return nil, nil, err
		}
	}
	return db, func() error {
		closeErr := closer()
		if lock != nil {
			_ = lock.Close()
		}
		if pgUnlock != nil {
			_ = pgUnlock()
		}
		return closeErr
	}, nil
}

func recordOfflineConfigOperation(db *gorm.DB, command, scope, actor string) error {
	return router.RecordOfflineConfigMaintenance(db, command, scope, actor)
}

func callersCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl callers <list|update|delete|generate|revoke|rotate|migrate-legacy|hash|verify> [flags]")
	}
	switch args[0] {
	case "delete":
		fs, api := addAdminAPIFlags("callers delete")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		id := fs.Arg(0)
		if fs.NArg() != 1 || id == "." || id == ".." || strings.Contains(id, "/") || strings.TrimSpace(id) == "" {
			die("usage: callers delete [admin flags] CALLER_ID")
		}
		body, _, err := mustAdminAPIClient(api).Do(http.MethodDelete, "/admin/v1/callers/"+url.PathEscape(id), nil, api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		fmt.Println(string(body))
	case "update":
		fs, api := addAdminAPIFlags("callers update")
		file := fs.String("file", "", "JSON patch document")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if fs.NArg() != 1 || *file == "" {
			die("usage: callers update --file PATCH.json [admin flags] CALLER_ID")
		}
		f, err := os.Open(*file)
		if err != nil {
			die("open caller update: %v", err)
		}
		defer f.Close()
		raw, err := io.ReadAll(io.LimitReader(f, (64<<10)+1))
		if err != nil || len(raw) > 64<<10 || !json.Valid(raw) {
			die("caller update requires a JSON document of at most 64 KiB")
		}
		id := fs.Arg(0)
		if id == "." || id == ".." || strings.Contains(id, "/") || strings.TrimSpace(id) == "" {
			die("invalid caller id")
		}
		body, _, err := mustAdminAPIClient(api).Do(http.MethodPatch, "/admin/v1/callers/"+url.PathEscape(id), json.RawMessage(raw), api.revisionMutationHeaders())
		if err != nil {
			dieAdmin(err)
		}
		fmt.Println(string(body))
	case "list":
		path, online := readAdminSource("callers list", args[1:])
		if online != nil {
			writeOnlineAdminList(online, "callers", "callers", "metrum.ai/smartrouter-caller-list/v2")
			return
		}
		cfg := loadConfigRaw(*path)
		rows := make([]map[string]any, 0, len(cfg.Callers))
		for _, caller := range cfg.Callers {
			rows = append(rows, map[string]any{
				"id": caller.ID, "status": caller.Status, "allow": caller.Allow,
				"owner_user": caller.OwnerUser, "project": caller.Project, "environment": caller.Environment,
			})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i]["id"].(string) < rows[j]["id"].(string) })
		writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-caller-list/v1", "source": "local-file", "data": rows})
	case "generate":
		fs := flag.NewFlagSet("callers generate", flag.ExitOnError)
		owner := fs.String("owner-user", "", "caller owner user id")
		project := fs.String("project", "", "caller project name")
		environment := fs.String("env", "dev", "caller environment")
		key := fs.String("key", "", "visible key slug")
		allow := fs.String("allow", "", "comma-separated allowed model groups")
		tokenOut := fs.String("token-out", "", "new mode-0600 token file; must not already exist")
		configPath := routerConfigFlag(fs, "optional config to merge hashed caller into")
		writeCfg := fs.Bool("write", false, "merge hashed caller into --config")
		replaceCfg := fs.Bool("replace", false, "with --write, replace an existing caller that has the same id")
		hashIterations := addTokenHashFlags(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*tokenOut) == "" {
			die("token-out is required")
		}
		if *replaceCfg && !*writeCfg {
			die("--replace requires --write")
		}
		// Load the target config before minting so a broken or missing config
		// cannot leave a token file behind for a caller that was never written.
		var cfg *router.Config
		if *writeCfg {
			if strings.TrimSpace(*configPath) == "" {
				die("--write requires --config")
			}
			cfg = loadConfigRaw(*configPath)
		}
		generated, err := router.GenerateCallerToken(router.TokenGenerateOptions{
			OwnerUser: *owner, Project: *project, Environment: *environment, KeySlug: *key, Allow: splitCSV(*allow),
			HashIterations: *hashIterations,
		})
		if err != nil {
			die("generate caller token: %v", err)
		}
		// Callers are credentials: a silently replaced entry invalidates a token
		// another process already holds (#755). Refuse before writing anything.
		if *writeCfg {
			for _, existing := range cfg.Callers {
				if existing.ID != generated.Caller.ID {
					continue
				}
				if !*replaceCfg {
					die("caller %q already exists in %s; refusing to replace its credential (pass --replace to replace that caller, or a distinct --owner-user/--project/--env for a separate caller)", generated.Caller.ID, *configPath)
				}
				generated.Caller.Quota = existing.Quota
				generated.Caller.Key = existing.Key
				break
			}
			if _, err := cfg.ResolveCallerQuota(generated.Caller); err != nil {
				die("caller %q quota: %v", generated.Caller.ID, err)
			}
		}
		if err := writeNewPrivateFile(*tokenOut, []byte(generated.Token+"\n")); err != nil {
			die("write token: %v", err)
		}
		activation := "configuration-controller-required"
		backup := ""
		callerAction := ""
		if *writeCfg {
			smartrouterctl.EnsureAccountDirectory(cfg, generated.Caller.OwnerUser, generated.Caller.Project)
			if *replaceCfg {
				replaced, err := smartrouterctl.UpsertCaller(cfg, generated.Caller)
				if err != nil {
					die("replace caller: %v", err)
				}
				if replaced {
					callerAction = "replaced"
				} else {
					callerAction = "added"
				}
			} else if err := smartrouterctl.MergeCaller(cfg, generated.Caller); err != nil {
				die("merge caller: %v", err)
			} else {
				callerAction = "added"
			}
			backup, err = smartrouterctl.WriteConfigAtomic(*configPath, cfg)
			if err != nil {
				die("write config: %v", err)
			}
			activation = "local-config-written-restart-required"
		}
		out := map[string]any{
			"schema": "metrum.ai/smartrouter-caller-grant/v1", "caller_id": generated.Caller.ID,
			"token_id": generated.TokenID, "allowed_model_groups": generated.Caller.Allow,
			"token_file": filepath.Base(*tokenOut), "activation": activation,
			"token_hash_format": tokenHashFormat(),
		}
		if backup != "" {
			out["config_backup"] = filepath.Base(backup)
		}
		if callerAction != "" {
			out["caller_action"] = callerAction
		}
		writeJSON(out)
	case "revoke":
		fs := flag.NewFlagSet("callers revoke", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		id := fs.String("id", "", "caller id")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		cfg := loadConfigRaw(*path)
		if err := smartrouterctl.RevokeCaller(cfg, *id); err != nil {
			die("%v", err)
		}
		backup, err := smartrouterctl.WriteConfigAtomic(*path, cfg)
		if err != nil {
			die("write config: %v", err)
		}
		writeJSON(map[string]any{
			"schema": "metrum.ai/smartrouter-caller-revoke/v1", "caller_id": *id, "status": "disabled",
			"config_backup": filepath.Base(backup), "activation": "local-config-written-restart-required",
		})
	case "rotate":
		fs := flag.NewFlagSet("callers rotate", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		id := fs.String("id", "", "caller id")
		tokenOut := fs.String("token-out", "", "new mode-0600 token file")
		reactivate := fs.Bool("reactivate", false, "explicitly enable the caller and clear its revocation marker after rotation")
		hashIterations := addTokenHashFlags(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*tokenOut) == "" {
			die("token-out is required")
		}
		cfg, err := smartrouterctl.LoadConfigRawForCallerMigration(*path)
		if err != nil {
			die("load config: %v", err)
		}
		var existing *router.CallerConfig
		for i := range cfg.Callers {
			if cfg.Callers[i].ID == *id {
				existing = &cfg.Callers[i]
				break
			}
		}
		if existing == nil {
			die("caller %q not found", *id)
		}
		generated, err := router.GenerateCallerToken(router.TokenGenerateOptions{
			OwnerUser: existing.OwnerUser, Project: existing.Project, Environment: existing.Environment,
			KeySlug: "rot" + time.Now().UTC().Format("150405"), Allow: append([]string(nil), existing.Allow...),
			HashIterations: *hashIterations,
		})
		if err != nil {
			die("generate caller token: %v", err)
		}
		if err := writeNewPrivateFile(*tokenOut, []byte(generated.Token+"\n")); err != nil {
			die("write token: %v", err)
		}
		if err := smartrouterctl.RotateCallerTokenHash(cfg, *id, generated.TokenHash, generated.TokenID); err != nil {
			die("%v", err)
		}
		if *reactivate {
			if err := smartrouterctl.ReactivateCaller(cfg, *id); err != nil {
				die("%v", err)
			}
		}
		backup, err := smartrouterctl.WriteConfigAtomic(*path, cfg)
		if err != nil {
			die("write config: %v", err)
		}
		writeJSON(map[string]any{
			"schema": "metrum.ai/smartrouter-caller-rotate/v1", "caller_id": *id, "token_id": generated.TokenID,
			"token_file": filepath.Base(*tokenOut), "config_backup": filepath.Base(backup),
			"activation": "local-config-written-restart-required", "token_hash_format": tokenHashFormat(),
		})
	case "migrate-legacy":
		fs := flag.NewFlagSet("callers migrate-legacy", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		id := fs.String("id", "", "caller id")
		tokenFile := fs.String("token-file", "", "private file containing the existing raw token, or - to read stdin")
		removeDisabled := fs.Bool("remove-disabled", false, "remove an entire disabled or revoked legacy caller for v4.8 compatibility")
		iterations := addTokenHashFlags(fs)
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		cfg, err := smartrouterctl.LoadConfigRawForCallerMigration(*path)
		if err != nil {
			die("load config: %v", err)
		}
		var existing *router.CallerConfig
		for i := range cfg.Callers {
			if cfg.Callers[i].ID == *id {
				existing = &cfg.Callers[i]
				break
			}
		}
		if existing == nil {
			die("caller %q not found", *id)
		}
		if strings.TrimSpace(existing.TokenSHA256) == "" {
			die("caller %q has no legacy verifier to migrate", *id)
		}
		disabledOrRevoked := strings.EqualFold(strings.TrimSpace(existing.Status), "disabled") || existing.RevokedTokenHash != ""
		if *removeDisabled && !disabledOrRevoked {
			die("caller %q is active; --remove-disabled applies only to disabled or revoked callers", *id)
		}
		if disabledOrRevoked {
			if !*removeDisabled {
				die("caller %q is disabled or revoked; use --remove-disabled to delete its entry and preserve v4.8 compatibility", *id)
			}
			if err := smartrouterctl.RemoveDisabledLegacyCaller(cfg, *id); err != nil {
				die("remove caller: %v", err)
			}
			backup, err := smartrouterctl.WriteConfigAtomic(*path, cfg)
			if err != nil {
				die("write config: %v", err)
			}
			writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-caller-migrate-legacy/v1", "caller_id": *id, "status": "removed-disabled-or-revoked", "config_backup": filepath.Base(backup), "activation": "local-config-written-restart-required"})
			return
		}
		if strings.TrimSpace(*tokenFile) == "" {
			die("--token-file is required for active callers (use - to read stdin)")
		}
		token := readTokenFileOrStdin(*tokenFile)
		matches, err := matchesLegacyCallerSHA256(token, existing.TokenSHA256)
		if err != nil || !matches {
			die("supplied token does not match caller %q legacy verifier", *id)
		}
		tokenID, ok := router.CallerTokenIDFromToken(token)
		if !ok {
			die("existing token cannot be migrated in place because it lacks the <token_id>_<secret> shape; use callers rotate")
		}
		tokenHash, err := router.HashCallerToken(token, nil, *iterations)
		if err != nil {
			die("hash caller token: %v", err)
		}
		migrated, err := smartrouterctl.MigrateLegacyCallerTokenHash(cfg, *id, tokenHash, tokenID)
		if err != nil {
			die("%v", err)
		}
		if !migrated {
			die("caller %q became disabled or revoked during migration", *id)
		}
		backup, err := smartrouterctl.WriteConfigAtomic(*path, cfg)
		if err != nil {
			die("write config: %v", err)
		}
		writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-caller-migrate-legacy/v1", "caller_id": *id, "token_id": tokenID, "config_backup": filepath.Base(backup), "activation": "local-config-written-restart-required", "token_hash_format": tokenHashFormat()})
	case "hash":
		// Converts an existing token to token_hash without rotating it. The
		// router finds token_hash callers by the "<token_id>_" prefix, so only
		// tokens with that shape can be converted; anything else would lock
		// the caller out.
		fs := flag.NewFlagSet("callers hash", flag.ExitOnError)
		tokenFile := fs.String("token-file", "", "file containing the raw caller token")
		iterations := fs.Int("hash-iterations", router.CallerTokenHashDefaultIterations, "PBKDF2-SHA3-512 iterations")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		token := readTokenFile(*tokenFile)
		tokenID, ok := router.CallerTokenIDFromToken(token)
		if !ok {
			fmt.Fprintln(os.Stderr, "token does not have the <token_id>_<secret> shape (rtr_metrum_<user>_<project>_<env>_<key>_<secret>) that token_hash lookup requires; rotate it with `metrum-ai-routerctl callers rotate`")
			os.Exit(1)
		}
		tokenHash, err := router.HashCallerToken(token, nil, *iterations)
		if err != nil {
			die("hash caller token: %v", err)
		}
		writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-caller-token-hash/v1", "token_hash": tokenHash, "token_id": tokenID,
			"note": "set token_hash and token_id on the caller"})
	case "verify":
		fs := flag.NewFlagSet("callers verify", flag.ExitOnError)
		tokenFile := fs.String("token-file", "", "file containing the raw caller token")
		tokenHash := fs.String("token-hash", "", "token_hash value to check; alternative to --config/--id")
		path := routerConfigFlag(fs, "router configuration path")
		id := fs.String("id", "", "caller id in --config")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		token := readTokenFile(*tokenFile)
		encoded := strings.TrimSpace(*tokenHash)
		if encoded == "" {
			if strings.TrimSpace(*path) == "" || strings.TrimSpace(*id) == "" {
				die("verify requires --token-hash or --config with --id")
			}
			cfg := loadConfigRaw(*path)
			tokenID := ""
			for _, caller := range cfg.Callers {
				if caller.ID == *id {
					encoded = strings.TrimSpace(caller.TokenHash)
					tokenID = strings.TrimSpace(caller.TokenID)
				}
			}
			if encoded == "" {
				die("caller %q has no token_hash", *id)
			}
			// Match the router: token_hash callers are found only by the
			// "<token_id>_" prefix, so a token without it never authenticates.
			reason := ""
			if tokenID == "" {
				reason = "caller has no token_id; token_hash callers require one"
			} else if !strings.HasPrefix(token, tokenID+"_") {
				reason = "token does not start with " + tokenID + "_"
			}
			if reason != "" {
				writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-caller-token-verify/v1", "match": false, "reason": reason})
				os.Exit(1)
			}
		}
		ok, err := router.VerifyCallerTokenHash(encoded, token)
		if err != nil {
			die("invalid token_hash: %v", err)
		}
		writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-caller-token-verify/v1", "match": ok})
		if !ok {
			os.Exit(1)
		}
	default:
		die("unsupported callers command %q", args[0])
	}
}

// adminkeysCommand provisions dedicated admin API keys (#350). The raw key
// is written once to a new mode-0600 file; only the PBKDF2 verifier is
// printed for the key_hash_env environment variable.
func adminkeysCommand(args []string) {
	if len(args) == 0 || args[0] != "generate" {
		die("usage: metrum-ai-routerctl adminkeys <generate> [flags]")
	}
	fs := flag.NewFlagSet("adminkeys generate", flag.ExitOnError)
	keyID := fs.String("key-id", "", "admin key id ([a-z0-9-], becomes rtr_admin_<key-id>_<secret>)")
	tokenOut := fs.String("token-out", "", "new mode-0600 key file; must not already exist")
	permissions := fs.String("permissions", "config:read", "comma-separated admin permissions")
	domain := fs.String("domain", "default", "authorization domain for the admin key subject")
	iterations := fs.Int("hash-iterations", router.CallerTokenHashDefaultIterations, "PBKDF2-SHA3-512 iterations")
	fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
	if strings.TrimSpace(*tokenOut) == "" {
		die("token-out is required")
	}
	generated, err := router.GenerateAdminAPIKey(*keyID, nil, *iterations)
	if err != nil {
		die("generate admin key: %v", err)
	}
	if err := writeNewPrivateFile(*tokenOut, []byte(generated.Token+"\n")); err != nil {
		die("write admin key: %v", err)
	}
	snippet := []string{"api_keys:", "  - key_id: " + generated.KeyID, "    key_hash_env: ROUTER_ADMIN_KEY_" + strings.ToUpper(strings.ReplaceAll(generated.KeyID, "-", "_")) + "_HASH", "    domain: " + strings.TrimSpace(*domain), "    permissions:"}
	for _, permission := range splitCSV(*permissions) {
		snippet = append(snippet, "      - "+permission)
	}
	writeJSON(map[string]any{
		"schema":         "metrum.ai/router-admin-key-generate/v1",
		"key_id":         generated.KeyID,
		"token_hash":     generated.TokenHash,
		"key_file":       filepath.Base(*tokenOut),
		"config_snippet": strings.Join(snippet, "\n"),
		"note":           "store token_hash in the key_hash_env environment variable; the raw key exists only in the key file",
	})
}

func providersCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl providers <list|upsert|remove> [flags]")
	}
	switch args[0] {
	case "list":
		path, online := readAdminSource("providers list", args[1:])
		if online != nil {
			writeOnlineAdminList(online, "providers", "providers", "metrum.ai/smartrouter-provider-list/v2")
			return
		}
		cfg := loadConfigRaw(*path)
		rows := make([]map[string]any, 0, len(cfg.Provider))
		for name, provider := range cfg.Provider {
			rows = append(rows, map[string]any{
				"name": name, "base_url": redactURLCredentials(provider.BaseURL), "dialect": provider.Dialect,
				"api_key_env": redactEnvReference(provider.APIKeyEnv), "model_count": len(provider.Models),
			})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i]["name"].(string) < rows[j]["name"].(string) })
		writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-provider-list/v1", "source": "local-file", "data": rows})
	case "upsert":
		fs := flag.NewFlagSet("providers upsert", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		name := fs.String("name", "", "provider name")
		baseURL := fs.String("base-url", "", "upstream base URL")
		dialect := fs.String("dialect", "openai-chat", "upstream dialect")
		apiKeyEnv := fs.String("api-key-env", "", "environment variable name for api_key")
		modelRef := fs.String("model-ref", "", "provider model map key")
		modelID := fs.String("model", "", "served model id")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		cfg := loadConfigRaw(*path)
		provider := router.ProviderConfig{
			BaseURL: *baseURL, Dialect: *dialect, APIKeyEnv: *apiKeyEnv, AuthScheme: "bearer",
			Models: map[string]router.ProviderModel{},
		}
		if strings.TrimSpace(*apiKeyEnv) != "" {
			provider.APIKey = "${" + strings.TrimSpace(*apiKeyEnv) + "}"
		}
		if existing, ok := cfg.Provider[*name]; ok {
			provider.Models = existing.Models
			if provider.Models == nil {
				provider.Models = map[string]router.ProviderModel{}
			}
			if strings.TrimSpace(*baseURL) == "" {
				provider.BaseURL = existing.BaseURL
			}
			if strings.TrimSpace(*apiKeyEnv) == "" {
				provider.APIKeyEnv = existing.APIKeyEnv
				provider.APIKey = existing.APIKey
			}
		}
		if strings.TrimSpace(*modelRef) != "" {
			served := strings.TrimSpace(*modelID)
			if served == "" {
				served = *modelRef
			}
			provider.Models[*modelRef] = router.ProviderModel{Model: served}
		}
		if err := smartrouterctl.UpsertProvider(cfg, *name, provider); err != nil {
			die("%v", err)
		}
		backup, err := smartrouterctl.WriteConfigAtomic(*path, cfg)
		if err != nil {
			die("write config: %v", err)
		}
		writeJSON(map[string]any{
			"schema": "metrum.ai/smartrouter-provider-upsert/v1", "name": *name,
			"base_url": redactURLCredentials(provider.BaseURL), "config_backup": filepath.Base(backup),
			"activation": "local-config-written-restart-required",
		})
	case "remove":
		fs := flag.NewFlagSet("providers remove", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		name := fs.String("name", "", "provider name")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		cfg := loadConfigRaw(*path)
		if err := smartrouterctl.RemoveProvider(cfg, *name); err != nil {
			die("%v", err)
		}
		backup, err := smartrouterctl.WriteConfigAtomic(*path, cfg)
		if err != nil {
			die("write config: %v", err)
		}
		writeJSON(map[string]any{
			"schema": "metrum.ai/smartrouter-provider-remove/v1", "name": *name,
			"config_backup": filepath.Base(backup), "activation": "local-config-written-restart-required",
		})
	default:
		die("unsupported providers command %q", args[0])
	}
}

func modelsCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl models <list|upsert-group|set-targets> [flags]")
	}
	switch args[0] {
	case "list":
		path, online := readAdminSource("models list", args[1:])
		if online != nil {
			writeOnlineAdminList(online, "config/groups", "groups", "metrum.ai/smartrouter-model-list/v2")
			return
		}
		cfg := loadConfigRaw(*path)
		groups := make([]map[string]any, 0, len(cfg.Models))
		for name, group := range cfg.Models {
			groups = append(groups, map[string]any{"name": name, "strategy": group.Strategy, "target_count": len(group.Targets)})
		}
		sort.Slice(groups, func(i, j int) bool { return groups[i]["name"].(string) < groups[j]["name"].(string) })
		writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-model-list/v1", "source": "local-file", "data": groups})
	case "upsert-group", "set-targets":
		fs := flag.NewFlagSet("models upsert-group", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		name := fs.String("name", "", "model group name")
		strategy := fs.String("strategy", "static", "routing strategy")
		targetsRaw := fs.String("targets", "", "comma-separated provider:model_ref[:weight]")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		targets, err := parseTargets(*targetsRaw)
		if err != nil {
			die("%v", err)
		}
		cfg := loadConfigRaw(*path)
		if err := smartrouterctl.UpsertModelGroup(cfg, *name, *strategy, targets); err != nil {
			die("%v", err)
		}
		backup, err := smartrouterctl.WriteConfigAtomic(*path, cfg)
		if err != nil {
			die("write config: %v", err)
		}
		writeJSON(map[string]any{
			"schema": "metrum.ai/smartrouter-model-group-upsert/v1", "name": *name, "strategy": *strategy,
			"target_count": len(targets), "config_backup": filepath.Base(backup),
			"activation": "local-config-written-restart-required",
		})
	default:
		die("unsupported models command %q", args[0])
	}
}

func readAdminSource(name string, args []string) (*string, *smartrouterctl.AdminAPIClient) {
	fs, api := addAdminAPIFlags(name)
	path := routerConfigFlag(fs, "router configuration path")
	offline := fs.Bool("offline", false, "read local configuration")
	fs.Parse(args) // #nosec G104 -- This FlagSet exits on parse errors.
	if fs.NArg() != 0 {
		die("unexpected arguments for %s", name)
	}
	explicitOnline := flagProvided(fs, "router-url") || flagProvided(fs, "socket") || flagProvided(fs, "admin-key-file")
	if *offline || flagProvided(fs, "config") {
		if explicitOnline {
			die("choose local or online configuration")
		}
		return path, nil
	}
	if explicitOnline || (os.Getenv("ROUTER_URL") != "" && (os.Getenv("ROUTER_ADMIN_KEY_FILE") != "" || os.Getenv("ROUTER_ADMIN_KEY") != "")) {
		return path, mustAdminAPIClient(api)
	}
	if os.Getenv("ROUTER_URL") != "" {
		fmt.Fprintln(os.Stderr, "ROUTER_URL is set without an admin credential; reading local configuration")
	}
	return path, nil
}

func readOnlineAdminDocument(client *smartrouterctl.AdminAPIClient, path string) map[string]json.RawMessage {
	response, _, err := client.Do(http.MethodGet, "/admin/v1/"+path, nil, nil)
	if err != nil {
		dieAdmin(err)
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(response, &doc) != nil || doc == nil {
		die("invalid admin response")
	}
	return doc
}

func writeOnlineAdminList(client *smartrouterctl.AdminAPIClient, path, field, schema string) {
	doc := readOnlineAdminDocument(client, path)
	rows := doc[field]
	if len(rows) == 0 {
		die("admin response missing list")
	}
	writeJSON(map[string]any{"schema": schema, "source": "admin-api", "data": rows})
}

func statusCommand(args []string) {
	path, online := readAdminSource("status", args)
	if online != nil {
		status := readOnlineAdminDocument(online, "config/status")
		writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-customer-status/v2", "authority": "active-admin-api", "source": "admin-api", "config": status})
		return
	}
	cfg := loadConfig(*path)
	writeJSON(map[string]any{"schema": "metrum.ai/smartrouter-customer-status/v1", "config": configSummary(cfg), "authority": "local-file-owned", "source": "local-file"})
}

func usageCommand(args []string) {
	if len(args) == 0 {
		die("usage: metrum-ai-routerctl usage <summary|backup|restore> [flags]")
	}
	switch args[0] {
	case "summary":
		fs := flag.NewFlagSet("usage summary", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		since := fs.Duration("since", 24*time.Hour, "summary window")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		cfg := loadInstanceUsageConfig(*path)
		if cfg.Server.UsageDB.Enable == nil || !*cfg.Server.UsageDB.Enable {
			die("usage database is disabled")
		}
		to := time.Now().UTC()
		markdown, err := router.GenerateUsageMarkdown(router.UsageReportOptions{
			Driver: cfg.Server.UsageDB.Driver, DBPath: cfg.Server.UsageDB.Path, DSN: cfg.Server.UsageDB.DSN,
			MigrationPolicy: cfg.Server.UsageDB.MigrationPolicy, From: to.Add(-*since), To: to,
		})
		if err != nil {
			die("generate usage summary: %v", err)
		}
		fmt.Print(markdown)
	case "backup":
		fs := flag.NewFlagSet("usage backup", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		out := fs.String("out", "", "destination sqlite path")
		confirm := fs.Bool("confirm-offline", false, "confirm router is stopped and SQLite is exclusive")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*out) == "" {
			die("--out is required")
		}
		cfg := loadInstanceUsageConfig(*path)
		result, err := smartrouterctl.BackupSQLiteUsage(cfg, smartrouterctl.InstanceFile(cfg, *out), *confirm)
		if err != nil {
			die("%v", err)
		}
		writeJSON(result)
	case "restore":
		fs := flag.NewFlagSet("usage restore", flag.ExitOnError)
		path := routerConfigFlag(fs, "router configuration path")
		from := fs.String("from", "", "backup sqlite path")
		confirm := fs.Bool("confirm-offline", false, "confirm router is stopped and SQLite is exclusive")
		fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
		if strings.TrimSpace(*from) == "" {
			die("--from is required")
		}
		cfg := loadInstanceUsageConfig(*path)
		result, err := smartrouterctl.RestoreSQLiteUsage(cfg, smartrouterctl.InstanceFile(cfg, *from), *confirm)
		if err != nil {
			die("%v", err)
		}
		writeJSON(result)
	default:
		die("unsupported usage command %q", args[0])
	}
}

func blueprintCommand(args []string) {
	if len(args) == 0 || args[0] != "render" {
		die("usage: metrum-ai-routerctl blueprint render --intent PATH --out DIR")
	}
	fs := flag.NewFlagSet("blueprint render", flag.ExitOnError)
	intentPath := fs.String("intent", "", "stack intent YAML path")
	outDir := fs.String("out", "", "output directory")
	fs.Parse(args[1:]) // #nosec G104 -- This FlagSet exits on parse errors.
	intent, err := smartrouterctl.LoadIntent(*intentPath)
	if err != nil {
		die("load intent: %v", err)
	}
	result, err := smartrouterctl.RenderBlueprint(intent, *outDir)
	if err != nil {
		die("render blueprint: %v", err)
	}
	writeJSON(result)
}

func parseTargets(raw string) ([]router.Target, error) {
	parts := splitCSV(raw)
	if len(parts) == 0 {
		return nil, fmt.Errorf("--targets is required (provider:model_ref[:weight])")
	}
	out := make([]router.Target, 0, len(parts))
	for _, part := range parts {
		fields := strings.Split(part, ":")
		if len(fields) < 2 {
			return nil, fmt.Errorf("invalid target %q", part)
		}
		weight := 100
		if len(fields) >= 3 {
			if _, err := fmt.Sscanf(fields[2], "%d", &weight); err != nil || weight <= 0 {
				return nil, fmt.Errorf("invalid weight in target %q", part)
			}
		}
		out = append(out, router.Target{Provider: fields[0], ModelRef: fields[1], Weight: weight})
	}
	return out, nil
}

func loadConfig(path string) *router.Config {
	if strings.TrimSpace(path) == "" {
		die("config is required")
	}
	cfg, err := router.LoadConfig(path)
	if err != nil {
		die("load config: %v", err)
	}
	return cfg
}

func loadConfigRaw(path string) *router.Config {
	cfg, err := smartrouterctl.LoadConfigRaw(path)
	if err != nil {
		die("load config: %v", err)
	}
	return cfg
}

func configSummary(cfg *router.Config) map[string]any {
	groups, callers := sortedGroups(cfg), sortedCallerIDs(cfg)
	return map[string]any{"schema": "metrum.ai/smartrouter-config-summary/v1", "valid": true, "model_groups": groups, "caller_ids": callers, "provider_count": len(cfg.Provider)}
}

func configDiff(before, after *router.Config) map[string]any {
	return map[string]any{"schema": "metrum.ai/smartrouter-config-diff/v1", "model_groups": setDiff(sortedGroups(before), sortedGroups(after)), "caller_ids": setDiff(sortedCallerIDs(before), sortedCallerIDs(after)), "provider_count": map[string]int{"before": len(before.Provider), "after": len(after.Provider)}}
}

func sortedGroups(cfg *router.Config) []string {
	out := make([]string, 0, len(cfg.Models))
	for name := range cfg.Models {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
func sortedCallerIDs(cfg *router.Config) []string {
	out := make([]string, 0, len(cfg.Callers))
	for _, caller := range cfg.Callers {
		out = append(out, caller.ID)
	}
	sort.Strings(out)
	return out
}
func setDiff(before, after []string) map[string][]string {
	return map[string][]string{"added": difference(after, before), "removed": difference(before, after)}
}
func difference(left, right []string) []string {
	seen := map[string]struct{}{}
	for _, value := range right {
		seen[value] = struct{}{}
	}
	out := make([]string, 0)
	for _, value := range left {
		if _, ok := seen[value]; !ok {
			out = append(out, value)
		}
	}
	return out
}

func splitCSV(raw string) []string {
	values := strings.Split(raw, ",")
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}
func writeNewPrivateFile(path string, contents []byte) error {
	if strings.TrimSpace(path) == "" || filepath.Base(path) == "." {
		return errors.New("token output path is invalid")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600) // #nosec G304 -- The caller selects the local destination and exclusive creation rejects existing files.
	if err != nil {
		return err
	}
	return securePrivateFile(f, contents)
}

type privateOutputFile interface {
	io.WriteCloser
	Chmod(os.FileMode) error
	Sync() error
}

func securePrivateFile(f privateOutputFile, contents []byte) error {
	var err error
	if err = f.Chmod(0600); err == nil {
		var n int
		n, err = f.Write(contents)
		if err == nil && n != len(contents) {
			err = io.ErrShortWrite
		}
	}
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// redactEnvReference returns name when it is a well-formed environment
// variable name (the only thing an *_env field may hold). Anything else may
// be a credential pasted into the wrong field, so it is never echoed.
func redactEnvReference(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return ""
	}
	if !validEnvReferenceName(trimmed) {
		return "[redacted: not a valid environment variable name]"
	}
	return trimmed
}

func validEnvReferenceName(name string) bool {
	for i, r := range name {
		if r == '_' || ('A' <= r && r <= 'Z') || (i > 0 && '0' <= r && r <= '9') {
			continue
		}
		return false
	}
	return name != ""
}

// redactURLCredentials strips userinfo (user:password@) from a base URL
// before it is printed. Unparseable values are withheld entirely.
func redactURLCredentials(raw string) string {
	if strings.TrimSpace(raw) == "" || !strings.Contains(raw, "@") {
		return raw
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "[redacted: unparseable base_url]"
	}
	if parsed.User != nil {
		parsed.User = url.User("redacted")
	}
	return parsed.String()
}

func addTokenHashFlags(fs *flag.FlagSet) *int {
	return fs.Int("hash-iterations", router.CallerTokenHashDefaultIterations, "PBKDF2-SHA3-512 iterations for token_hash")
}
func tokenHashFormat() string {
	return router.TokenHashFormatPBKDF2SHA3
}
func readTokenFile(path string) string {
	if strings.TrimSpace(path) == "" {
		die("--token-file is required")
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- The operator selects the credential file on the command line.
	if err != nil {
		die("read token file: %v", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		die("token file is empty")
	}
	return token
}

func readTokenFileOrStdin(path string) string {
	if strings.TrimSpace(path) == "-" {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 4097))
		if err != nil {
			die("read token from stdin: %v", err)
		}
		if len(raw) > 4096 {
			die("token input exceeds 4096 bytes")
		}
		token := strings.TrimSpace(string(raw))
		if token == "" {
			die("token input is empty")
		}
		return token
	}
	return readTokenFile(path)
}

func matchesLegacyCallerSHA256(token, encoded string) (bool, error) {
	want, err := hex.DecodeString(strings.TrimSpace(encoded))
	if err != nil || len(want) != sha256.Size {
		return false, nil
	}
	// codeql[go/weak-sensitive-data-hashing] This legacy digest is computed only to compare a supplied v4 token to its stored verifier during migration; the router immediately replaces it with salted PBKDF2 and never stores this digest.
	h := sha256.New()
	if _, err := io.WriteString(h, token); err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(h.Sum(nil), want) == 1, nil
}
func writeJSON(value any) {
	body, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		die("encode safe output: %v", err)
	}
	fmt.Println(string(body))
}
func die(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...); os.Exit(2) }

func verifyReleaseCommand(args []string) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	release := fs.String("release", "", "release tag to verify, for example v5.0.0")
	binary := fs.String("binary", "", "router executable to compare (default: sibling or PATH metrum-ai-router)")
	_ = fs.Parse(args)
	if fs.NArg() != 0 {
		die("usage: metrum-ai-routerctl verify --release <tag> [--binary <path>]")
	}
	if strings.TrimSpace(*release) == "" {
		die("verify requires --release <tag>")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	result, err := releaseverify.Verify(ctx, releaseverify.Options{Release: strings.TrimSpace(*release), Binary: *binary})
	if err != nil {
		die("release verification failed: %v", err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		die("write verification result: %v", err)
	}
}

func loadInstanceUsageConfig(path string) *router.Config {
	cfg, err := smartrouterctl.LoadInstanceUsageConfig(path)
	if err != nil {
		die("load usage config: %v", err)
	}
	return cfg
}

// routerConfigFlag selects a local instance. Remote API operations take their own coordinates.
func routerConfigFlag(fs *flag.FlagSet, help string) *string {
	return fs.String("config", os.Getenv("ROUTER_CONFIG"), help+" (or ROUTER_CONFIG)")
}
