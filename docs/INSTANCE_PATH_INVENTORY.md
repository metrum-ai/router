<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Router and routerctl instance path inventory

This inventory describes the behavior at `33b20c3a` for [#1273](https://github.com/metrum-ai/router/issues/1273). The changes in the final column are implementation requirements.

| Consumer | Current behavior | Shared resolver integration |
|---|---|---|
| Serving bootstrap | `cmd/metrum-ai-router/main.go` defaults `--config` to the working directory’s `config.yaml`. `loadConfigFile` reads adjacent `env.json` and also tries the working directory’s copy. | Select bootstrap by explicit flag or a documented environment variable. Resolve its absolute directory once. Read only the instance’s adjacent environment file. |
| State and request logs | `Config.setDefaults` supplies `router-state.json` and `requests.jsonl`. `service.go` passes those strings directly to the quota store and request logger. | Resolve defaults and explicit relative values against the instance base before opening files. Preserve absolute settings. Rotation and atomic replacements follow their resolved parent. |
| Usage SQLite | The default is `usage.sqlite` alongside the configured state path. `openUsageDB` opens the configured path. `AcquireUsageRuntimeLock` derives the sibling `.router-online.lock` from its canonical path. | Resolve the database filename once and use it for serving, migration, summary, backup and restore. WAL, SHM and locks must follow that same database. Preserve existing state-relative default placement. |
| PostgreSQL | Usage and control-plane PostgreSQL connections take DSNs. Offline control-plane locking uses a database advisory lock. | Keep connection strings and DSN environment references opaque. SQLite backup/restore already rejects PostgreSQL. |
| Database-owned config | `LoadConfigForServe` opens the bootstrap control-plane DB, then replaces the bootstrap config with a decoded active document. It copies the config-source block. Runtime refresh loads the active document again in `service.go`. | Resolve bootstrap SQLite coordinates before opening the control plane. Carry the bootstrap instance base into activation and refresh. Keep stored canonical documents portable and independent of a replica’s absolute paths. |
| File-owned routerctl edits | `LoadConfigRaw` preserves environment expressions. `WriteConfigAtomic` stages a sibling and tries `ROUTER_CONFIG_BACKUP_DIR`, then the config directory. A relative override currently follows the process working directory. | Retain raw YAML for writes. Use the resolver separately for backup locations, keep the replacement on the target filesystem, and keep the existing best-effort backup diagnostic. |
| Offline usage commands | `usage summary` uses the full loader. Backup and restore use the raw loader, require explicit SQLite path, and pass relative `--out` and `--from` straight to filesystem operations. | Use the same effective path and defaults for all three. Resolve config-associated relative backups against the instance base and preserve explicit absolute destinations. Keep offline confirmation and locking. |
| Admin socket and file authorization policy | The admin listener consumes `admin.unix_socket.path`; the authorization loader reads `policy_file` directly. | Resolve at the runtime boundary, before validation or opening. Preserve disabled/empty settings. |
| Control-plane export and standalone tools | API backup/restore takes a caller-specified local bundle and remote endpoint. Offline config operations take explicit database coordinates; config import/diff can take distinct input documents. | Preserve independent client-side paths for commands that do not select an instance config. Never derive a remote server filesystem location from a local client path. |

## Resolver handoff

Use the absolute bootstrap directory as the default runtime base. An explicit relative
`server.data_dir` is relative to that directory. Preserve empty optional paths and
absolute overrides. Separate the effective runtime copy from raw editable YAML and
canonical database content. File-owned config replacement targets the selected file
even when the data directory points elsewhere. Bootstrap identity must survive DB
activation, hot refresh and a change in process working directory.

Most local routerctl subcommands already declare an empty-default `--config`; the
raw and full loaders reject an empty path. Optional `callers generate --config`
also supports standalone generation: an ambient config must never silently turn
that invocation into an edit. `config migrate --quota-defaults` is absent from
this revision; its implementation needs the same explicit config selection rule.

Acceptance should run from a third, unrelated working directory containing decoy
config and environment files. Use two config directories with identical relative
filenames, then repeat with explicit relative data-directory overrides. Verify
the actual locations of state, logs, database, backup and lock files, preserving
raw path spellings after a file-owned edit. Repeat cold start and refresh in
database-owned mode, including two replicas with distinct local bases. Check that
absolute filenames and PostgreSQL DSNs survive unchanged.
