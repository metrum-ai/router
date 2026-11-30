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

Set `server.admin_reports.assistant.allow_console_writes: true` to enable confirmed changes in a database-backed console. The default is false. Restart the router after first enabling this setting so it mounts the confirmation routes. To disable writes, set it to false and activate the configuration. On reload the running router rejects new proposals and pending confirmations, even for operators who retain the write grant. Plan for a restart when enabling writes again. This is the only control-plane write path for browser sessions. A signed-in Basic or OIDC operator needs assistant use and the target operation grant. The assistant prepares caller edits (model groups, rates and descriptive labels), quota changes or revocations. Review the exact method, resource, body and revision before confirming. For revocation, type the displayed phrase exactly.

The router saves the reviewed operation, canonical body, target domain, revision and idempotency key in the usage database. With a deployment migration job, run `metrum-ai-router-migrate --scope assistant-approvals --action apply --config <bootstrap.yaml>` before enabling console writes. The auto-safe usage migration policy provisions the optional table when console writes are enabled.

The same signed-in subject, identity source and domain can review and confirm the exact operation on another device for five minutes. Reload restores proposal cards and their server-recorded state. Canceling a pending proposal withdraws it across devices. The router rechecks current grants before showing the operation and before dispatch. Proposals remain visible for seven days after expiry. An hourly cleanup removes older records independently of administrative audit retention. Confirmation requires same-origin CSRF validation and dispatches through the mounted admin v1 chain with the operation's authorization, concurrency, rate controls, idempotency and audit. Audit identifies the console principal and session subject. A stale revision requires a new proposal. Machine clients continue to use their normal authenticated admin API.

Console input forms use schema version 1 of the independent `assistant-inputs` migration. An authenticated browser retrieves its forms at `GET /admin/api/assistant/forms`. Submitting or cancelling uses a fresh same-origin CSRF token. Submission stores a proposal bound to the configuration revision at form creation. A separate browser confirmation applies it through the mounted admin operation. The owner, issuer, login mechanism, domain and runtime scope must match on restore. Forms expire after at most five minutes.

Provider credentials use an environment variable or secret reference provisioned on the router host. Secret controls are private browser inputs. Durable forms accept references only and never send secret values to the model.

### External AG-UI service

The embedded Go backend is the default. To delegate assistant turns to an operator-managed service, set the following fields under `server.admin_reports.assistant` and provide the signing secret in the router environment.

```yaml
enabled: true
backend:
  mode: external_service
  external_service:
    url: https://assistant.example.org/run
    signing_key_env: ROUTER_AGUI_SIGNING_KEY
    timeout: 30s
```

Use a dedicated, randomly generated secret of at least 32 bytes. The service must validate the HS256 bearer assertion against that key. Verify the issuer `router-assistant`, audience equal to the full endpoint URL, scope `ag-ui:run`, thread ID in the subject, run ID in the token ID, expiry, and SHA-256 of the exact request body in `body_sha256`. Reject reused run IDs until expiry. The router signs each round separately and refuses redirects. Rotate the shared key on both sides together.

The router authenticates the console session and sends filtered conversation messages and the tools available for the current round. The service returns AG-UI events over SSE. The router validates the complete round before reading a report or publishing a chart. Scoped report results are sent to the service for continuation. The router retains its daily admission reservation for external turns because the service supplies no trusted token count. Discovery identifies the selected backend. Set `backend.mode: disabled` to turn off assistant routes.

### Operator-installed Pi

Set `server.admin_reports.assistant.backend.mode` to `external_process` and set `backend.external_process.executable` to an absolute path to the operator-installed Pi 1.6.0 CLI. The external process uses the configured assistant provider and model from the operator's Pi model manifest. Its Node runtime and Pi installation are managed by the operator.

Set `agent_dir` and `session_dir` under `external_process` to select explicit directories, or allow-list `PI_CODING_AGENT_DIR` and `PI_CODING_AGENT_SESSION_DIR` in `pass_env`. Typed paths take precedence. Each run gets a private working directory and session. The process receives a private home, temporary directory and the explicitly allowed environment. Shell, built-in tools, ambient extensions, MCP, prompt templates and ambient skills are disabled. The router registers its scoped report tools over a private socket. Explicit `skill_dirs` can select operator-managed skills.

Authenticated discovery returns HTTP 202 with `Retry-After` while the startup probe checks the CLI and registered tools. A successful probe reports `external-rpc` and `ready`. A failed probe returns a bounded diagnostic. The probe sends no prompt to the model. Switching back to the embedded backend requires removing the external process settings.
