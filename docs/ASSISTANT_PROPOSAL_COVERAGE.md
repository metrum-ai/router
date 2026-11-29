<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Confirmed conversation operations for #1237

The console supports 33 of the 56 propose-class operations in the registry. Each path requires a mounted operation, an authenticated console session with assistant access, console writes enabled and the grants listed below.

| Operation | Domain | Required object/action | Revision | Typed confirmation | Path or gap |
|---|---|---|---|---|---|
| `activateConfigSet` | global | admin:config/activate | config | yes | Fixed body |
| `activatePolicySet` | global | admin:policy/activate | policy | yes | Policy transaction |
| `addConfigGroupTarget` | global | admin:config/write; admin:config/force (body.force) | config | no | Form |
| `bulkConfigGroupTargets` | global | admin:config/write | config | no | Form |
| `containCaller` | global and stored caller | admin:containment/contain in both domains | config | yes | Suspend by caller ID. Release uses the admin listener. |
| `createAdminClient` | global | admin:clients/create | none | no | Client store |
| `createPolicyRoleMembership` | global | admin:policy/write | policy | no | Policy transaction |
| `createPolicyRule` | global | admin:policy/write | policy | no | Policy transaction |
| `createPolicySet` | global | admin:policy/write | policy | no | Policy transaction |
| `deleteAdminAuditEvent` | credential | admin:audit/delete | none | yes | Audit deletion |
| `deleteAdminClient` | global | admin:clients/delete | none | yes | Client store |
| `deleteCaller` | caller-target | admin:callers/delete | config | yes | Bodyless |
| `deleteConfigGroup` | global | admin:config/write | config | yes | Bodyless |
| `deleteContentCapture` | captured-row | content:capture/delete | none | yes | Capture row |
| `deletePolicyRoleMembership` | global | admin:policy/write | policy | yes | Policy transaction |
| `deletePolicyRule` | global | admin:policy/write | policy | yes | Policy transaction |
| `deletePolicySet` | global | admin:policy/write | policy | yes | Policy transaction |
| `deleteProject` | global | admin:projects/write | config | yes | Bodyless |
| `deleteProjectEnvironment` | global | admin:projects/write | config | yes | Bodyless |
| `deleteProjectEnvironmentMembership` | project-environment | admin:memberships/write | config | yes | Bodyless |
| `deleteProjectMembership` | project | admin:memberships/write | config | yes | Bodyless |
| `disableAdminClient` | global | admin:clients/disable | none | no | Client store |
| `disableProvider` | global | admin:providers/write | config | no | Bodyless |
| `enableAdminClient` | global | admin:clients/enable | none | no | Client store |
| `issueCaller` | caller-target | admin:callers/issue | config | no | Form |
| `labelTrainingOutcome` | global | content:training/label | none | no | Training outcome |
| `promoteConfigGroupShadow` | global | admin:shadow/write; admin:config/write (always); admin:config/force (body.force) | config | no | Fixed body |
| `purgeExpiredContentCaptures` | global | content:capture/purge | none | yes | Capture purge |
| `putConfigGroup` | global | admin:config/write | config | no | Form |
| `putProject` | global | admin:projects/write; admin:budgets/write (body.budget) | config | conditional | Form |
| `putProvider` | global | admin:providers/write | config | no | Host credential reference form |
| `putProjectEnvironmentMembership` | project-environment | admin:memberships/write | config | no | Form |
| `putProjectMembership` | project | admin:memberships/write | config | no | Form |
| `putRetentionPolicy` | global | admin:retention/write; admin:retention/force (body.force) | config | conditional | Form |
| `removeConfigGroupTarget` | global | admin:config/write; admin:config/force (body.force) | config | no | Bodyless |
| `replaceConfigGroupTargets` | global | admin:config/write; admin:config/force (body.force) | config | no | Form |
| `replacePolicyRoleMembership` | global | admin:policy/write | policy | no | Policy transaction |
| `replacePolicyRule` | global | admin:policy/write | policy | no | Policy transaction |
| `replacePolicySet` | global | admin:policy/write | policy | no | Policy transaction |
| `revokeAdminClientCredential` | global | admin:clients/revoke | none | yes | Client store |
| `revokeCaller` | caller-target | admin:callers/revoke | config | yes | Bodyless |
| `rollbackConfigGroup` | global | admin:config/activate | config | yes | Form |
| `rollbackConfigSet` | global | admin:config/activate | config | yes | Form |
| `rollbackPolicySet` | global | admin:policy/rollback | policy | yes | Policy transaction |
| `rotateCaller` | caller-target | admin:callers/rotate | config | yes | One-time browser credential delivery |
| `saveAdminSecurityPostureReport` | handler | admin:security_reports/write | none | no | Posture report |
| `simulatePolicySet` | global | admin:policy/read | none | no | Machine principal required |
| `startConfigGroupShadow` | global | admin:shadow/write | config | no | Form |
| `startControlPlaneBackup` | global | admin:backup/write | none | no | Bodyless asynchronous start |
| `stopConfigGroupShadow` | global | admin:shadow/write | config | no | Fixed body |
| `updateAdminClient` | global | admin:clients/update | none | no | Client store |
| `updateCaller` | caller-target | admin:callers/update | config | no | Form |
| `updateCallerQuota` | caller-target | admin:quotas/write | config | no | Form |
| `validateConfigGroupTargets` | global | admin:config/write | none | no | Confirmed validation form |
| `validatePolicySet` | global | admin:policy/read | none | no | Confirmed validation |
| `validateProvider` | global | admin:providers/write | none | no | Confirmed validation form |

