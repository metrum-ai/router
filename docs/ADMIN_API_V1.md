<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->
# Admin API `/admin/v1`

`/admin/v1` is the versioned, machine-to-machine admin API of the router. It runs
on the admin listener (see [ADMIN_AUTH.md](ADMIN_AUTH.md) and the operator guide)
and is separate from the inference surface, from the browser reports UI. Version 5 removed the unversioned machine routes.

- Contract version: **1.0.0** — published as OpenAPI 3.1 at
  [`docs/specs/admin-v1.openapi.json`](specs/admin-v1.openapi.json).
- The document is **generated from the typed route registry** in
  `internal/router/admin_contract_v1_specs.go`. It cannot drift from the mounted
  routes: CI fails when the committed document differs from the generated one.
- Errors are RFC 9457 `application/problem+json`. There is no HTML, no docs
  handler, no static asset and no browser session on this surface.

## Authentication

`/admin/v1` accepts machine credentials only:

| Mechanism | Credential | Notes |
| --- | --- | --- |
| mTLS | client certificate | Primary identity; the certificate supplies the principal and any sender constraint. |
| OAuth 2.0 client credentials | `Authorization: Bearer <JWT>` | Validated against a configured issuer, audience and subject mapping. |
| Workload identity federation | `Authorization: Bearer <JWT>` | Projected Kubernetes or cloud workload token with an exact subject mapping. |
| Admin API key | `Authorization: Bearer rtr_admin_<key_id>_<secret>` | Simple fallback; see [ADMIN_API_KEYS.md](ADMIN_API_KEYS.md). |

Rejected on this surface, always with `401`: `Authorization: Basic`, cookies,
query-string credentials, duplicate `Authorization` headers and unknown schemes.
The exact list of accepted mechanisms is the `admin.authentication` block.

Every operation is authorized by one Casbin decision
(`Authorize(principal, domain, object, action)`). Each operation documents its
object and action in the spec (`x-admin-object`, `x-admin-action`), and an
operation that needs two decisions declares both (shadow promotion requires
`admin:shadow/write` **and** `admin:config/write`).

### Domains

The authorization domain is always an explicit target, never a request header.

| Domain source | How it resolves | Operations |
| --- | --- | --- |
| plane-global | the shared `AdminGlobalDomain` value — the domain the existing global admin checks use, which is where v4.7 admin-key grants for plane-global objects are compiled | configuration (config sets, groups, shadow, status, diff), training, metrics, expired-capture purge |
| caller target | the **stored** caller row's `<project>/<environment>`; `issueCaller` takes the requested project/environment from the request body and is authorized against that domain | `listCallers`, `issueCaller`, `updateCaller`, `deleteCaller`, `rotateCaller`, `revokeCaller` |
| captured row | the domain of the captured row's originating caller; an unresolvable domain fails closed | `deleteContentCapture` |
| handler | the reports handler's own per-domain decision (an administrator scoped to `example/prod` keeps that scope, and a whole-plane grant still works) | every `reports` operation |

A caller-directory collection is filtered **per row** by each row's stored domain.
No client query parameter selects or widens a domain.

### Conditional checks

An operation's additional decisions are declared in the spec
(`x-admin-extra-checks`) with a `when` value:

- `always` applies to every request;
- `body.force` applies only when the request body sets `force: true`.

So a plain configuration write needs `admin:config`/`write` only, while a forced
write additionally needs `admin:config`/`force` — exactly what the handler
enforces today.

Resource APIs use independent Casbin objects: `admin:providers`,
`admin:catalog`, `admin:projects`, `admin:memberships`, `admin:quotas`,
`admin:budgets`, and `admin:retention`. Their actions are `read`, `write`, and
where applicable `force`. Project budget operations require both the relevant
`admin:projects` and `admin:budgets` grants. Retention changes that can delete
more data require `admin:retention/write` and `admin:retention/force`.

## Errors

Every status of 400 or above is `application/problem+json`:

```json
{
  "type": "urn:metrum-router:problem:precondition-failed",
  "title": "Precondition failed",
  "status": 412,
  "code": "precondition-failed",
  "detail": "If-Match does not match the current revision.",
  "instance": "/admin/v1/config/groups/eu",
  "request_id": "req_9f2c1a...",
  "current_revision": 43,
  "current_etag": "\"rev-43\""
}
```

- `type` is a stable `urn:metrum-router:problem:<code>` value, not a web page, so
  clients never depend on a documentation URL that can move. `code` is the last
  segment and is the value to switch on.
- `request_id` is generated server-side and also returned in `X-Request-Id`. A
  client-supplied `X-Request-Id` is never trusted or echoed.
- `detail` is operator-safe prose; credentials, tokens, verifiers, hashes,
  request bodies and upstream text never appear in a problem document.

| Status | `code` | When |
| --- | --- | --- |
| 400 | `invalid-request` | Malformed body, bad path value, unsupported filter value. |
| 400 | `unknown-query-parameter` | Parameter outside the operation's declared set. |
| 400 | `invalid-limit` | `limit` is not a positive integer, or exceeds the maximum. |
| 400 | `invalid-cursor` | Cursor signature invalid, or bound to a different filter/sort. |
| 400 | `invalid-if-match` | Unparseable or weak `If-Match`. |
| 400 | `invalid-idempotency-key` | Key longer than 128 bytes or containing control characters. |
| 401 | `authentication_required` | No credential presented. |
| 401 | `invalid_credential` | Credential failed validation, including expiry. |
| 401 | `unsupported_authentication` | Basic, cookie, query credential or unknown scheme. |
| 401 | `sender_constraint_failed` | mTLS-bound or DPoP proof mismatch. |
| 401 | `emergency_inactive` | Emergency credential presented but not active. |
| 403 | `admin-forbidden` | Authorizer deny, including cross-domain access. |
| 403 | `privilege-escalation` | Mutation would exceed the actor's authority ceiling. |
| 404 | `not-found` | Unknown group, set, caller or request. |
| 409 | `conflict` | State conflict (for example `config-no-active-set`). |
| 409 | `idempotency-key-conflict` | Same `Idempotency-Key` with a different body. |
| 409 | `idempotent-request-in-doubt` | An earlier attempt with that key did not finish. |
| 409 | `last-policy-admin` | Operation would remove the last policy administrator. |
| 412 | `precondition-failed` | Stale `If-Match`. |
| 422 | `invalid-policy` | Candidate policy set invalid. |
| 428 | `precondition-required` | `If-Match` missing on an operation that requires it. |
| 429 | `rate-limited` | Per-identity rate limit exceeded. |
| 429 | `authentication-throttled` | Credential guessing cooldown. |
| 500 | `internal-error` | Unexpected failure; `detail` is a constant string. |
| 503 | `unavailable` | Configuration, usage or idempotency store unavailable. |
| 503 | `authorization-unavailable` | No usable authorization snapshot. |
| 503 | `policy-stale` | Replica too far behind the policy revision for an admin write. |

