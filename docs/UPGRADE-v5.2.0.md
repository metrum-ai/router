<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Upgrade from v5.1.0 to v5.2.0

1. Stop all router processes and writers. Keep the v5.1.0 binary and original configuration. Make a consistent, restorable backup of **both the configuration database and the usage database** before starting v5.2.0. Retain service ownership and permissions.
2. Remove any obsolete `server.license` block from the upgrade configuration before startup or canonical import. The YAML rejection reads `config key server.license is rejected in 4.0.0; remove the server.license block`.
3. Start v5.2.0 as the normal service user. Config schema 23 drops three retired license columns from `router_config_server`. Usage schema 27 drops eight retired metadata columns and two indexes from older `request_usage` tables. Values in the retired columns are discarded. Verify the active configuration and existing usage records, then serve a test request.

## Rollback

Stop all writers. The v5.1.0 binary refuses usage schema 27. With config schema 23 and a restored v5.1.0 usage database, the older binary can start and report ready. Its readiness check cannot establish that the configuration backup was restored. Restore **both** pre-upgrade databases and the original configuration before starting v5.1.0 as the service user. Verify that the restored service handles a request. Restoring the backups discards writes made after the backup point.

## Build and configuration references

The release uses Go 1.27.5 for GO-2026-7052. See the [changelog](../CHANGELOG.md#v520) for dependency updates. The [configuration reference](../docs-site/docs/configuration/router-config.md) explains lifetime-token limits at server, project and environment scope. The [CLI reference](../docs-site/docs/reference/routerctl-quota-migration.md) demonstrates offline dry-run and write modes for `config migrate --quota-defaults`.

### Post-quantum TLS in the next release

Existing configurations use the preferred policy. To require hybrid key exchange,
verify peer and health-check compatibility before restarting each replica.
See [Post-quantum TLS](../docs-site/docs/configuration/tls.md#post-quantum-tls).
