// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0

// router-migrate is intentionally non-serving. It exposes only safe migration
// metadata until persistent scopes have checked-in conversion definitions.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/metrum-ai/router/internal/buildinfo"
	"github.com/metrum-ai/router/internal/router"
	"github.com/metrum-ai/router/internal/smartrouterctl"
)

// migrationRunner is the unexported router migration runner surface this
// command uses.
type migrationRunner interface {
	Status() (router.MigrationStatus, error)
	Verify() (router.MigrationStatus, error)
	ApplyPending(runner string) error
	ApplyMaintenancePendingWithEvidence(runner, backupEvidenceRef string) error
	ApplyNonTransactionalMaintenancePendingWithEvidence(runner, backupEvidenceRef string) error
	RequestDataJobCancellation(jobKey string) error
	RetryDataJob(jobKey, recoveryEvidenceRef string) error
	RunDataJob(ctx context.Context, jobKey, runnerID string, checkpoint router.DataJobCheckpoint) (router.MigrationDataJobStatus, error)
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		fmt.Println(buildinfo.Text())
		return
	}
	action := flag.String("action", "status", "migration action: status, plan, verify, verify-serving, apply, maintenance, non-transactional-maintenance, cancel, retry, or resume")
	scope := flag.String("scope", "usage", "migration scope: usage, assistant-conversations, assistant-inputs, assistant-approvals, or router-config")
	driver := flag.String("driver", "sqlite", "usage DB driver: sqlite or postgres")
	configPath := flag.String("config", "", "instance configuration (or ROUTER_CONFIG)")
	dbPath := flag.String("db", "", "path to usage SQLite database")
	dsnEnv := flag.String("dsn-env", "ROUTER_USAGE_DB_DSN", "environment variable containing the Postgres DSN")
	runnerID := flag.String("runner", "router-migrate", "safe runner identifier for the migration ledger")
	jobKey := flag.String("job", "", "checked-in migration data-job key for cancel, retry, or resume")
	checkpointOrdinal := flag.Int("checkpoint-ordinal", 0, "non-negative scalar checkpoint ordinal for resume")
	recoveryEvidenceRef := flag.String("recovery-evidence-ref", "", "bounded safe recovery evidence reference required for retry")
	backupEvidenceRef := flag.String("backup-evidence-ref", "", "bounded safe backup evidence reference required for maintenance actions")
	jsonOut := flag.Bool("json", false, "emit machine-readable safe migration status")
	flag.Parse()
	direct := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "db" || f.Name == "driver" || f.Name == "dsn-env" {
			direct = true
		}
	})
	if *configPath != "" && direct {
		die("choose --config or direct --db/--driver/--dsn-env coordinates")
	}
	if !direct && *configPath == "" {
		*configPath = os.Getenv("ROUTER_CONFIG")
	}
	dbCfg := router.UsageDBConfig{Driver: *driver, Path: *dbPath}
	if *configPath != "" {
		if strings.EqualFold(strings.TrimSpace(*scope), "router-config") {
			cfg, err := router.LoadConfig(*configPath)
			if err != nil {
				die("load bootstrap config: %v", err)
			}
			dbCfg, err = router.ResolveConfigSourceDB(cfg.Server.ConfigSource)
			if err != nil {
				die("resolve configuration database: %v", err)
			}
			if dbCfg.Driver == "sqlite" {
				dbCfg.Path = smartrouterctl.InstanceFile(cfg, dbCfg.Path)
			}
		} else {
			cfg, err := smartrouterctl.LoadInstanceUsageConfig(*configPath)
			if err != nil {
				die("load usage config: %v", err)
			}
			dbCfg = cfg.Server.UsageDB
		}
	} else if *driver == "postgres" {
		dbCfg.DSN = os.Getenv(*dsnEnv)
		if dbCfg.DSN == "" {
			die("Postgres migration scope requires non-empty --dsn-env %q", *dsnEnv)
		}
	}
	if dbCfg.Driver == "sqlite" && strings.TrimSpace(dbCfg.Path) == "" {
		die("SQLite migration requires --db or a database path selected by --config or ROUTER_CONFIG")
	}
	var r migrationRunner
	var closeDB func() error
	var err error
	configScope := false
	switch strings.ToLower(strings.TrimSpace(*scope)) {
	case "", "usage":
		r, closeDB, err = router.UsageMigrationRunner(dbCfg)
	case "assistant-conversations":
		r, closeDB, err = router.ConversationMigrationRunner(dbCfg)
	case "assistant-inputs":
		r, closeDB, err = router.AssistantInputMigrationRunner(dbCfg)
	case "assistant-approvals":
		r, closeDB, err = router.AssistantApprovalMigrationRunner(dbCfg)
	case "router-config":
		// The configuration control plane is migrated by a non-serving
		// deployment job (docs/CONFIG_CONTROL_PLANE.md), never by router
		// startup. This scope applies the online prefix; the phase 2-5
		// maintenance batch still requires --action maintenance with a
		// backup evidence reference.
		configScope = true
		r, closeDB, err = router.ConfigControlPlaneMigrationRunner(dbCfg)
	default:
		die("unsupported migration scope %q (want usage, assistant-conversations, assistant-inputs, assistant-approvals or router-config)", *scope)
	}
	if err != nil {
		die("open migration scope: %v", err)
	}
	defer closeDB()
	if configScope {
		switch *action {
		case "status", "plan", "verify", "apply", "maintenance":
		default:
			die("scope router-config supports only status, plan, verify, apply, and maintenance")
		}
	}
	var status router.MigrationStatus
	switch *action {
	case "status", "plan":
		status, err = r.Status()
	case "verify":
		status, err = r.Verify()
	case "verify-serving":
		status, err = r.Verify()
		if err == nil {
			err = requireServingCompatible(status)
		}
	case "apply":
		err = r.ApplyPending(*runnerID)
		if err == nil {
			status, err = r.Status()
		}
	case "maintenance":
		if *backupEvidenceRef == "" {
			die("migration maintenance requires --backup-evidence-ref")
		}
		err = r.ApplyMaintenancePendingWithEvidence(*runnerID, *backupEvidenceRef)
		if err == nil {
			status, err = r.Status()
		}
	case "non-transactional-maintenance":
		if *backupEvidenceRef == "" {
			die("migration non-transactional-maintenance requires --backup-evidence-ref")
		}
		err = r.ApplyNonTransactionalMaintenancePendingWithEvidence(*runnerID, *backupEvidenceRef)
		if err == nil {
			status, err = r.Status()
		}
	case "cancel":
		if *jobKey == "" {
			die("migration cancel requires --job")
		}
		err = r.RequestDataJobCancellation(*jobKey)
		if err == nil {
			status, err = r.Status()
		}
	case "retry":
		if *jobKey == "" {
			die("migration retry requires --job")
		}
		err = r.RetryDataJob(*jobKey, *recoveryEvidenceRef)
		if err == nil {
			status, err = r.Status()
		}
	case "resume":
		if *jobKey == "" || *checkpointOrdinal < 0 {
			die("migration resume requires --job and non-negative --checkpoint-ordinal")
		}
		_, err = r.RunDataJob(context.Background(), *jobKey, *runnerID, router.DataJobCheckpoint{Ordinal: *checkpointOrdinal})
		if err == nil {
			status, err = r.Status()
		}
	default:
		die("unsupported --action %q", *action)
	}
	if err != nil {
		die("migration %s: %v", *action, err)
	}
	if *jsonOut {
		document, err := migrationStatusJSON(status)
		if err != nil {
			die("migration %s: encode safe json status: %v", *action, err)
		}
		fmt.Println(string(document))
		return
	}
	fmt.Printf("scope=%s schema_version=%d data_version=%d compatible=%t state=%s pending=%d entries=%d\n", status.Scope, status.SchemaVersion, status.DataVersion, status.Compatible, status.State, len(status.Pending), len(status.Entries))
}

