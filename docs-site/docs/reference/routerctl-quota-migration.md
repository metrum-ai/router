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

Database-backed deployments must migrate their active canonical configuration. Editing a local YAML copy alone leaves the database configuration in effect.
