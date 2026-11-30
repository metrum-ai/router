<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Admin console preview

Run `make prepare-admin-assistant-example` on the builder alongside the release asset build. Copy the entire example directory, including its generated `bin/`, to the service host. The target builds the bootstrap tools for `GOOS` and `GOARCH`. The example prefers the canonical migration and routerctl binaries beside `ROUTER_BIN` when available.

On a POSIX host with Python 3, set `ROUTER_BIN` to the release router executable, `DATA_DIR` to an existing private writable directory, and `ROUTER_ADMIN_PASSWORD_HASH` to a bcrypt verifier. Run `start.sh` from any working directory. Visit `/admin/` and sign in as `admin`. The router listens on IPv4 loopback at `PORT` (default 8080). Terminate TLS at the host reverse proxy for remote browsers.

On first start the supervisor migrates a fresh config database, imports and activates the canonical configuration, initializes the usage store and policy drafts, and seeds the machine-client directory through the admin operations. It publishes the completed fixture under `DATA_DIR/database`. Restarts reuse the active configuration, caller credentials, mock port and SQLite files. Reserve the recorded loopback mock port for subsequent runs. Use a fresh data directory for a fresh fixture.

The default assistant runs in the router process. Set `OPENAI_API_KEY` to enable assistant chat with `gpt-6-luna`. The example allows 8,192 output tokens per run across all model calls, including reasoning tokens. This leaves room for a final answer after several catalog reads. The synthetic data-plane traffic uses local mocks.

## Fixture contract

The `demo` and `research` projects each have `prod` and `staging`. Four users own ten caller keys. `writer`, `analyst`, and `reviewer` belong to `demo-user` in `demo/prod`. The seed includes a disabled caller, a revoked caller (reported as disabled by the router), an expired caller, a suspended caller with containment provenance, and a planted honeytoken. The daily request counters start at 95/100 for `near-limit` and 50/50 for `exhausted`. `writer` declares an explicitly unlimited key policy. The issued honeytoken in
`demo/staging` inherits an explicitly unlimited environment policy. The disabled staging key declares only 4,500 monthly requests over that
unlimited environment policy. Its effective policy is finite and has no daily
request limit. The demo project caps monthly requests at 800,000. The analyst
overrides that dimension with 1,000,000 and inherits 600 daily requests from
the global default. Research production callers inherit the global monthly
limit of 20,000. The two seeded daily counters use explicit key limits.

Both `mock` and `mock-backup` serve `demo-small` and `demo-large` for the `summary` and `analysis` groups. The seven-day history includes fallback attempts. Each six-hour cache cycle has one miss-only hour (0%), one hour with a miss and a hit (50%), and four bypass-only hours with no measured rate. Successful upstream requests also have distinct upstream and downstream durations for calculating output and total tokens per second. The machine-client IDs are `demo-automation`, `demo-disabled`, and `demo-expiring`. The last has a synthetic credential descriptor expiring seven days after initialization. Its temporary key is discarded. Policy inventory includes `preview-baseline` and `preview-draft`. The active canonical config supplies the serving rules and viewer role membership.

## Local evaluation

Set `ASSISTANT_EVAL=1` with a fresh `DATA_DIR`. The harness can authenticate as `admin`, `viewer`, or `none` using the password matching `ROUTER_ADMIN_PASSWORD_HASH`. The viewer has scoped assistant and report access in `demo/prod`. The none role can access reports and receives HTTP 403 for the assistant. Set `ASSISTANT_EVAL_MODEL_URL` to the loopback HTTP meter URL and `OPENAI_API_KEY` to the meter credential. Set `ASSISTANT_EVAL_CONSOLE_WRITES=1` before initialization for write-enabled admin cases. Eval mode suppresses ongoing synthetic traffic after seeding.

