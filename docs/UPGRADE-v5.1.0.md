<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Upgrade from v5.0.0 to v5.1.0

## Prepare the instance

Keep the verified v5.0.0 binaries, original configuration, service identity and recoverable copies of both databases. Stop writers before taking filesystem copies. Resolve relative paths as the service user. Serving storage, Unix sockets, TLS material and ACME caches now use the instance config directory or configured instance data directory. Check the security doctor for a former default ACME cache and make its existing certificates available at the configured location before restarting.

## Docker and Compose

v5.1.0 removes the router Dockerfile and Compose files shipped in v5.0.0. If your deployment used those files, switch to the published binary archive for your platform. Kubernetes operators who need a container image must package the release binaries in their own image.

## Resolve quotas before restart

Startup rejects a caller without an effective quota. Review global, project, environment and caller policies, including callers omitted from local overrides. Choose explicit limits or an intentional whole-policy exemption. On a private file copy in the instance directory, run the candidate CLI with an operator-selected limit. For example, the commands below set a monthly token cap of 2,000,000.

```sh
metrum-ai-routerctl config migrate --quota-defaults --config ./candidate.yaml --month-tokens 2000000 --dry-run
metrum-ai-routerctl config migrate --quota-defaults --config ./candidate.yaml --month-tokens 2000000 --write
```

Keep the original for rollback. Database-authoritative deployments must migrate their canonical configuration. The [quota migration guide](QUOTA_DEFAULTS_MIGRATION.md) gives the export procedure, online alternative and the fields to verify. Check effective limits and their sources after activation.

## Update admin clients

Database-backed edits apply startup defaults to minimal configs. An omitted admin TLS client authentication setting can remain omitted. Caller edits support model groups, descriptive labels and rate limits. Delete only a retired caller with the delete grant, reviewed revision and idempotency key. An active or contained caller returns HTTP 409. Out-of-scope and unknown containment-status lookups both return HTTP 404.

Use PATCH for partial changes. Supply each query parameter through a separate `--query key=value` argument. JSON GET accepts `--page-info`. Audit export with `--all` emits one JSON page per line. Named caller, provider and model lists use v2 responses with rows under `data` when the admin API is configured. Customer status identifies the active admin API as its authority. Use `--offline` for local v1 consumers. Update generated clients against the [OpenAPI contract](specs/admin-v1.openapi.json), including managed-key lifecycle operations, scalar reports and caller containment status.

Admin reads, successful writes and idempotent replays persist a receipt before sending a 2xx response. The control-plane database holds receipts when configured. Usage-only deployments use the usage database. Audit retention governs receipt lifetime. If storage fails, HTTP 503 can follow a committed mutation. Inspect its state or retry with the original idempotency key. See [admin audit](ADMIN_AUDIT.md).

## Restore and roll back

Verify a control-plane backup with the server's v1 digest. For offline recovery, migrate clean target config and usage stores, stop the target instance, and identify both stores in the bootstrap config. Run `routerctl control-plane restore --offline --config bootstrap.yaml --in backup.json --reason disaster-recovery` as the service user. If interrupted between database commits, keep the service stopped and recreate both clean targets before retrying. See [admin API recovery](ADMIN_API_V1.md).

For binary rollback, stop the candidate, restore the original v5.0.0 databases and configuration together, restore instance paths and permissions, then start the verified v5.0.0 binary as the service user. Send an authorized serving request and verify its response before returning traffic.
