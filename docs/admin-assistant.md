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

The mounted registry contains 126 operations, including 65 GETs. The assistant has reviewed row projections for 51 GETs. Tool discovery and dispatch both check the authenticated console identity, the operation grant and any required additional grants. Scoped report handlers apply the console project and environment. Each tool accepts only its declared identifiers and report parameters and returns allowlisted scalar columns in a `rows` array. Projections cap results at 100 rows and 16 KiB and mark projection truncation with `truncated`. Provider key fields describe presence and source category only. Aggregate report results include their actual period, enforced scope, and the handler’s pagination.has_more flag. Caller quota rows identify the policy as declared on installations where the quota handler returns only configuration. When the handler supplies a resolved policy, each effective limit carries its own dimension, numeric value, source and scope.

The remaining 14 GETs use trusted console or operator workflows. They cover operation status (`getAdminOperation`), backup and raw configuration (`getControlPlaneBackup`, `getConfigSet`, `diffConfig`), report downloads (`exportCFOReportCSV`, `exportCFOReportMarkdown`, `exportAdminReportMarkdown`), request evidence (`getAdminReportRequestEvidence`), security and audit exports (`exportAdminSecurityCSV`, `exportAdminSecurityIncidentJSON`, `exportAdminSecurityIncidentMarkdown`, `exportAdminAudit`), and administrative keys (`listAdminKeys`, `getAdminKey`). The registry inventory test requires an explicit classification for every GET.

A turn can perform one read and one follow-up completion within its original timeout and output-token allowance. Chart rendering is available for `requestedModels`, `providerModelMix`, `latencyThroughput` and `errorsFallbacks`.

A successful aggregate read returns a turn-local `toolCallId`. In its follow-up completion the model can send a `render_chart` encoding referencing that result. The router rechecks the source grant, validates the encoding against the projected columns and emits the structured chart as an AG-UI `CUSTOM` event. Chart values come from the filtered report result. The renderer accepts bar, grouped bar, stacked bar, line, area, pie, donut, scatter, heatmap and table encodings. This transport does not install a browser renderer.