Both `429` responses carry `Retry-After`.

## Pagination

Collections accept `limit` (default 50, maximum 500), `cursor`, `sort` and
`direction` (`asc`, `desc`), and the filters each operation declares in the
spec.

- `limit=501` is a `400 invalid-limit`; the request never reaches a handler.
- Navigation is published in headers so the resource body is unchanged:
  `Link: </admin/v1/config/sets?limit=50&cursor=...>; rel="next"`, plus
  `X-Total-Count` when the handler computes it.
- A cursor is signed (HMAC-SHA256) and bound to the operation, sort key and
  filter set. Reusing one against a different query is a `400 invalid-cursor`,
  never a silently wrong page.
- Every collection has a unique tie-break sort key, so a full walk returns each
  row exactly once.
- Cursors are HMAC-signed. Set `server.admin.api.cursor_key_env` (an environment
  variable holding at least 32 bytes of key material) so cursors verify across
  replicas and restarts; without it the key is random per process and a cursor from
  another replica or from before a restart is rejected as `400 invalid-cursor`, so
  the client simply restarts the walk.

## Concurrency: `ETag` and `If-Match`

Resources are versioned with strong validators:

- `"rev-<configuration revision>"` for configuration-derived resources;
- `"set-<hash>"` for one configuration set document.

Operations marked `x-admin-concurrency: revision` require `If-Match` on every
mutation:

- missing → `428 precondition-required`;
- stale → `412 precondition-failed`, with `current_etag` and `current_revision`
  in the problem document and the current `ETag` in the response header;
- weak validators (`W/"..."`) are rejected with `400 invalid-if-match`;
- `If-Match: *` matches any existing representation;
- a bare revision (`If-Match: 42`) is accepted for compatibility with the legacy
  revision precondition.

`GET` responses support `If-None-Match` and answer `304 Not Modified`. A
paginated collection returns a `Link` cursor instead of an `ETag`; the two are
never combined.

Client registry mutations operate on dedicated client rows, not configuration
revisions. They do not require or evaluate `If-Match`; each write is
transactional, and policy-administrator lockout checks are serialized with
other local policy mutations.

## Idempotency

Mutating operations accept `Idempotency-Key` (128 bytes maximum). The scope is
**principal + domain + operation**, never the raw path, so a key cannot be
replayed across operations or domains.

- Same key and same body → the recorded response is replayed; the operation is
  not executed again.
- Same key, different body → `409 idempotency-key-conflict`.
- An attempt that did not finish leaves the key in doubt: a retry answers
  `409 idempotent-request-in-doubt` instead of executing a second time.
- Records are retained for 24 hours and persisted, so a retry across a restart
  still replays.
- An operation whose response carries a credential (caller issue and rotate) is
  **never recorded**: a token is shown once, so the record keeps its claim but
  stores no body, and a retry answers `409 idempotent-request-in-doubt` instead of
  returning the token again.
- Configuration writes record the key inside the change transaction itself, so
  the record and the change commit or roll back together.

## Rate limits

Limits are per admin client identity (principal kind + subject), with separate
read and write budgets. Exceeding a limit is `429 rate-limited` with
`Retry-After` and `X-RateLimit-*` headers. Serving-port limits and caller
budgets are unaffected.

Credential guessing is throttled per claimed credential *and* per source
address with a graduated cooldown that starts after the configured free
attempts, is capped at a few seconds, and clears on success. It is a delay, not
a lockout: an attacker cannot lock a legitimate client out, and the response is
immediate rather than a sleeping handler.

## Dry runs

Every configuration mutation accepts `dry_run: true` (and `?dry_run=true` on
`/admin/v1`) and the `POST .../targets:validate` operation is a pure dry run. A
dry run creates no configuration set, bumps no revision and writes no change
event; its response body is identical to the legacy route's.

## Machine clients

Machine clients use `GET` and `POST /admin/v1/clients`, `GET` and `PUT
/admin/v1/clients/{client}`, `POST /admin/v1/clients/{client}/disable` and
`/enable`, and `DELETE /admin/v1/clients/{client}`. Register credential metadata
with `POST /admin/v1/clients/{client}/credentials`; revoke one with `DELETE` at
the credential path. Credential IDs and subjects must match the identity the
machine authenticator returns. Supported kinds are `adminkey`, `mtls`, `oauth`,
and `federated`. Registration accepts public identifiers only and stores no
credential secret. mTLS bindings match the stable SAN/SPIFFE identity and
subject, not a certificate fingerprint. Every accepted identity is checked
against active client and credential rows on each admin request, so disable,
delete, expiry, and credential revocation take effect across replicas without
waiting for a cache. For OAuth and federated JWTs mapped from a `client_id`
claim, the credential ID is `client_id:<claim-value>` (for example,
`client_id:billing-worker`); register that exact ID and the mapped subject.
As soon as any credential is registered for a subject, that subject is managed:
only registered credentials for that subject authenticate. Every unregistered
credential of any kind that maps to the subject is refused immediately, including
before a client or credential is disabled, deleted, revoked, or expired. Register
enough working administrator credentials to preserve global administration;
short-lived registrations that would leave no usable global administrator are
rejected.

`GET /admin/v1/clients/access-review` exports client credential metadata,
last-use state, and effective policy grants. Disabled clients and revoked or
expired credentials have no effective grants. Unused credentials have no recorded
successful use. Credentials within 30 days of expiry are exposed in the review;
the background monitor emits one durable expiry-warning event per credential
and exports `metrum_ai_router_admin_credentials_expiring_30d` on the admin listener's `/metrics` endpoint.
It emits one durable unused-warning event for active credentials that have
never been used after they have been registered for 24 hours, and exports the
unused-credential gauge. Access-review credentials are marked unused only after
24 hours without a successful use. The endpoint returns
`503 admin-client-review-unavailable` if the authorizer is unavailable or
effective grants cannot be resolved.

## Resource configuration

The versioned API exposes provider metadata at `GET /admin/v1/providers` and
`GET /admin/v1/providers/{provider}`. `PUT /admin/v1/providers/{provider}`
creates or replaces one provider and requires the current configuration
revision in `If-Match`. `DELETE /admin/v1/providers/{provider}` disables an
unused provider; a provider referenced by a model group cannot be disabled.
`POST /admin/v1/providers/{provider}/validate` checks a candidate provider and
its model capability metadata without changing the active config. Provider
writes accept `api_key_env` references; credential fields, key
references, and headers are omitted from responses. `GET /admin/v1/models`
lists provider catalog entries with their effective dialect and capability
metadata. Provider and model dialect metadata is validated before activation.