// migrationStatusDocument is the JSON shape of router.MigrationStatus. It
// exists because a pending migration is a router.MigrationDefinition, whose
// Apply and Verify function fields encoding/json cannot marshal; the document
// therefore replaces Pending with a safe metadata projection and leaves every
// other field exactly as the status reports it.
type migrationStatusDocument struct {
	Scope             string
	StatusUnavailable bool
	SchemaVersion     int
	DataVersion       int
	Compatibility     router.MigrationCompatibility
	Compatible        bool
	State             string
	Pending           []pendingMigrationSummary
	Entries           []router.MigrationLedgerEntry
	Jobs              []router.MigrationDataJobStatus
}

// pendingMigrationSummary is the safe, handler-free description of a migration
// that still has to run: identity, integrity and execution metadata only, never
// the Go handlers themselves.
type pendingMigrationSummary struct {
	ID               int
	Scope            string
	Name             string
	Release          string
	Checksum         string
	ManifestDigest   string
	SchemaVersion    int
	DataVersion      int
	Transactional    bool
	ExecutionMode    string
	MaintenanceMode  string
	LockClass        string
	TimeoutClass     string
	RollbackClass    string
	DataJobKey       string
	PostconditionKey string
	Dependencies     []int
}

// migrationStatusJSON encodes the safe status document. It returns the encoding
// error instead of dropping it, so a status that cannot be represented becomes
// a non-zero exit rather than an empty success.
func migrationStatusJSON(status router.MigrationStatus) ([]byte, error) {
	document := migrationStatusDocument{
		Scope:             status.Scope,
		StatusUnavailable: status.StatusUnavailable,
		SchemaVersion:     status.SchemaVersion,
		DataVersion:       status.DataVersion,
		Compatibility:     status.Compatibility,
		Compatible:        status.Compatible,
		State:             status.State,
		Entries:           status.Entries,
		Jobs:              status.Jobs,
	}
	for _, pending := range status.Pending {
		document.Pending = append(document.Pending, pendingMigrationSummary{
			ID:               pending.ID,
			Scope:            pending.Scope,
			Name:             pending.Name,
			Release:          pending.Release,
			Checksum:         pending.Checksum,
			ManifestDigest:   pending.ManifestDigest,
			SchemaVersion:    pending.SchemaVersion,
			DataVersion:      pending.DataVersion,
			Transactional:    pending.Transactional,
			ExecutionMode:    pending.ExecutionMode,
			MaintenanceMode:  pending.MaintenanceMode,
			LockClass:        pending.LockClass,
			TimeoutClass:     pending.TimeoutClass,
			RollbackClass:    pending.RollbackClass,
			DataJobKey:       pending.DataJobKey,
			PostconditionKey: pending.PostconditionKey,
			Dependencies:     pending.Dependencies,
		})
	}
	return json.Marshal(document)
}

func die(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...); os.Exit(1) }

func requireServingCompatible(status router.MigrationStatus) error {
	if !router.UsageMigrationServingCompatible(status) {
		return fmt.Errorf("migration verify-serving requires current compatible ledger and validated data jobs (state %s)", status.State)
	}
	return nil
}