## Implemented surface

Forms take reviewed request fields from the registry prototype. Target additions and replacements accept live catalog references. Bulk changes offer catalog-backed add/remove choices. Shadow starts accept a catalog candidate, a positive sampling fraction up to one, and a request cap of 1–100,000. These forms require global catalog read in addition to the write grant. Initial group targets also require catalog read. Group edit prefill requires config read. The issuer form needs config read for its allow list, and quota edits need quota read. Rollback forms also require global config read and offer the newest 200 validated set IDs from the current runtime scope. Scoped membership operations resolve the configured project or environment on open, submission and approval.

Target removal accepts a provider and model reference with individually validated path segments. Approval review rebuilds the exact path before dispatch. Fixed-body proposals use path identifiers and a server-generated empty object. Promotion requires both shadow write and config write. Target changes and promotion use normal eligibility checks with force disabled. Activation and rollback keep their typed phrases. Revision-guarded writes dispatch to the canonical mount with the proposal revision. Group rollback and shadow start/stop compare it inside the transaction. Promotion passes it into the group writer and commits the shadow status with the new target list.

Project forms edit an existing project’s name, description, status, budget ceilings and alert thresholds, or an existing environment’s name, description and status. They require the global project write grant and the project read grants (projects and budgets). The console session must match the project or be global. Budget fields also require budget write. A proposal that carries a budget or a non-active project or environment requires typed confirmation.

Retention forms edit global settings and individual settings of existing retention classes. Config read grants access to the stored declarations. The router merges edits against the reviewed revision and derives the force flag with the canonical deletion-risk check. An increase in deletion authority requires retention force and typed confirmation. Both handlers preserve unrelated YAML declarations.

Backup confirmation starts one asynchronous job and returns its operation ID and acceptance status. An identical confirmation returns the stored receipt. The operation-status and backup-download endpoints each enforce their own read grant.

## Remaining dependencies

- **Policy transaction.** The policy writer requires an authenticated machine principal in `authz_policy_mutation_tx.go`. Console dispatch also needs the policy revision source and governance access checks. Policy delete proposals previously passed discovery despite the machine-only guard. Keep these hidden until a console governance design covers the entire transaction.
- **Policy simulation.** After the global `admin:policy/read` decision, `policyAdminHandler.simulate` calls `validatePolicyPrincipalRequest` with `requireMachine=true`. The mounted POST returns HTTP 403 for the authenticated console principal before candidate lookup. Chat therefore offers no simulation proposal. Policy validation accepts that principal and returns a structural verdict. The separate activation guard still requires a machine principal.
- **Client store.** These operations have no config revision. They need client-store preconditions and replay semantics, plus reviewed typed client metadata for create/update.
- **Caller release.** The reports console permits suspension through a typed assistant proposal or the CSRF-protected Security Console. The proposal resolves the caller ID from the active set, binds the stored domain, and requires the operator to type `SUSPEND <id>`. The mount checks the global containment grant and the handler rechecks the stored domain and grant inside its transaction. An unbound global console dispatch for a scoped caller receives HTTP 403 (`containment-forbidden`), and a stale revision receives HTTP 412.
- Release uses the admin listener via `routerctl release` or `POST /admin/v1/containment`. A containment-only operator can resume a containment-owned suspension. Resuming an admin-owned suspension also requires caller issue, rotate and revoke in the stored domain. The reports endpoint returns HTTP 400 (`containment-invalid-request`) for a CSRF-authenticated resume. The end-to-end release test checks that inference stays blocked until the admin listener accepts release. See [Admin authentication](ADMIN_AUTH.md).
- **Capture row and capture purge.** Single deletion requires captured-row domain resolution. Both operations need replay and stale-target semantics independent of the config revision.
- **Training outcome.** Requires a typed outcome and usage-store replay without a config revision.
- **Posture report.** Requires a bounded structured findings payload and handler-domain dispatch. The registry declares an open request shape.
- **Audit deletion.** Requires credential-domain authorization and audit-store deletion semantics independent of configuration changes.
