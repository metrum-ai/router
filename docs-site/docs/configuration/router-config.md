---
title: Router Configuration
doc_type: reference
---

# Router Configuration

The router is configured with YAML plus environment-loaded secrets. Keep provider credentials in the deployment environment, a secret manager, or a protected runtime `env.json`; the shipped `env.example.json` is only a shape template.

`config.example.yaml` is the shipped reference config and the source of truth for example field values. The examples in this section are partial subsets unless a code block is explicitly titled `config.example.yaml`.

Model group names are deployment-defined. Names such as `default`, `fast`, `small`, `medium`, `high`, `big-coder`, or `vision` may appear in reference examples because a sample or hosted deployment uses them; the product does not require those names.

For admin authentication, admin authorization, and PII filtering, see the canonical Security And Governance pages: [Admin Authentication](./admin-authentication), [Admin Authorization](./admin-authorization), and [PII Filtering](./pii-filtering).

## Project budget alerts

Set `projects[].budget.alert_thresholds` to a list of distinct integer percentages from 1 through 100. The default is an empty list. Omitting the field or setting it to `[]` disables threshold alerts. Configured spending ceilings still apply.

Each router process tracks completed spend against each positive daily or monthly USD ceiling. It logs a threshold event the first time spend reaches or exceeds each percentage in that UTC window. For example, this project alerts at $8 and $10 of daily spend and at $80 and $100 of monthly spend.

```yaml
projects:
  - id: search
    budget:
      daily_usd: 10
      monthly_usd: 100
      alert_thresholds: [80, 100]
```

## Lifetime token quota

Set `quota_defaults.lifetime_tokens` to a positive integer to cap each caller's cumulative token usage. The limit spans daily and monthly windows. Choose the scope that supplies the default:

| Scope | Lifetime token limit | Lifetime soft threshold (%) |
|---|---|---|
| All callers | `server.quota_defaults.lifetime_tokens` | `server.quota_defaults.key_soft_pct` |
| One project | `projects[].quota_defaults.lifetime_tokens` | `projects[].quota_defaults.key_soft_pct` |
| One environment in a project | `projects[].environments[].quota_defaults.lifetime_tokens` | `projects[].environments[].quota_defaults.key_soft_pct` |

Set `key_soft_pct` to 1–100 to choose the lifetime soft threshold. Omit it or set it to zero to inherit. The effective default is 90%. The separate `soft_pct` field controls daily and monthly thresholds.

A more specific positive lifetime limit overrides the inherited lifetime limit. Other dimensions, such as monthly requests, retain their own limits. For example, this fragment sets a lifetime default of five million tokens per caller in the staging environment of the search project.

```yaml
projects:
  - id: search
    environments:
      - id: staging
        quota_defaults:
          lifetime_tokens: 5000000
          key_soft_pct: 85
```

To add a global default to an existing deployment, see the [quota migration command](../reference/routerctl-quota-migration).

## Request trace correlation

Router chains accept W3C `traceparent` only from a trusted immediate parent.
Configure the parent network under `server.trace.trusted_parent_cidrs`, or set
`trust_traceparent: true` on a caller whose token authenticates a child router.
Both inbound trust options default to off. A malformed, duplicate, or untrusted
header starts a new trace. Each router creates its own span and request ID, then
propagates `traceparent` and `X-Request-Id` to upstream providers by default.
Set `providers.<name>.propagate_trace: false` to disable both outbound headers
for that provider. Usage rows link per-hop request IDs through scalar trace,
span, and parent-span IDs; raw headers, caller tokens, and prompts are not
stored. Inbound `tracestate` is deliberately dropped and never forwarded.

```yaml
server:
  trace:
    trusted_parent_cidrs:
      - 10.20.0.0/16
callers:
  - token_env: CHILD_ROUTER_TOKEN
    trust_traceparent: true
```

Disable outbound correlation headers only for a provider that must not receive
them:

```yaml
providers:
  external_provider:
    propagate_trace: false
```

Use CIDRs only for networks whose routers you operate. Trusting a proxy or
ingress CIDR trusts every client whose traffic arrives through that network;
configure the CIDR for the immediate trusted router only. The caller option is
bound to the authenticated caller entry. Either option trusts an inbound trace
ID and should be limited to router-to-router paths.

## File Layout

The top-level config shape is:

- `admin`: the admin control-plane listener (`/admin/v1`), enabled by default at `127.0.0.1:8081`, its TLS and client-certificate material, hardening limits, and `/metrics` placement. See [Admin Listener](./admin-listener). The v4 `legacy_routes_on_serving_port` and `legacy_sunset` keys were removed in v5.0.0.
- `server`: listener, default model group, cache, logging, usage persistence, decision telemetry, upstream timeouts, diagnostics, traffic shaping, admin auth, content capture, retention, and admin reports.
- `state_path`: local router state path.
- `providers`: upstream provider skins, credentials, model catalog metadata, capability metadata, pricing metadata, and shared provider traffic shaping.
- `models`: deployment-defined caller-facing model groups and target selection strategy.
- `users`: explicit user or service-account records.
- `projects`: explicit project records.
- `project_memberships`: user-to-project role/status bindings.
- `callers`: bearer-token subjects, owner/project binding, allowed model groups, metrics/content roles, rate limits, quotas, and caller traffic shaping.

## Module References

Use these pages as the canonical homes for each configuration area:

| Topic | Canonical page |
| --- | --- |
| Provider skins, model catalog metadata, modalities, tools, pricing fields | [Provider Catalog](./provider-catalog) |
| Shared provider/model/target capacity controls | [Provider Traffic Shaping](./provider-traffic-shaping) |
| Model groups and weighted routing | [Model Groups](./model-groups) |
| Caller tokens, users, projects, memberships, allow lists, `/v1/models` visibility | [Caller Tokens](./caller-tokens) |
| Caller burst smoothing and bounded queueing | [Caller Traffic Shaping](./caller-traffic-shaping) |
| Cache, usage DB, decision telemetry, diagnostics, content capture, retention | [Cache And Usage Store](./cache-usage-store) |
| Admin control-plane listener, admin TLS and mTLS, hardening, legacy-route flag, `/metrics` placement | [Admin Listener](./admin-listener) |
| Model-group quality contracts | [Model Group Contracts](./model-group-contracts) |
| Reasoning eligibility | [Reasoning Routing](./reasoning-routing) |
| Dynamic-score routing | [Dynamic Score Routing](./dynamic-score-routing) |
| TypeScript routing migration | [TypeScript Routing Migration](./routing-typescript) |
| External policy services | [External Routing Policy](./external-routing-policy) |
| Parent/child policy inheritance, shared org budgets, bounded cache and failure behavior | [Hierarchy Governance](../operations/hierarchy-governance) |
| Self-hosted OpenAI-compatible upstreams | [Self-Hosted Upstreams](./self-hosted-upstreams) |
| Image/VLM routing | [Image Analysis And VLM Routing](./image-analysis-vlm) |

## Operational Notes

Change config with structured YAML tooling, validate the result, run the relevant smoke tests, and keep deployment-facing guidance current when behavior changes. For a strategy-by-strategy ownership guide that ties caller access, group-local routing, validation, policy services, and rollback evidence together, see [Customer-Controlled Routing](../routing/customer-controlled-routing).

An active model-group target may set an optional bounded `region` scalar, for
example `region: deployment-region-a`. The router records the region of the
target that actually served the request after fallback. The value is
operator-declared metadata, not a legal or provider-behavior guarantee; validate
it through the deployment's provider and infrastructure controls. Adding this
field requires the current usage-schema migration before serving. Roll back the
config by removing the field; package rollback across the additive diagnostics
migration follows the restore-required migration contract.

For managed configuration sources, keep exactly one validated active revision
per runtime scope. Do not let a deployment select arbitrarily between competing
active revisions: the loader samples at most two matching records and refuses
to serve when more than one is present. Correct the configuration state or roll
back to the reviewed revision before serving traffic.

## Managed Catalog Capability Foundation

The current managed-configuration foundation is an operator-installed,
read-only relational projection; it is not enabled by normal router startup,
and YAML remains the runtime configuration source today. When a deployment
uses that projection for a provider catalog, each catalog model has one
capability record plus normalized rows for validated tools, modalities,
request-shape limits, inbound dialects, unsupported features, and explicit
bridges. The loader rejects a model with no capability record rather than
silently dropping its tool, image, bridge, output-cap, or output-token
semantics.

Catalog capability metadata is inherited by targets that use `model_ref`.
Target-specific capability overrides and traffic-shaping overrides are not yet
part of the managed projection; keep them in the reviewed YAML bootstrap
configuration until the managed activation workflow supports typed overrides.
This boundary keeps client-facing model eligibility deterministic while the
control plane evolves.