`GET /admin/v1/callers/{id}/quota` reads one caller's effective quota and
requires `admin:quotas/read`. `POST /admin/v1/callers/{id}/quota` updates one caller's rolling quota. It
requires `If-Match`, uses the caller's stored project/environment domain for
authorization, and activates a new configuration revision so serving replicas
reload it through the normal revision path. Writes require database-backed
configuration mode.

`PUT /admin/v1/retention` replaces the retention policy and requires
`If-Match`. Any change that can delete more data (including enabling retention,
disabling dry-run, enabling or adding a class, or shortening its period)
requires `admin:retention/force`; without it, the request returns `403`.

`GET /admin/v1/projects` and `GET /admin/v1/projects/{project}` read projects
and their environments. `PUT /admin/v1/projects/{project}` creates or replaces
the project and environment list. `DELETE /admin/v1/projects/{project}` removes
an unused project and its memberships; projects referenced by active callers
return `409`. `DELETE /admin/v1/projects/{project}/environments/{environment}`
removes an unused environment and its memberships; the final environment must
be removed by deleting its project. A configured environment establishes its
`project/environment` authorization domain. Memberships are listed at
`GET /admin/v1/projects/{project}/environments/{environment}/memberships` and
created or updated with `POST` at that path. `DELETE` at the same path with
`/{user_id}` removes a membership. Membership writes are authorized in the
target environment domain; unconfigured environments return `404` and an
unauthorized target domain returns `403`.

Project writes may include `budget.daily_usd`, `budget.monthly_usd`, and
`budget.alert_thresholds` (integer percentages from 1 through 100). Completed
requests add their measured USD cost; each threshold emits one structured event
per UTC window, and reaching a ceiling blocks subsequent requests with HTTP 503
`project_budget_exceeded`. Budget counters are in memory per router process:
they reset on restart and are not shared across replicas, so ceilings are
approximate in multi-replica deployments. Remove or raise a ceiling to restore
admission after a trip; a new window also resets it.

The API exposes project and environment deletion and membership deletion. A
project cannot be deleted while caller entries still refer to it. Bulk target
changes use `POST /admin/v1/config/groups/{group}/targets:bulk`; provide 1–100
ordered `add` or `remove` changes and the server commits them as one revision.
Any invalid member rejects the whole batch.

Long-running control-plane work returns `202 Accepted` and an operation URL.
Read it with `GET /admin/v1/operations/{operation_id}` until it reaches
`succeeded` or `failed`. The result contains structured data or a stable safe
error code. Control-plane backup and restore use
`POST /admin/v1/control-plane/backups` and
`POST /admin/v1/control-plane/restores`. A backup's verifier-bearing bundle is
downloaded separately through
`GET /admin/v1/control-plane/backups/{operation_id}`; this route requires the
separate `admin:backup/read` grant. Protect the downloaded file as a credential
backup. New backups use a new mode-0600 output file. For disaster recovery,
migrate the target configuration and usage databases, stop the target instance,
then run `routerctl control-plane restore --offline --config bootstrap.yaml
--in backup.json --reason disaster-recovery`. The bootstrap must identify
both target stores. Start the router normally after restore. The audit row
records the reason and digest. Keep configuration and usage storage paths
consistent with the restored canonical configuration.

The v1 digest is SHA-256 over Go's compact JSON encoding of the typed v1
bundle with the digest field set to an empty string. The top-level field order
is schema, created_at, config, usage, sha256. Arrays retain their order and
row column names sort lexicographically. The server and CLI use the same
verifier, including for bundles generated by v5.0.x. No API operation executes migrations. `routerctl control-plane backup
--out FILE` polls the operation and writes the verified bundle. `routerctl groups
bulk-targets GROUP --change add=provider/model_ref` provides CLI parity for
atomic target batches. The generic `routerctl admin-resource` remains
available for other versioned routes.

Backups read each database inside a read-only snapshot transaction, with both
store snapshots opened before table scanning. The control-plane and usage stores
remain independent database transactions. Bundles are versioned, SHA-256 checked
and contain control-plane configuration sets/revisions, policy sets, admin key
verifiers, managed admin-client registrations, credential bindings and emergency
activation state, and audit records. Restore
accepts only a clean, already-migrated replica. Operation rows expire after
seven days and the store retains at most 500 records.

The CLI can call all versioned resource routes with `routerctl admin-resource METHOD --path
/admin/v1/...` and JSON `--body` for writes.

## Route map (legacy → `/admin/v1`)

Use this historical mapping to migrate clients. In v5, clients must call the versioned machine endpoint on the admin listener. Browser reports retain their session and CSRF checks.