The independent read-only oracle serves `/admin/v1` on the Unix socket `DATA_DIR/oracle.sock`. Its per-fixture bearer is in the private file `DATA_DIR/database/oracle.key`. Pass the socket and bearer to the local harness through `ASSISTANT_ADMIN_SOCKET` and `ASSISTANT_ADMIN_TOKEN`. For oracle mode, create DATA_DIR as the preview user with mode `0700` (for example, with `mktemp -d`). Use a data directory short enough for the host's Unix socket path limit.

For the real-model browser check, install the console Playwright dependencies, set `ASSISTANT_CONSOLE_URL` and `ASSISTANT_TEST_PASSWORD`, and run `node internal/router/admindist/web/live/assistant.mjs` from the checkout root.

On SIGTERM the router gives active assistant runs up to `server.admin_reports.assistant.shutdown_grace` (default `60s`, maximum `5m`). For this supervised example, use systemd `KillMode=mixed` and `TimeoutStopSec=80s` so the supervisor can signal the router and Pi can finish before systemd terminates the control group.

### Catalog and access review

Normal and evaluation instances expose the same 16 upstream provider configurations and 54 model entries from the repository’s `config.example.yaml`, in addition to the local mocks. The catalog includes the configured prices, dialects, modalities and reasoning settings. It contains no upstream credentials. The example routes synthetic requests to the local mock through the summary and analysis groups. The analysis group gives the two mock targets weights of 3 and 1.

The normal instance opens a private machine socket at `DATA_DIR/admin.sock` (mode `0600`). A disabled machine-key descriptor initializes the grant resolver needed for access review. It has no verifier. Only evaluation instances generate an oracle bearer. The demo admin can read the catalog, configuration, providers, projects and applicable policies.

On first startup with an existing fixture database, the launcher merges missing providers into the active revision, preserves customized routing targets, and activates a new fixture policy only when the previous store contains the two original draft sets. A store with an active policy keeps it. Later restarts honor the operator’s changes. For an external-Pi verification against a disposable running instance, supply `PORT` and `ASSISTANT_TEST_PASSWORD` and run `python3 examples/admin-assistant/tests/catalog_reads.py`.

### Upgrading an existing preview database

Stop the previous preview and any other database writers. Start the new example
with the same `DATA_DIR`. While holding the preview lock, its launcher checks
the active configuration. If startup would refuse unresolved caller quotas, it
exports the active `prod` revision into a private temporary directory, runs
`routerctl config migrate --quota-defaults --canonical-export` in dry-run and
write modes, imports the validated copy, and activates it. A retry can reuse
the validated draft after an interruption. A valid active configuration skips
the migration.

The upgrade uses the example’s finite global defaults. It marks only the
recognized legacy writer and synthetic staging honeytoken explicitly unlimited,
and only when they lack a key, environment, project or global quota declaration.
Legacy keys retain their existing ownership, environment and operator policies.
This avoids introducing a new unlimited environment policy for other existing
keys. The previous active revision, usage database, caller credentials, and
traffic data remain in place. For an external configuration, follow the
production migration procedure.

To exercise the upgrade, build the old and new releases with matching
`metrum-ai-routerctl`, `metrum-ai-router-migrate` and `seed-client` helpers
alongside each router. Run the following from the candidate checkout.

```sh
python3 examples/admin-assistant/tests/upgrade_quota.py \
  --previous-example /path/to/old-checkout/examples/admin-assistant \
  --previous-bin /path/to/old-bin/metrum-ai-router \
  --candidate-bin /path/to/new-bin/metrum-ai-router
```

For a normal demo, `start.sh` opts the existing `basic:admin` identity into confirmed caller issuance, editing, rotation, revocation and quota updates. Its existing admin domain covers the demo projects. The form can read configuration for choices. This option applies to fresh and persisted normal demo databases. Evaluation fixtures continue to use their own write switch. The upgrade exports the active revision, adds only the required settings and imports and activates the result. It respects explicit console write settings and skips customized authentication layouts. Set `PREVIEW_CONSOLE_WRITES=0` to opt out. On a database previously opted in by this launcher, starting with this override persists an explicit disabled setting. Invoking the initialization helper directly does not select the default. To disable console writes, set `allow_console_writes: false` in the active configuration.