## OpenAI Endpoint Compatibility

`server.openai_compatibility.tolerate_responses_body_on_chat_endpoint` is disabled by default. Leave it disabled for deployments where clients use the normal API paths: Chat Completions bodies on `/v1/chat/completions` and Responses bodies on `/v1/responses`.

Enable it only after validating a client adapter that posts a Responses-shaped body to `/v1/chat/completions`. The router detects the request shape from JSON fields, not from client names, and accepts only the documented subset in [API Compatibility](../reference/api-compatibility#mixed-openai-endpoint-compatibility). Roll back by setting the flag back to `false` and restarting or redeploying the router; ordinary Chat Completions requests are unaffected by the disabled mode.

## Streaming translator

`server.streaming.max_sse_line_bytes` bounds each upstream SSE line before copying it into the event buffer. It defaults to 8388608 (8 MiB); zero selects that default. Explicit values must be between 65536 (64 KiB) and 33554432 (32 MiB), inclusive. The total response ceiling in `server.upstream.max_response_bytes` still applies independently.

`server.streaming.max_inflight_line_bytes` caps allocated SSE line-buffer capacity across concurrent streams in one router process. It defaults to 67108864 (64 MiB); zero selects that default. Explicit values must be between 65536 (64 KiB) and 1073741824 (1 GiB), inclusive. When a line cannot reserve more capacity, the stream fails with `upstream_stream_buffer_limit`; pre-commit failures can fall back. Prometheus exposes current reserved bytes, the configured limit and rejected reservations as `metrum_ai_router_sse_line_buffer_bytes`, `metrum_ai_router_sse_line_buffer_limit_bytes` and `metrum_ai_router_sse_line_buffer_rejections_total`.

`server.streaming.translator` accepts `incremental` (default) or `synthesized`.
Incremental mode uses native same-dialect Chat, Responses, and Anthropic streams.
Responses emits each recognized event immediately and transforms protocol IDs
using `server.identifiers`; it retains terminal usage but no response text.
Unknown Responses events are dropped and counted in `stream_unknown_events`.
Cross-dialect streams continue to use unary upstream calls and `writeIRStream`.
Synthesized mode forces this unary/encoded behavior for all streaming requests.

Request logs expose scalar `stream_mode`: `native_same_dialect` or `synthesized`.
`native_bridge` is reserved for future incremental bridges; none are added here.
The first flushed caller frame commits the response. After a partial write or
flush failure, fallback is also forbidden because bytes may have reached the
caller. Cancellation closes the attempt's upstream request. Truncation never
fabricates a successful `response.completed` event.

## Response model identity

`server.responses.model_identity` controls the protocol `model` field that
callers see. It accepts `upstream` (default) or `requested_group`. Any other
value fails config load.

```yaml title="config.example.yaml"
server:
  responses:
    model_identity: upstream
```

- `upstream` keeps the existing behavior: responses report the model of the
  upstream target that served the request, so the value can change between
  requests to one weighted group or after fallback.
- `requested_group` reports the router model group the caller requested on
  every caller-facing `model` field. That covers Chat Completions, Responses and
  Anthropic Messages; unary JSON, synthesized SSE, native same-dialect SSE and
  every dialect bridge stream; fallback; and response-cache hits. Upstream
  failure errors are redacted as described in
  [Errors](../reference/errors#requested-group-error-redaction).

```yaml
server:
  responses:
    model_identity: requested_group
```

Only the protocol `model` field (and the caller-facing error target list)
changes. Model names inside assistant text, tool arguments or reasoning are not
rewritten. Operators keep the upstream identity in both modes:
`request_usage.target_provider` / `target_model`, `request_attempts.provider` /
`model`, request logs, admin reports and Prometheus labels. Cache keys stay
target-specific. The setting is read at startup, so restart the router after
changing it. The local `make local-router` instance sets `requested_group`.

### TLS key exchange policy

Each of `server.tls.post_quantum`, `admin.tls.post_quantum` and
`server.upstream.tls.post_quantum` accepts `preferred` (default) or
`required`. See [Post-quantum TLS](tls.md#post-quantum-tls) for compatibility,
metrics and restart behavior.

`server.outbound.tls.post_quantum` sets the same policy for identity, policy,
detector, MCP, webhook, provider usage, parent router, certificate authority and
DNS connections. `server.outbound.tls.overrides` changes it for one destination
type. See [Other outbound connections](tls.md#other-outbound-connections).
