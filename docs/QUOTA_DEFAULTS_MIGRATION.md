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