| Legacy | `/admin/v1` | Object / action |
| --- | --- | --- |
| `GET /admin/config/groups` | `GET /admin/v1/config/groups` | `admin:config` / `read` |
| `GET /admin/config/groups/{group}` | `GET /admin/v1/config/groups/{group}` | `admin:config` / `read` |
| `PUT /admin/config/groups/{group}/targets` | `PUT /admin/v1/config/groups/{group}/targets` | `admin:config` / `write` (+`force`) |
| `POST /admin/config/groups/{group}/targets` | `POST /admin/v1/config/groups/{group}/targets` | `admin:config` / `write` (+`force`) |
| `DELETE /admin/config/groups/{group}/targets/{target_id...}` | same path under `/admin/v1` | `admin:config` / `write` (+`force`) |
| `POST /admin/config/groups/{group}/targets:validate` | same path under `/admin/v1` | `admin:config` / `write`, no side effect |
| `POST /admin/config/groups/{group}/rollback` | same path under `/admin/v1` | `admin:config` / `activate` |
| `GET /admin/config/groups/{group}/history` | same path under `/admin/v1` | `admin:config` / `read` |
| `POST /admin/config/groups/{group}/shadow` | same path under `/admin/v1` | `admin:shadow` / `write` |
| `GET /admin/config/groups/{group}/shadow` | same path under `/admin/v1` | `admin:config` / `read` |
| `POST /admin/config/groups/{group}/shadow/promote` | same path under `/admin/v1` | `admin:shadow` / `write` **and** `admin:config` / `write` (+`force`) |
| `DELETE /admin/config/groups/{group}/shadow` | same path under `/admin/v1` | `admin:shadow` / `write` |
| `GET /admin/config/status` | `GET /admin/v1/config/status` | `admin:config` / `read` |
| `POST /admin/config/sets` | `POST /admin/v1/config/sets` | `admin:config` / `activate` |
| `GET /admin/config/sets` | `GET /admin/v1/config/sets` | `admin:config` / `read` |
| `GET /admin/config/sets/{set_id}` | `GET /admin/v1/config/sets/{set_id}` | `admin:config` / `read` |
| `POST /admin/config/sets/{set_id}/activate` | same path under `/admin/v1` | `admin:config` / `activate` |
| `POST /admin/config/rollback` | `POST /admin/v1/config/rollback` | `admin:config` / `activate` |
| `GET /admin/config/diff` | `GET /admin/v1/config/diff` | `admin:config` / `read` |
| `GET /admin/callers` | `GET /admin/v1/callers` | `admin:callers` / `list` |
| `POST /admin/callers/issue` | `POST /admin/v1/callers/issue` | `admin:callers` / `issue` |
| — | `POST /admin/v1/honeytokens/issue` | `admin:callers` / `issue` |
| `POST /admin/callers/{id}/rotate` | `POST /admin/v1/callers/{id}/rotate` | `admin:callers` / `rotate` |
| `POST /admin/callers/{id}/revoke` | `POST /admin/v1/callers/{id}/revoke` | `admin:callers` / `revoke` |
| `POST /admin/training/export` | `POST /admin/v1/training/export` | `content:training` / `export` (whole-plane domain) |
| `POST /admin/training/outcomes/{request_id}` | `POST /admin/v1/training/outcomes/{request_id}` | `content:training` / `label` (whole-plane domain) |
| `GET /metrics` (admin listener) | `GET /admin/v1/metrics` | `metrics` / `read` (whole-plane domain) |
| `DELETE /v1/content-captures/{request_id}` | `DELETE /admin/v1/content-captures/{request_id}` | `content:capture` / `delete`, decided in the captured row's caller domain |
| `POST /v1/content-captures/purge-expired` | `POST /admin/v1/content-captures/purge-expired` | `content:capture` / `purge` (whole-plane domain) |
| `GET /admin/reports/api/version` | `GET /admin/v1/reports/version` | `admin:reports` / `read` |
| `GET /admin/reports/api/{summary,overview,savings,cfo}` | `GET /admin/v1/reports/{summary,overview,savings,cfo}` | `admin:reports` / `read` |
| `GET /admin/reports/api/{retention-status,provider-catalog-status,migrations}` | `GET /admin/v1/reports/{retention-status,provider-catalog-status,migrations}` | `admin:reports` / `read` |
| `GET /admin/reports/api/quota-status` | `GET /admin/v1/reports/quota-status` | `admin:reports` / `read` |
| `GET /admin/reports/api/requests` | `GET /admin/v1/reports/requests` | `admin:reports` / `read` |

The v5.0.0-only resources have no legacy serving-port aliases:

| Method and path | Authorization | Purpose |
| --- | --- | --- |
| `POST /admin/v1/config/groups/{group}/targets:bulk` | `admin:config` / `write` | Atomic target batch, 1–100 changes |
| `GET /admin/v1/operations/{operation_id}` | `admin:operations` / `read` | Operation status and safe structured result |
| `POST /admin/v1/control-plane/backups` | `admin:backup` / `write` | Start asynchronous backup |
| `GET /admin/v1/control-plane/backups/{operation_id}` | `admin:backup` / `read` | Download verifier-bearing backup bundle |
| `POST /admin/v1/control-plane/restores` | `admin:restore` / `write` | Start asynchronous restore into a clean replica |

The operation status resource never includes backup bundles. Grant backup read
only to operators that should handle API-key verifiers. Backup JSON includes
configuration and policy revisions plus the corresponding audit records; verify
its SHA-256 digest before restore. The operation store is bounded to 500 rows
and seven days, with a 64 MiB aggregate result cap. Backup and restore start
routes return `202 Accepted`, a `Location` header, and `Retry-After`; poll that
URL for completion. On SQLite, audited mutations wait for the writer and retry transient lock conflicts. A backup becomes downloadable only after its audit entry commits. The worker timeout is two minutes, while a status read marks
work stale only after five minutes, preserving a late worker success. Restore
replaces two independent databases sequentially, so it is not an atomic
cross-database transaction. If usage restore fails after config restore, the
service attempts bounded config cleanup and reports a safe failure if cleanup
cannot complete. Pending or running records stale for five minutes become
failed with `operation_timeout` when read. Migrations remain a non-serving CLI or
Kubernetes Job action; API reads do not bootstrap or alter the schema.
| `GET /admin/reports/api/request/{request_id}` | `GET /admin/v1/reports/requests/{request_id}` | `admin:reports` / `drilldown` |
| `GET /admin/reports/api/request-evidence` | `GET /admin/v1/reports/request-evidence` | `admin:reports` / `drilldown` |
| `GET /admin/reports/cfo/export.{csv,md}` | `GET /admin/v1/reports/cfo/export.{csv,md}` | `admin:reports` / `export` |
| `GET /admin/reports/export.md` | `GET /admin/v1/reports/export.md` | `admin:reports` / `export` |
| `GET /admin/reports/api/security/{events,overview}` | `GET /admin/v1/reports/security/{events,overview}` | `admin:security_reports` / `read` |
| `GET /admin/reports/security/export.csv` | `GET /admin/v1/reports/security/export.csv` | `admin:security_reports` / `export` |
| `GET /admin/reports/api/{savings-by-*,usage-by-*,model-groups-by-user,requested-models,provider-model-mix,latency-throughput,errors-fallbacks}` | `GET /admin/v1/reports/{same slug}` | `admin:reports` / `read` |

Reports keep their existing per-domain authorization: an administrator
authorized in `example/prod` still sees that domain's data, and the handler's
per-domain decisions remain authoritative.

Never mounted under `/admin/v1`: `/admin/auth/{login,callback,logout,me,check}`
(browser OIDC and sessions), the reports UI (`/admin/reports/`, `/static/`,
`/usage`) and every `/v1/*` inference route. The browser reports UI is not part of
the control plane and keeps its current login on the serving port.

## Versioning and deprecation

`/admin/v1` is the only version served in v4.8. A future version is a second
registry with its own document.

A deprecated operation keeps working and advertises its removal:

```
Deprecation: @<unix-seconds>     (RFC 9745)
Sunset: <HTTP-date>              (RFC 8594)
Link: <doc>; rel="deprecation"
```

Removal requires at least one minor release **and** 90 days between
`Deprecation` and `Sunset`; a test rejects a registry entry that declares a
shorter notice.

## Audit records, credential events and metrics

Every mutating operation writes exactly one audit row in the same transaction as its change,
in the database where the change lives: `router_config_change_events` for control-plane
changes (extended with the actor kind and credential ID, issuer, authorization domain,
object, `authz_action`, operation, request ID, outcome, before/after document hashes and an
operator ticket) and `router_admin_audit_events` for usage-database changes. A failed audit
insert aborts the change, so a write is refused rather than committed unaudited.

