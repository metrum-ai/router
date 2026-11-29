<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Confirmed conversation operations for #1237

The console supports all 58 propose-class operations in the registry. Each path requires a mounted operation, an authenticated console session with assistant access, console writes enabled and the grants listed below.

| Operation | Domain | Required object/action | Revision | Typed confirmation | Path or gap |
|---|---|---|---|---|---|
| `activateConfigSet` | global | admin:config/activate | config | yes | Fixed body |
| `activatePolicySet` | global | admin:policy/activate and security-admin membership | policy | yes | Confirmed dispatch |
| `addConfigGroupTarget` | global | admin:config/write; admin:config/force (body.force) | config | no | Form |
| `bulkConfigGroupTargets` | global | admin:config/write | config | no | Form |
| `containCaller` | global and stored caller | admin:containment/contain in both domains | config | yes | Suspend or resume by caller ID. Admin-owned release also requires caller administration. |
| `createAdminClient` | global | admin:clients/create | client target | yes | Operator ID and name form |
| `createPolicyRoleMembership` | global | admin:policy/write and security-admin membership | policy | yes | Trusted form |
| `createPolicyRule` | global | admin:policy/write and security-admin membership | policy | yes | Trusted form |
| `createPolicySet` | global | admin:policy/write and security-admin membership | policy | yes | Trusted form |
| `deleteAdminAuditEvent` | credential | admin:audit/delete | audit event hash | yes | Oldest anchored usage event in the credential domain |
| `deleteAdminClient` | global | admin:clients/delete | client target | yes | Bodyless |
| `deleteCaller` | caller-target | admin:callers/delete | config | yes | Bodyless |
| `deleteConfigGroup` | global | admin:config/write | config | yes | Bodyless |
| `deleteContentCapture` | captured-row | content:capture/delete | selection hash | yes | Reviewed captures for one request in its capture-time domain |
| `deletePolicyRoleMembership` | global | admin:policy/write and security-admin membership | policy | yes | Confirmed dispatch |
| `deletePolicyRule` | global | admin:policy/write and security-admin membership | policy | yes | Confirmed dispatch |
| `deletePolicySet` | global | admin:policy/write and security-admin membership | policy | yes | Confirmed dispatch |
| `deleteProject` | global | admin:projects/write | config | yes | Bodyless |
| `deleteProjectEnvironment` | global | admin:projects/write | config | yes | Bodyless |
| `deleteProjectEnvironmentMembership` | project-environment | admin:memberships/write | config | yes | Bodyless |
| `deleteProjectMembership` | project | admin:memberships/write | config | yes | Bodyless |
| `disableAdminClient` | global | admin:clients/disable | client target | yes | Bodyless |
| `disableProvider` | global | admin:providers/write | config | no | Bodyless |
| `enableAdminClient` | global | admin:clients/enable | client target | yes | Bodyless |
| `issueAdminKey` | global | admin:keys/issue | config | yes | Expiry form and one-time credential |
| `rotateAdminKey` | global | admin:keys/rotate | config and key | yes | Overlap form and one-time credential |
| `revokeAdminKey` | global | admin:keys/revoke | config and key | yes | Confirmed revocation |
| `issueCaller` | caller-target | admin:callers/issue | config | no | Form |
| `labelTrainingOutcome` | global | content:training/label | capture identity | no | Private outcome form |
| `promoteConfigGroupShadow` | global | admin:shadow/write; admin:config/write (always); admin:config/force (body.force) | config | no | Fixed body |
| `purgeExpiredContentCaptures` | global | content:capture/purge | selection hash | yes | Reviewed set of expired captures |
| `putConfigGroup` | global | admin:config/write | config | no | Form |
| `putProject` | global | admin:projects/write; admin:budgets/write (body.budget) | config | conditional | Form |
| `putProvider` | global | admin:providers/write | config | no | Host credential reference form |
| `putProjectEnvironmentMembership` | project-environment | admin:memberships/write | config | no | Form |
| `putProjectMembership` | project | admin:memberships/write | config | no | Form |
| `putRetentionPolicy` | global | admin:retention/write; admin:retention/force (body.force) | config | conditional | Form |
| `removeConfigGroupTarget` | global | admin:config/write; admin:config/force (body.force) | config | no | Bodyless |
| `replaceConfigGroupTargets` | global | admin:config/write; admin:config/force (body.force) | config | no | Form |
| `registerAdminClientCredential` | global | admin:clients/register | client target | yes | Operator form matched to trusted credential inventory |
| `replacePolicyRoleMembership` | global | admin:policy/write and security-admin membership | policy | yes | Trusted form |
| `replacePolicyRule` | global | admin:policy/write and security-admin membership | policy | yes | Trusted form |
| `replacePolicySet` | global | admin:policy/write and security-admin membership | policy | yes | Trusted form |
| `revokeAdminClientCredential` | global | admin:clients/revoke | client target | yes | Operator selects an active binding |
| `revokeCaller` | caller-target | admin:callers/revoke | config | yes | Bodyless |
| `rollbackConfigGroup` | global | admin:config/activate | config | yes | Form |
| `rollbackConfigSet` | global | admin:config/activate | config | yes | Form |
| `rollbackPolicySet` | global | admin:policy/rollback and security-admin membership | policy | yes | Confirmed dispatch |
| `rotateCaller` | caller-target | admin:callers/rotate | config | yes | One-time browser credential delivery |
| `saveAdminSecurityPostureReport` | handler | admin:security_reports/write | none | no | Confirmed operator-entered summary |
| `startConfigGroupShadow` | global | admin:shadow/write | config | no | Form |
| `startControlPlaneBackup` | global | admin:backup/write | none | no | Bodyless asynchronous start |
| `stopConfigGroupShadow` | global | admin:shadow/write | config | no | Fixed body |
| `updateAdminClient` | global | admin:clients/update | client target | yes | Operator name form |
| `updateCaller` | caller-target | admin:callers/update | config | no | Form |
| `updateCallerQuota` | caller-target | admin:quotas/write | config | no | Form |
| `validateConfigGroupTargets` | global | admin:config/write | none | no | Confirmed validation form |
| `validateProvider` | global | admin:providers/write | none | no | Confirmed validation form |

