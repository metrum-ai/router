<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Upgrade from v5.2.0 to v5.3.0

1. Stop the router and all other writers. Keep the v5.2.0 package, original configuration and referenced credential files. Take consistent backups of both the configuration and usage databases, preserving service ownership and permissions.
2. Start v5.3.0 under the normal service UID. The last numbered migrations remain config schema 23 and usage schema 27. Ledger bootstrap adds an integer column, `schema_migration_ledger.schema_version`, with a default of zero for earlier entries. New entries record their migration's declared schema version.
3. Verify the active config, existing callers, quotas and usage history. Serve a request. Database-backed startup, validation, import and migration status now reject a configuration store beyond the supported migration or schema.

## Rollback

Stop all writers, restore both matching backups and the original configuration, then start the retained v5.2.0 package under the original service UID. Verify that it serves a request. Restoration discards subsequent writes.

v5.2.0 refuses an unsupported newer usage schema. This upgrade keeps usage schema 27. The future-config guard first ships in v5.3.0. A ready v5.2.0 service cannot establish that the config backup was restored.

## TLS key exchange

Set `post_quantum` independently in `server.tls`, `admin.tls` and `server.upstream.tls`. The default, `preferred`, uses Go's defaults and accepts classical peers. Under `required`, peers must support TLS 1.3 and X25519MLKEM768. Certificate signatures remain classical. Check client, provider and health-probe compatibility before restarting each replica.

Required listeners must terminate TLS in router mode. Remove conflicting minimum versions, custom curves, curve preferences and maximum versions. Required upstream TLS also rejects plaintext provider base URLs. Inspect the latest negotiated group per path in the Security console and the per-replica counter `router_tls_handshakes_total{path,group}`. Set the affected path to `preferred` and restart to restore classical compatibility. See the [TLS reference](../docs-site/docs/configuration/tls.md#post-quantum-tls).

## Retired bridge sessions

An old `stateful_sessions` block still loads with a startup warning. The router ignores the block, including Redis credentials, and opens no Redis connection. Remove the obsolete block and its secret references. Native Responses continuation uses the usage database.

## Operator changes

- SQLite backup and restore files use mode 0600. Newly created SQLite directories use 0700. Check that the service UID can access the restore location.
- Local demo setup generates a caller credential and a private admin password when no supported admin verifier is supplied. Read the generated password from the instance's private `admin.password` file.
- Fix unusable values reported by the env.json loader before restarting. Reports behind a trusted TLS proxy receive a Secure CSRF cookie.
- Token-count and stored-response unary endpoints return JSON bodies with the API JSON media type. Blueprint generation rejects invalid model resource names before writing manifests.
- The quota references cover server, project and environment lifetime-token defaults and offline quota migration. The [v5.2.0 guide](UPGRADE-v5.2.0.md) already lists these references.