Credential lifecycle changes (issue, rotate, revoke) write their audit row **and** a
redacted credential event in the same transaction. Each authentication outcome is durably
recorded before the request proceeds, per credential kind with a keyed client-IP digest
(HMAC-SHA256). The key comes from `ROUTER_ADMIN_CLIENT_IP_HASH_KEY`; without it a random
per-process key is used, so digests and the per-source failure caps are then per-process only
and do not correlate across replicas or restarts. Authentication events with identical
credential, outcome, and IP digest in a five-minute window are durably counted in an
unchained counter row before the request proceeds; when the window closes, the count is
written as one chained audit row. Pending counters survive restart and flush at shutdown.
Counters are isolated by replica, and shutdown flushes only that replica's pending buckets;
the periodic flusher also drains closed buckets left by a stopped replica. If all 4,096 counter
buckets are occupied, the request falls back to a direct chained audit write.
Lifecycle events remain individually recorded. One source can create at most ten failure rows per minute, so a
credential-guessing flood cannot grow the audit table. `admin.api.audit.retention_days`
(default 90) governs how long admin audit rows are kept.

`GET /admin/v1/audit-events/export` includes the complete redacted audit fields from these
tables. Each row stores a SHA-256 link in its write transaction; retention preserves a
checkpoint row at the prune boundary. Verify a saved export with
`metrum-ai-routerctl audit verify <export.json>`. The canonical serialization and hash recipe
are documented in [Admin audit exports](ADMIN_AUDIT.md).

Admin-plane metrics are rendered only on an admin-plane scrape:

```
router_admin_requests_total{operation,object,action,status}
router_admin_request_duration_seconds{operation}
router_admin_authz_denials_total{object,action,reason}
router_admin_rate_limited_total{operation}
router_admin_authentications_total{kind,outcome}
router_admin_idempotent_replays_total{operation}
router_admin_audit_write_failures_total{kind}
router_admin_revision{scope="config"|"policy",kind="desired"|"applied"}
```

Labels are registry- or catalogue-bounded. The serving-port `/metrics` output is unchanged.
`router_admin_revision` is omitted when the values are not known rather than publishing a
misleading zero.

### Stated limits for v4.8

- Audit rows are written in the change's transaction; a separate delivery/export worker with
  at-least-once semantics, bounded retries and poison handling is tracked on #821, not built
  here.
- The legacy (non-`/admin/v1`) content-capture purge, delete and training-label paths still
  use their existing best-effort audit emission; only the versioned admin plane is
  transactional today.
- Authentication events collapse per second per credential and are capped per source per minute;
  the counter is the record of the collapsed volume. Lifecycle events remain individually recorded.

## Regenerating the contract

```bash
make admin-openapi        # rewrite docs/specs/admin-v1.openapi.json
make admin-openapi-check  # drift + schema-coverage + registry integrity
```

## Known limits

- Response schemas are exact where a handler returns a typed value. Handlers that
  still return an untyped object are documented as an open object whose
  description lists its members.
- Four operations have no representation to precondition on and therefore do not
  require `If-Match`: training export, training outcome labelling, content-capture
  deletion and expired-capture purge. They are commands addressed by an immutable
  ID and are named here rather than left implicit.
- Reports endpoints keep their own validated parameter set; the spec documents
  them without the contract layer's unknown-parameter rejection.
- With no configuration control-plane database (file mode), Idempotency-Key
  records live for the lifetime of the process. Deployments that use configuration
  database mode persist them in `router_admin_idempotency` (config control-plane
  schema phase 10).

## Edit a caller

`PATCH /admin/v1/callers/{id}` accepts a partial update in database configuration mode. Grant `admin:callers` action `update` in the caller's stored project/environment to the authenticated operator. Send the current config revision in `If-Match`. Use the same `Idempotency-Key` and body when retrying a request with an unknown outcome.

```json
{"allow":["support"],"rate":{"rpm":120},"labels":{"team":"support"}}
```

Supply at least one of these fields. An allow list replaces the previous list and accepts 1–256 distinct configured model groups.

Set a positive integer for requests per minute (`rpm`), tokens per minute (`tpm`) or simultaneous in-flight requests (`concurrent`). Omitted limits retain their values. To remove a caller-level cap, send e.g. `{"rate":{"remove":["rpm","concurrent"]}}`. The success receipt echoes the names in `removed_rate_limits`. The quota status read shows zero for each removed cap. Other admission controls still apply. Zero, negative values, duplicate removal names and setting and removing the same limit are rejected.

Honeytokens accept label edits only. A caller-domain update grant authorizes that domain. An administrator with a global caller-update grant can edit across domains.

Labels replace the previous descriptive metadata. An empty object clears the labels. A caller may have up to 32 labels, with ASCII letters, digits, dots, underscores or hyphens in keys (1–64 bytes), and up to 128 bytes of text without control characters in each value. Existing credentials, roles, status, quota and project membership are preserved.

Run `metrum-ai-routerctl callers update --file caller-patch.json --if-match '"rev-7"' --idempotency-key change-42 CALLER_ID` with the usual admin connection flags or environment. Success returns `caller_id`, `set_id` and `revision`. A stale revision requires a fresh read before retrying.

## Delete a retired caller

After revocation, send `DELETE /admin/v1/callers/{id}` with the reviewed revision in `If-Match` and a stable `Idempotency-Key`. The operator needs the `delete` action on `admin:callers` in the stored caller domain. An active or contained caller returns 409. Success returns the caller ID, new revision and set ID. Only the active directory changes. Prior configuration sets, usage history and audit events retain their records. To retry through the CLI, repeat `metrum-ai-routerctl callers delete --if-match '"rev-N"' --idempotency-key KEY CALLER_ID` with the original revision and key.

## Local admin test instance

Run `make admin-test-server` for a disposable SQLite router with a loopback mock provider. The command prints the serving URL, admin URL, and private operator credential file path. Supply the path to routerctl with `--admin-key-file`. Stop the instance with Ctrl-C or run `make admin-test-server-stop` from the same checkout. Shutdown removes the instance configuration, generated credentials and both databases.

Run `make admin-e2e` for the minimal configuration and `make admin-e2e FULL=1` with API-issued key authentication and explicit TLS client-auth defaulting. Each run builds the shipped binaries, exports the production operation inventory and starts a fresh router. Missing operations, unexpected failures and unexpected passes fail the suite. Entries marked XFAIL identify outstanding issue #1404 behavior. These entries do not establish successful operation coverage.

Use `admin-resource PATCH --path /admin/v1/callers/ID --body JSON` for partial updates.
Pass each query parameter as `--query key=value`. The CLI URL-encodes names
and values and preserves repeated keys. The path must exclude query strings
and fragments. For example, request evidence accepts `--query request_id=ID`.
Use `--page-info` on a JSON GET to emit an envelope with `data` and, when
available, `next_cursor`. On `/admin/v1/audit-events/export`, `--all` follows
the cursor and emits one complete JSON page per line in order. A failed page
returns a nonzero exit code. For the containment webhook, pass the private
shared secret file with `--webhook-secret-file` alongside the normal listener
credential. The CLI signs the exact transmitted body with a fresh nonce.
The OpenAPI document includes the five managed-key operations. Their
`x-admin-availability` annotation identifies the authoritative key store
needed to mount the lifecycle routes and the setting needed to authenticate
using issued keys.

