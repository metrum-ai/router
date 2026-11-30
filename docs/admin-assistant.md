<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Console assistant HTTP runtime

The serving listener can provide text turns over the AG-UI event stream. Enable browser reports and configure a dedicated chat-completions provider under `server.admin_reports.assistant`. The runtime is disabled by default. The Go binary makes the provider request directly.

```yaml
assistant:
  enabled: true
  provider: openai
  model: gpt-6-luna
  base_url: https://api.openai.com/v1
  api_key_env: ROUTER_ASSISTANT_API_KEY
  max_tokens: 2048
  requests_per_minute: 12
  daily_token_budget: 500000
  timeout: 50s
```

The configured environment variable supplies the credential. OpenRouter is also supported. Use HTTPS for remote endpoints or HTTP on loopback. Rate and token budgets are shared across assistant requests in one router process. The router reserves input bytes plus the configured output allowance before each turn, and reconciles the reservation when the provider returns usage. A restart clears the in-memory counters.

Enable admin authorization and grant the authenticated Basic or OIDC console subject `admin:assistant` / `use` in its domain. Under the configured console root, GET `api/assistant/info` discovers the runtime. GET `api/assistant/csrf` obtains the same-origin token and cookie. POST `api/assistant/agent/default/run` accepts JSON with threadId, runId and user/assistant text messages. Supply the Origin and X-CSRF-Token headers and the cookie. The stream terminates with RUN_FINISHED or a classified RUN_ERROR. Each request supplies its conversation history.

With an available usage database and the additional `admin:reports` / `read` grant, the router offers four aggregate reads: `requestedModels`, `providerModelMix`, `latencyThroughput` and `errorsFallbacks`. They take an empty argument object, use the configured default report window, and return up to 25 rows. The router checks grants again on dispatch and applies the authenticated project and environment in the report handler. A turn can perform one read and one follow-up completion within its original timeout and output-token allowance. The follow-up reservation covers repeated input and the bounded report result.

A successful aggregate read returns a turn-local `toolCallId`. In its follow-up completion the model can send a `render_chart` encoding referencing that result. The router rechecks the source grant, validates the encoding against the projected columns and emits the structured chart as an AG-UI `CUSTOM` event. Chart values come from the filtered report result. The renderer accepts bar, grouped bar, stacked bar, line, area, pie, donut, scatter, heatmap and table encodings. This transport does not install a browser renderer.

## Confirmed caller changes

Set `server.admin_reports.assistant.allow_console_writes: true` to enable confirmed changes in a database-backed console. The default is false. This is the only control-plane write path for browser sessions. A signed-in Basic or OIDC operator needs assistant use and the target operation grant. The assistant prepares caller edits (model groups, rates and descriptive labels), quota changes or revocations. Review the exact method, resource, body and revision before confirming. For rotation or revocation, type the displayed phrase exactly.

The router saves the reviewed operation, canonical body, target domain, revision and idempotency key in the usage database. With a deployment migration job, run `metrum-ai-router-migrate --scope assistant-approvals --action apply --config <bootstrap.yaml>` before enabling console writes. The auto-safe usage migration policy provisions the optional table when console writes are enabled.

The same signed-in subject, identity source and domain can review and confirm the exact operation on another device for five minutes. Reload restores proposal cards and their server-recorded state. Canceling a pending proposal withdraws it across devices. The router rechecks current grants before showing the operation and before dispatch. Proposals remain visible for seven days after expiry. An hourly cleanup removes older records independently of administrative audit retention. Confirmation requires same-origin CSRF validation and dispatches through the mounted admin v1 chain with the operation's authorization, concurrency, rate controls, idempotency and audit. Audit identifies the console principal and session subject. A stale revision requires a new proposal. Machine clients continue to use their normal authenticated admin API.

Console input forms use schema version 2 of the independent `assistant-inputs` migration. An authenticated browser retrieves its forms at `GET /admin/api/assistant/forms`. Submitting or cancelling uses a fresh same-origin CSRF token. Submission stores a proposal bound to the configuration revision at form creation. A separate browser confirmation applies it through the mounted admin operation. The owner, issuer, login mechanism, domain and runtime scope must match on restore. Forms expire after at most five minutes.

In the conversation, the form shows the current values and identifies suggestions separately. Choose **Review change** to prepare a proposal or **Cancel form** to end the request. If a field fails validation, the form focuses the first invalid field. Reopening the console with the same identity restores the form and its current state.

To issue a caller, specify its project and environment, then fill in the owner and allowed model groups. Issuance requires the target caller issue grant and permission to read the model group catalog. After confirmation, save the token from the one-time notice in your credential store before dismissing it. Reloading the console or retrying the confirmation cannot recover it. If delivery was interrupted, check the caller before requesting rotation. Rotation requires the caller rotate grant in the target domain. Confirming rotation invalidates the previous credential and shows its replacement once in the confirming browser.

To configure a provider, ask for its provider ID and open the form. Enter the base URL, dialect and name of the environment variable that holds its credential. For an existing provider, you can change just the variable name. Review the destination and variable name before confirming. This operation requires global provider write access. Global provider read access enables prefilling the URL and dialect.

To change an environment membership, specify the project and environment. Review the user ID, role and optional status, then confirm the change. Removal requires typing the displayed confirmation phrase. Both actions require membership write access for that environment.

To edit a project, specify the project ID and the fields to change. The form supports the project name, description, status, budget limits and alert thresholds, and fields on existing environments. It requires project and budget read access as well as the grants for the change. Changes involving a budget or a non-active status require typed confirmation.

To edit retention, select the policy fields or existing data class to change. The form uses configuration read access to prefill the declaration. A change that permits more deletion requires the retention force grant and typed confirmation. Unedited declarations keep their configured values and inheritance.

To validate a provider declaration or a group's target selection, open the validation form, review the input and choose **Run validation**. Provider validation uses the provider write grant. Target validation uses configuration write access and catalog read access. The console reports whether the mounted validator accepted the input. A configuration revision change makes the request stale and requires a new review.

Use the group form to select catalog targets, change a shadow run's bounds, or select a previously validated configuration set for rollback. The operator reviews the exact target changes before confirmation. Configuration activation, shadow stop and promotion use a proposal with server-supplied defaults. Promotion uses the standard validation and grants for the mounted operation.

For caller containment, review the caller and action and type the displayed suspension or release phrase. Releasing an administrative suspension also requires the caller write grants in the caller's domain. A confirmed control-plane backup starts an asynchronous operation. Keep the returned operation ID to check its status.

Policy simulation and validation return a scoped verdict and policy revision, including when console writes are disabled. To change a policy, the signed-in operator must have the exact policy grant and security administrator authority. The confirmation uses the policy revision. Audit deletion and capture removal require review of the credential domain or capture selection and typed confirmation.
