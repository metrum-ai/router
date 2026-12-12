---
title: routerctl quota migration
doc_type: reference
---

<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# routerctl quota migration

Use `metrum-ai-routerctl config migrate --quota-defaults` when upgrading a v5.0.0 configuration with callers that have no effective quota. The command adds an operator-selected global default. Existing project, environment and caller overrides still apply.

For a file-backed deployment, make a private copy of the configuration in the instance directory and keep the original for rollback. The following example sets a monthly cap of two million tokens per caller. Choose a limit appropriate for your deployment.

```sh
metrum-ai-routerctl config migrate --quota-defaults --config ./candidate.yaml --month-tokens 2000000 --dry-run
metrum-ai-routerctl config migrate --quota-defaults --config ./candidate.yaml --month-tokens 2000000 --write
```

Review the dry-run plan before running the second command. Write mode validates the proposed configuration before replacing the file. To set a cumulative token cap, supply `--lifetime-tokens` with a positive integer. See the [configuration reference](../configuration/router-config#lifetime-token-quota) for inheritance by scope.

To size daily caps from observed usage, supply a JSON array with one record per completed UTC day. Each record contains `day` (YYYY-MM-DD), `requests` (positive) and `tokens` (nonnegative), using the maximum caller totals for that day. Include 7–366 distinct days and keep the report within 64 KiB.

```sh
metrum-ai-routerctl config migrate --quota-defaults --config ./candidate.yaml --usage-report ./daily-maxima.json --headroom-percent 150 --dry-run
```

The command calculates the 99th percentile separately for requests and tokens. A value of 150 sets each daily cap to 150% of its percentile, rounded up. The default is 125 and the accepted range is 100–1000. Use headroom with a usage report only. To apply the reviewed proposal, repeat the command with `--write` in place of `--dry-run`.

Database-backed deployments must migrate their active canonical configuration. Editing a local YAML copy alone leaves the database configuration in effect.