## Configuration-file settings

Listener addresses, TLS certificate and client trust paths, database connection settings, and the instance runtime scope are startup inputs. The process needs these to open its listeners and select the authoritative databases before serving admin requests. Supply provider secrets through environment references. Runtime configuration and credential administration use the scoped operations below.

## CLI coverage

Substitute concrete resource identifiers for path parameters. Append the credential-file and listener flags appropriate to your instance. Mutating requests may also require a body, a revision, or an idempotency key. Webhook submission additionally requires the signing secret file.

<!-- admin-coverage:start -->
| Operation | CLI invocation |
| --- | --- |
| `activateConfigSet` | `routerctl admin-resource POST --path /admin/v1/config/sets/{set_id}/activate` |
| `activatePolicySet` | `routerctl admin-resource POST --path /admin/v1/policy-sets/{set_id}/activate` |
| `adaptiveUpstreamBackoff` | `routerctl admin-resource GET --path /admin/v1/reports/adaptive-upstream-backoff` |
| `addConfigGroupTarget` | `routerctl admin-resource POST --path /admin/v1/config/groups/{group}/targets` |
| `admissionReasons` | `routerctl admin-resource GET --path /admin/v1/reports/admission-reasons` |
| `anomalies` | `routerctl admin-resource GET --path /admin/v1/reports/anomalies` |
| `applyQuotaDefaultsMigration` | `routerctl admin-resource PUT --path /admin/v1/config/quota-defaults` |
| `bulkConfigGroupTargets` | `routerctl admin-resource POST --path /admin/v1/config/groups/{group}/targets:bulk` |
| `cache` | `routerctl admin-resource GET --path /admin/v1/reports/cache` |
| `capabilityUsage` | `routerctl admin-resource GET --path /admin/v1/reports/capability-usage` |
| `clientBreakdown` | `routerctl admin-resource GET --path /admin/v1/reports/client-breakdown` |
| `clientImpact` | `routerctl admin-resource GET --path /admin/v1/reports/client-impact` |
| `containCallerWebhook` | `routerctl admin-resource POST --path /admin/v1/containment/webhook` |
| `containCaller` | `routerctl admin-resource POST --path /admin/v1/containment` |
| `contractBuckets` | `routerctl admin-resource GET --path /admin/v1/reports/contract-buckets` |
| `contractWorkloads` | `routerctl admin-resource GET --path /admin/v1/reports/contract-workloads` |
| `createAdminClient` | `routerctl admin-resource POST --path /admin/v1/clients` |
| `createPolicyRoleMembership` | `routerctl admin-resource POST --path /admin/v1/policy-sets/{set_id}/role-memberships` |
| `createPolicyRule` | `routerctl admin-resource POST --path /admin/v1/policy-sets/{set_id}/rules` |
| `createPolicySet` | `routerctl admin-resource POST --path /admin/v1/policy-sets` |
| `deleteAdminAuditEvent` | `routerctl admin-resource DELETE --path /admin/v1/audit-events/{event_id}` |
| `deleteAdminClient` | `routerctl admin-resource DELETE --path /admin/v1/clients/{client}` |
| `deleteCaller` | `routerctl admin-resource DELETE --path /admin/v1/callers/{id}` |
| `deleteContentCapture` | `routerctl admin-resource DELETE --path /admin/v1/content-captures/{request_id}` |
| `deletePolicyRoleMembership` | `routerctl admin-resource DELETE --path /admin/v1/policy-sets/{set_id}/role-memberships/{record_id}` |
| `deletePolicyRule` | `routerctl admin-resource DELETE --path /admin/v1/policy-sets/{set_id}/rules/{record_id}` |
| `deletePolicySet` | `routerctl admin-resource DELETE --path /admin/v1/policy-sets/{set_id}` |
| `deleteProjectEnvironmentMembership` | `routerctl admin-resource DELETE --path /admin/v1/projects/{project}/environments/{environment}/memberships/{user_id}` |
| `deleteProjectEnvironment` | `routerctl admin-resource DELETE --path /admin/v1/projects/{project}/environments/{environment}` |
| `deleteProject` | `routerctl admin-resource DELETE --path /admin/v1/projects/{project}` |
| `diffConfig` | `routerctl admin-resource GET --path /admin/v1/config/diff` |
| `diffPolicySet` | `routerctl admin-resource GET --path /admin/v1/policy-sets/{set_id}/diff` |
| `disableAdminClient` | `routerctl admin-resource POST --path /admin/v1/clients/{client}/disable` |
| `disableProvider` | `routerctl admin-resource DELETE --path /admin/v1/providers/{provider}` |
| `dynamicScoreBuckets` | `routerctl admin-resource GET --path /admin/v1/reports/dynamic-score-buckets` |
| `dynamicSignals` | `routerctl admin-resource GET --path /admin/v1/reports/dynamic-signals` |
| `dynamicThresholds` | `routerctl admin-resource GET --path /admin/v1/reports/dynamic-thresholds` |
| `enableAdminClient` | `routerctl admin-resource POST --path /admin/v1/clients/{client}/enable` |
| `errorsFallbacks` | `routerctl admin-resource GET --path /admin/v1/reports/errors-fallbacks` |
| `expensiveRequests` | `routerctl admin-resource GET --path /admin/v1/reports/expensive-requests` |
| `exportAdminAudit` | `routerctl admin-resource GET --path /admin/v1/audit-events/export` |
| `exportAdminReportMarkdown` | `routerctl admin-resource GET --path /admin/v1/reports/export.md` |
| `exportAdminSecurityCSV` | `routerctl admin-resource GET --path /admin/v1/reports/security/export.csv` |
| `exportAdminSecurityIncidentJSON` | `routerctl admin-resource GET --path /admin/v1/reports/security/export.json` |
| `exportAdminSecurityIncidentMarkdown` | `routerctl admin-resource GET --path /admin/v1/reports/security/export.md` |
| `exportCFOReportCSV` | `routerctl admin-resource GET --path /admin/v1/reports/cfo/export.csv` |
| `exportCFOReportMarkdown` | `routerctl admin-resource GET --path /admin/v1/reports/cfo/export.md` |
| `exportTrainingData` | `routerctl admin-resource POST --path /admin/v1/training/export` |
| `fallbackHealth` | `routerctl admin-resource GET --path /admin/v1/reports/fallback-health` |
| `getAdminClientAccessReview` | `routerctl admin-resource GET --path /admin/v1/clients/access-review` |
| `getAdminClient` | `routerctl admin-resource GET --path /admin/v1/clients/{client}` |
| `getAdminContainmentStatus` | `routerctl admin-resource GET --path /admin/v1/containment` |
| `getAdminKey` | `routerctl admin-resource GET --path /admin/v1/admin-keys/{id}` |
| `getAdminMetrics` | `routerctl admin-resource GET --path /admin/v1/metrics` |
| `getAdminMigrationStatus` | `routerctl admin-resource GET --path /admin/v1/reports/migrations` |
| `getAdminOperation` | `routerctl admin-resource GET --path /admin/v1/operations/{operation_id}` |
| `getAdminProviderCatalogStatus` | `routerctl admin-resource GET --path /admin/v1/reports/provider-catalog-status` |
| `getAdminQuotaStatus` | `routerctl admin-resource GET --path /admin/v1/reports/quota-status` |
| `getAdminReportOverview` | `routerctl admin-resource GET --path /admin/v1/reports/overview` |
| `getAdminReportRequestEvidence` | `routerctl admin-resource GET --path /admin/v1/reports/request-evidence` |
| `getAdminReportRequest` | `routerctl admin-resource GET --path /admin/v1/reports/requests/{request_id}` |
| `getAdminReportSavings` | `routerctl admin-resource GET --path /admin/v1/reports/savings` |
| `getAdminReportSummary` | `routerctl admin-resource GET --path /admin/v1/reports/summary` |
| `getAdminReportVersion` | `routerctl admin-resource GET --path /admin/v1/reports/version` |
| `getAdminRetentionStatus` | `routerctl admin-resource GET --path /admin/v1/reports/retention-status` |
| `getAdminSecurityOverview` | `routerctl admin-resource GET --path /admin/v1/reports/security/overview` |
| `getAdminSecurityPostureReport` | `routerctl admin-resource GET --path /admin/v1/reports/security/posture/latest` |
| `getCFOReport` | `routerctl admin-resource GET --path /admin/v1/reports/cfo` |
| `getCallerQuota` | `routerctl admin-resource GET --path /admin/v1/callers/{id}/quota` |
| `getConfigGroupShadow` | `routerctl admin-resource GET --path /admin/v1/config/groups/{group}/shadow` |
| `getConfigGroup` | `routerctl admin-resource GET --path /admin/v1/config/groups/{group}` |
| `getConfigSet` | `routerctl admin-resource GET --path /admin/v1/config/sets/{set_id}` |
| `getConfigStatus` | `routerctl admin-resource GET --path /admin/v1/config/status` |
| `getControlPlaneBackup` | `routerctl admin-resource GET --path /admin/v1/control-plane/backups/{operation_id}` |
| `getPolicyRoleMembership` | `routerctl admin-resource GET --path /admin/v1/policy-sets/{set_id}/role-memberships/{record_id}` |
| `getPolicyRule` | `routerctl admin-resource GET --path /admin/v1/policy-sets/{set_id}/rules/{record_id}` |
| `getPolicySet` | `routerctl admin-resource GET --path /admin/v1/policy-sets/{set_id}` |
| `getProject` | `routerctl admin-resource GET --path /admin/v1/projects/{project}` |
| `getProvider` | `routerctl admin-resource GET --path /admin/v1/providers/{provider}` |
| `importConfigSet` | `routerctl admin-resource POST --path /admin/v1/config/sets` |
| `inputTokenBuckets` | `routerctl admin-resource GET --path /admin/v1/reports/input-token-buckets` |
| `issueAdminKey` | `routerctl admin-resource POST --path /admin/v1/admin-keys` |
| `issueCaller` | `routerctl admin-resource POST --path /admin/v1/callers/issue` |
| `issuePreparedHoneytoken` | `routerctl admin-resource POST --path /admin/v1/honeytokens/issue` |
| `labelTrainingOutcome` | `routerctl admin-resource POST --path /admin/v1/training/outcomes/{request_id}` |
| `latencyThroughput` | `routerctl admin-resource GET --path /admin/v1/reports/latency-throughput` |
| `listAdminClients` | `routerctl admin-resource GET --path /admin/v1/clients` |
| `listAdminKeys` | `routerctl admin-resource GET --path /admin/v1/admin-keys` |
| `listAdminReportRequests` | `routerctl admin-resource GET --path /admin/v1/reports/requests` |
| `listAdminSecurityEvents` | `routerctl admin-resource GET --path /admin/v1/reports/security/events` |
| `listCallers` | `routerctl admin-resource GET --path /admin/v1/callers` |
| `listConfigGroupHistory` | `routerctl admin-resource GET --path /admin/v1/config/groups/{group}/history` |
| `listConfigGroups` | `routerctl admin-resource GET --path /admin/v1/config/groups` |
| `listConfigSets` | `routerctl admin-resource GET --path /admin/v1/config/sets` |
| `listModelCatalog` | `routerctl admin-resource GET --path /admin/v1/models` |
| `listPolicyRoleMemberships` | `routerctl admin-resource GET --path /admin/v1/policy-sets/{set_id}/role-memberships` |
| `listPolicyRules` | `routerctl admin-resource GET --path /admin/v1/policy-sets/{set_id}/rules` |
| `listPolicySets` | `routerctl admin-resource GET --path /admin/v1/policy-sets` |
| `listProjectEnvironmentMemberships` | `routerctl admin-resource GET --path /admin/v1/projects/{project}/environments/{environment}/memberships` |
| `listProjects` | `routerctl admin-resource GET --path /admin/v1/projects` |
| `listProviders` | `routerctl admin-resource GET --path /admin/v1/providers` |
| `maxTokenBuckets` | `routerctl admin-resource GET --path /admin/v1/reports/max-token-buckets` |
| `modelGroupsByUser` | `routerctl admin-resource GET --path /admin/v1/reports/model-groups-by-user` |
| `planQuotaDefaultsMigration` | `routerctl admin-resource POST --path /admin/v1/config/quota-defaults/plan` |
| `projectChargeback` | `routerctl admin-resource GET --path /admin/v1/reports/project-chargeback` |
| `promoteConfigGroupShadow` | `routerctl admin-resource POST --path /admin/v1/config/groups/{group}/shadow/promote` |
| `providerCapacityShaping` | `routerctl admin-resource GET --path /admin/v1/reports/provider-capacity-shaping` |
| `providerModelMix` | `routerctl admin-resource GET --path /admin/v1/reports/provider-model-mix` |
| `purgeExpiredContentCaptures` | `routerctl admin-resource POST --path /admin/v1/content-captures/purge-expired` |
| `putProjectEnvironmentMembership` | `routerctl admin-resource POST --path /admin/v1/projects/{project}/environments/{environment}/memberships` |
| `putProject` | `routerctl admin-resource PUT --path /admin/v1/projects/{project}` |
| `putProvider` | `routerctl admin-resource PUT --path /admin/v1/providers/{provider}` |
| `putRetentionPolicy` | `routerctl admin-resource PUT --path /admin/v1/retention` |
| `quotasBudgets` | `routerctl admin-resource GET --path /admin/v1/reports/quotas-budgets` |
| `registerAdminClientCredential` | `routerctl admin-resource POST --path /admin/v1/clients/{client}/credentials` |
| `removeConfigGroupTarget` | `routerctl admin-resource DELETE --path /admin/v1/config/groups/{group}/targets/{target_id...}` |
| `replaceConfigGroupTargets` | `routerctl admin-resource PUT --path /admin/v1/config/groups/{group}/targets` |
| `replacePolicyRoleMembership` | `routerctl admin-resource PUT --path /admin/v1/policy-sets/{set_id}/role-memberships/{record_id}` |
| `replacePolicyRule` | `routerctl admin-resource PUT --path /admin/v1/policy-sets/{set_id}/rules/{record_id}` |
| `replacePolicySet` | `routerctl admin-resource PUT --path /admin/v1/policy-sets/{set_id}` |
| `requestShapeFailures` | `routerctl admin-resource GET --path /admin/v1/reports/request-shape-failures` |
| `requestShapeMismatches` | `routerctl admin-resource GET --path /admin/v1/reports/request-shape-mismatches` |
| `requestedModels` | `routerctl admin-resource GET --path /admin/v1/reports/requested-models` |
| `resolveToolApproval` | `routerctl admin-resource POST --path /admin/v1/tool-approvals/{approval_id}` |
| `revokeAdminClientCredential` | `routerctl admin-resource DELETE --path /admin/v1/clients/{client}/credentials/{credential}` |
| `revokeAdminKey` | `routerctl admin-resource POST --path /admin/v1/admin-keys/{id}/revoke` |
| `revokeCaller` | `routerctl admin-resource POST --path /admin/v1/callers/{id}/revoke` |
| `rollbackConfigGroup` | `routerctl admin-resource POST --path /admin/v1/config/groups/{group}/rollback` |
| `rollbackConfigSet` | `routerctl admin-resource POST --path /admin/v1/config/rollback` |
| `rollbackPolicySet` | `routerctl admin-resource POST --path /admin/v1/policy-sets/{set_id}/rollback` |
| `rotateAdminKey` | `routerctl admin-resource POST --path /admin/v1/admin-keys/{id}/rotate` |
| `rotateCaller` | `routerctl admin-resource POST --path /admin/v1/callers/{id}/rotate` |
| `routingDecisions` | `routerctl admin-resource GET --path /admin/v1/reports/routing-decisions` |
| `saveAdminSecurityPostureReport` | `routerctl admin-resource POST --path /admin/v1/reports/security/posture/latest` |
| `savingsByGroup` | `routerctl admin-resource GET --path /admin/v1/reports/savings-by-group` |
| `savingsByKey` | `routerctl admin-resource GET --path /admin/v1/reports/savings-by-key` |
| `savingsByProject` | `routerctl admin-resource GET --path /admin/v1/reports/savings-by-project` |
| `savingsByProviderModel` | `routerctl admin-resource GET --path /admin/v1/reports/savings-by-provider-model` |
| `savingsByUser` | `routerctl admin-resource GET --path /admin/v1/reports/savings-by-user` |
| `simulatePolicySet` | `routerctl admin-resource POST --path /admin/v1/policy-sets/{set_id}/simulate` |
| `startConfigGroupShadow` | `routerctl admin-resource POST --path /admin/v1/config/groups/{group}/shadow` |
| `startControlPlaneBackup` | `routerctl admin-resource POST --path /admin/v1/control-plane/backups` |
| `startControlPlaneRestore` | `routerctl admin-resource POST --path /admin/v1/control-plane/restores` |
| `stopConfigGroupShadow` | `routerctl admin-resource DELETE --path /admin/v1/config/groups/{group}/shadow` |
| `targetValidation` | `routerctl admin-resource GET --path /admin/v1/reports/target-validation` |
| `trafficShapingByClient` | `routerctl admin-resource GET --path /admin/v1/reports/traffic-shaping-by-client` |
| `trafficShapingByGroup` | `routerctl admin-resource GET --path /admin/v1/reports/traffic-shaping-by-group` |
| `trafficShapingByKey` | `routerctl admin-resource GET --path /admin/v1/reports/traffic-shaping-by-key` |
| `trafficShapingByUser` | `routerctl admin-resource GET --path /admin/v1/reports/traffic-shaping-by-user` |
| `trafficShapingOverview` | `routerctl admin-resource GET --path /admin/v1/reports/traffic-shaping-overview` |
| `trafficTuningAdvisor` | `routerctl admin-resource GET --path /admin/v1/reports/traffic-tuning-advisor` |
| `troubleshootingBuckets` | `routerctl admin-resource GET --path /admin/v1/reports/troubleshooting-buckets` |
| `updateAdminClient` | `routerctl admin-resource PUT --path /admin/v1/clients/{client}` |
| `updateCallerQuota` | `routerctl admin-resource POST --path /admin/v1/callers/{id}/quota` |
| `updateCaller` | `routerctl admin-resource PATCH --path /admin/v1/callers/{id}` |
| `upstreamFailures` | `routerctl admin-resource GET --path /admin/v1/reports/upstream-failures` |
| `usageByCaller` | `routerctl admin-resource GET --path /admin/v1/reports/usage-by-caller` |
| `usageByKey` | `routerctl admin-resource GET --path /admin/v1/reports/usage-by-key` |
| `userClientImpact` | `routerctl admin-resource GET --path /admin/v1/reports/user-client-impact` |
| `validateConfigGroupTargets` | `routerctl admin-resource POST --path /admin/v1/config/groups/{group}/targets:validate` |
| `validatePolicySet` | `routerctl admin-resource POST --path /admin/v1/policy-sets/{set_id}/validate` |
| `validateProvider` | `routerctl admin-resource POST --path /admin/v1/providers/{provider}/validate` |
<!-- admin-coverage:end -->
Offline restore acquires exclusive runtime locks on both databases. The configuration store commits first and the usage store commits second. A failure or interruption between the commits leaves a partially restored target. Keep the instance stopped, re-create and re-migrate both target stores, then retry with the verified bundle.
Named online lists publish the caller-list/v2, provider-list/v2 and model-list/v2 schema versions with the API's public rows under `data`. Provider rows contain `id` and `provider`. Model-group rows include `targets`. Online customer-status/v2 contains the active config status under `config` and reports authority `active-admin-api`. Local reads preserve their v1 schemas and row shapes.
