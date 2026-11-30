<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Migrate global caller quota defaults

Make a private offline copy of the YAML file in its instance directory, then run:

```sh
metrum-ai-routerctl config migrate --quota-defaults --config ./candidate.yaml --month-tokens 2000000 --dry-run
metrum-ai-routerctl config migrate --quota-defaults --config ./candidate.yaml --month-tokens 2000000 --write
```

Both modes require an explicit config path. The plan prints only the proposed
global declaration and aggregate evidence. A monthly-only policy has no daily
request limit and caps monthly tokens. Use `--unlimited` for an explicit
whole-policy exemption. Other finite flags are `--day-requests`, `--day-tokens`,
`--month-requests`, `--lifetime-tokens`, `--soft-pct` and `--key-soft-pct`.
Existing caller and project overrides take precedence.

Write mode validates a private staged copy before atomic replacement. A repeat
of the same declaration succeeds without rewriting the file. A conflicting
existing global policy requires a separate policy edit. If the process is
abruptly terminated while writing, confirm it has stopped before removing the
adjacent `.quota-defaults.lock` file.

## Recommendations from usage

Use `--usage-report daily.json --dry-run` in place of explicit limits.
For SQLite, export the busiest caller's request and token totals for each
completed UTC date from a read-only usage snapshot:

```sh
sqlite3 -readonly -json usage.sqlite "
  WITH caller_day AS (
    SELECT date(ts) AS day, caller_id, count(*) AS requests, sum(total_tokens) AS tokens
    FROM request_usage
    WHERE caller_id <> '' AND date(ts) >= date('now','-30 days') AND date(ts) < date('now')
    GROUP BY date(ts), caller_id
  )
  SELECT day, max(requests) AS requests, max(tokens) AS tokens
  FROM caller_day GROUP BY day ORDER BY day" > daily.json
```

The input contains no caller IDs or request data. The evaluator takes the
nearest-rank p99 of each daily maximum, multiplies by the headroom percentage
(default 125), and rounds up to an integer. It proposes only the measured daily
dimensions. At least seven distinct completed dates with requests are required.
With less history, supply explicit limits. Review the proposal before using
`--write`; a usage report can never recommend explicit unlimited.

## Recover a database-owned installation before starting v5.1

An active pre-upgrade config can fail v5.1 quota validation before the admin
listener starts. Stop every replica and other configuration writer. Keep a
restorable database backup. Use the candidate routerctl against the database
directly. The example assumes a migrated SQLite control-plane schema and the
`prod` runtime scope:

```bash
set -euo pipefail
umask 077
work=$(mktemp -d)
db=(--offline --driver sqlite --db /path/to/config.sqlite --scope prod)
metrum-ai-routerctl config export "${db[@]}" --out "$work/original.yaml"
cp "$work/original.yaml" "$work/candidate.yaml"
proposal=(--quota-defaults --canonical-export --config "$work/candidate.yaml" --month-tokens 2000000)
metrum-ai-routerctl config migrate "${proposal[@]}" --dry-run
metrum-ai-routerctl config migrate "${proposal[@]}" --write
# Confirm no other operator has changed the active document during review.
metrum-ai-routerctl config export "${db[@]}" --out "$work/current.yaml"
cmp "$work/original.yaml" "$work/current.yaml"
set_id=$(metrum-ai-routerctl config import "${db[@]}" --yaml "$work/candidate.yaml" \
  --name quota-defaults-migration | jq -er '.set_id')
metrum-ai-routerctl config activate "${db[@]}" --set-id "$set_id"
metrum-ai-routerctl config export "${db[@]}" --out "$work/activated.yaml"
cmp "$work/candidate.yaml" "$work/activated.yaml"
```

Use `--driver postgres --dsn-env YOUR_CONFIG_DSN` instead of the SQLite
coordinates for PostgreSQL. Keep other writers stopped throughout this sequence.
The import validates the staged canonical document and creates a draft. Only
activation switches the active set. Start the router with its original bootstrap
after verifying the activated document. Protect the work directory as config
material. If reverting the installation, restore the saved database and use the
previous release binary.

Use `--canonical-export` only for the copy produced by offline export. This
mode preserves unexpanded deployment references and validates for import
without requiring the deployment credentials in the operator's process.

## Online database migration

Use `routerctl config migrate --quota-defaults --api --dry-run` with the same
policy flags or usage report. The global config read permission permits planning.
Inspect the returned plan and pass its exact `etag` (including the quotes)
to `--if-match` with `--api --write` and identical proposal inputs.
Applying requires global config activation permission. A stale revision
requires another plan. A repeated migration with the same policy preserves
the active revision. The operation response contains only the quota plan, set
ID, ETag and revision.