## Implemented surface

Forms take reviewed request fields from the registry prototype. Target additions and replacements accept live catalog references. Bulk changes offer catalog-backed add/remove choices. Shadow starts accept a catalog candidate, a positive sampling fraction up to one, and a request cap of 1–100,000. These forms require global catalog read in addition to the write grant. Initial group targets also require catalog read. Group edit prefill requires config read. The issuer form needs config read for its allow list, and quota edits need quota read. Rollback forms also require global config read and offer the newest 200 validated set IDs from the current runtime scope. Scoped membership operations resolve the configured project or environment on open, submission and approval.

Target removal accepts a provider and model reference with individually validated path segments. Approval review rebuilds the exact path before dispatch. Fixed-body proposals use path identifiers and a server-generated empty object. Promotion requires both shadow write and config write. Target changes and promotion use normal eligibility checks with force disabled. Activation and rollback keep their typed phrases. Revision-guarded writes dispatch to the canonical mount with the proposal revision. Group rollback and shadow start/stop compare it inside the transaction. Promotion passes it into the group writer and commits the shadow status with the new target list.

Project forms edit an existing project’s name, description, status, budget ceilings and alert thresholds, or an existing environment’s name, description and status. They require the global project write grant and the project read grants (projects and budgets). The console session must match the project or be global. Budget fields also require budget write. A proposal that carries a budget or a non-active project or environment requires typed confirmation.

Retention forms edit global settings and individual settings of existing retention classes. Config read grants access to the stored declarations. The router merges edits against the reviewed revision and derives the force flag with the canonical deletion-risk check. An increase in deletion authority requires retention force and typed confirmation. Both handlers preserve unrelated YAML declarations.

Client lifecycle proposals require security-admin membership and explicit global grants for `admin:policy/write`, `admin:clients/get` and the operation action. Create reviews an absent client ID. Update, disable, enable, delete and credential registration or revocation bind the approval to the stored client and its active credential bindings. The client store compares that state inside the lifecycle transaction. Last-use and warning timestamps can advance independently. Revocation uses the stored public credential ID as one escaped URL segment.

Create requires the operator to enter the reviewed client ID and name. Update accepts the name through an operator form. The model supplies resource identifiers and receives form status. Confirmation returns a bounded status receipt. All seven operations require the displayed phrase. Disable, delete and revoke retain the canonical target-permission coverage and last-policy-administrator checks. Disable revokes the client’s credentials. Enable permits replacement registration. Registration resolves the operator-entered public descriptor against trusted inventory. Credential material never enters the proposal.

Backup confirmation starts one asynchronous job and returns its operation ID and acceptance status. An identical confirmation returns the stored receipt. The operation-status and backup-download endpoints each enforce their own read grant.

The assistant exposes `validatePolicySet` and `simulatePolicySet` as scoped reads. Both invoke the mounted policy preview POSTs with global `admin:policy/read` under the current console identity.

Audit deletion takes an event ID and checks the signed-in credential domain. Only the oldest retained usage event at the stored checkpoint is eligible. Confirmation binds the reviewed row hash, advances the checkpoint through the canonical handler and returns only HTTP status.

Capture maintenance binds a selection of 1–128 rows to the typed confirmation. The audited deletion transaction checks ownership and retention metadata again. A changed selection returns HTTP 412. Retries replay the recorded outcome.

The assistant dispatches confirmed suspend and resume proposals to `POST /admin/v1/containment`. Both require the global containment grant and the same grant in the caller’s stored domain. The operator types `SUSPEND <id>` or `RESUME <id>`. Resuming a suspension whose source is anything other than `containment` also requires issue, rotate and revoke in the caller’s domain. Preparation and review check those grants, and the canonical handler checks the source and grants inside its write transaction. The separate reports Security Console endpoint continues to reject resume with HTTP 400.
