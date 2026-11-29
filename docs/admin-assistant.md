<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Admin assistant

The assistant lets an authenticated console operator ask questions about usage and request charts. It is disabled by default. Enable reports, configure a Basic or OIDC console identity, and add a Casbin grant for `admin:assistant` with action `use`. Reading usage requires `admin:reports` with action `read` in the appropriate domain.

```yaml
server:
  admin_reports:
    enabled: true
    assistant:
      enabled: true
      provider: openai
      model: gpt-6-luna
      api_key_env: OPENAI_API_KEY
      max_rounds: 12
      max_tool_calls: 24
      max_tokens: 2048
      requests_per_minute: 12
      daily_token_budget: 500000
      timeout: 50s
```

The assistant uses Pi SDK 1.6.0 for model turns and tool execution. Untagged source builds use system Node and a prepared development agent directory as described in [assistant packaging](../agent/PACKAGING.md). Linux x64 release packages include Node 24.22.3. The assistant uses the bootstrap configuration file’s directory by default. Set `server.data_dir` to a service-owned writable directory on an executable filesystem to select a different base. Relative values resolve beside the bootstrap file. Each turn creates a private directory under `<instance-base>/agent` for its socket, session, home and work files. The default `server.admin_reports.assistant.runtime: auto` uses embedded Node on Linux x64 and looks for system Node elsewhere. Set `system` to select Node 24 on the service PATH explicitly, or `embedded` to require the packaged runtime. An integrity failure stops the turn. Each run starts with isolated Pi directories and a router-owned working directory. The child receives a short-lived credential for the local model relay. The router authenticates provider requests.

For OpenRouter, set `provider: openrouter`, `api_key_env: OPENROUTER_API_KEY`, and a model ID supported by your OpenRouter account. The default OpenRouter base URL is `https://openrouter.ai/api/v1`. Supply credentials through the router process environment. An unavailable key disables the assistant.

Open `/admin/` to chat. If the deployment sets a custom console prefix, open that root with a trailing slash. When the assistant is disabled or the user lacks the assistant grant, the console opens the reports overview. Each inline report links to its full page.

Ask “Chart requests by hour for the last 24 hours.” The router validates the tool parameters and obtains the series from the same scoped usage report as the console. Only server-generated series are passed to the chart renderer. Conversation history stays in the browser for the current view. The configured model receives conversation text and authorized tool results.

Each run permits up to 12 model rounds and 24 tool calls. Operators can lower either bound. The router reserves up to one quarter of the completion token allowance (at most 512 tokens) for one final answer with tools disabled. When a bound is reached, the answer identifies the limit and uses the results gathered so far.

Request and token counters apply per router process. The minute counter uses UTC minute boundaries. The token counter resets at UTC midnight and on process restart. A turn that exceeds an admission limit receives HTTP 429.

The OpenAI Chat adapter sets `reasoning_effort: none` when using function tools with `gpt-6-luna`. On failure, the console shows a reason such as provider rejection, timeout or rate limit. Look for `assistant_run_failed` in the router log. Its fields include the failure class, upstream HTTP status when available, and recognized provider error codes or parameter names. Prompt text, model output and provider error messages are excluded.

The assistant can also create a custom report layout. The router validates the entire layout before the browser opens its sandbox. The frame accepts a small set of layout elements and predefined labels. Its data comes from session-authorized reads for metric series, summaries, requests, request details and security events. Each read checks the operation permission and domain, uses CSRF protection and records an audit event. The opaque frame blocks network connections and form submissions. Full report links open in the console outside the frame.

## Confirmed caller changes

Set `server.admin_reports.assistant.allow_console_writes: true` to enable confirmed changes in a database-backed console. The default is false. This is the only control-plane write path for browser sessions. A signed-in Basic or OIDC operator needs assistant use and the target operation grant. The assistant prepares caller edits (model groups, rates and descriptive labels), quota changes or revocations. Review the exact method, resource, body and revision before confirming. For revocation, type the displayed phrase exactly.

The router saves the reviewed operation, canonical body, target domain, revision and idempotency key in the usage database. With a deployment migration job, run `metrum-ai-router-migrate --scope assistant-approvals --action apply --config <bootstrap.yaml>` before enabling console writes. The auto-safe usage migration policy provisions the optional table when console writes are enabled.

The same signed-in subject, identity source and domain can review and confirm the exact operation on another device for five minutes. Reload restores proposal cards and their server-recorded state. Canceling a pending proposal withdraws it across devices. The router rechecks current grants before showing the operation and before dispatch. Proposals remain visible for seven days after expiry. An hourly cleanup removes older records independently of administrative audit retention. Confirmation requires same-origin CSRF validation and dispatches through the mounted admin v1 chain with the operation's authorization, concurrency, rate controls, idempotency and audit. Audit identifies the console principal and session subject. A stale revision requires a new proposal. Machine clients continue to use their normal authenticated admin API.

Console input forms use schema version 1 of the independent `assistant-inputs` migration. An authenticated browser retrieves its forms at `GET /admin/api/assistant/forms`. Submitting or cancelling uses a fresh same-origin CSRF token. Submission stores a proposal bound to the configuration revision at form creation. A separate browser confirmation applies it through the mounted admin operation. The owner, issuer, login mechanism, domain and runtime scope must match on restore. Forms expire after at most five minutes.

The server vault is reserved for admin operations with a reviewed private credential consumer. Caller edit and quota forms accept no credential fields. A credential consumer requires a deployment-provisioned `ROUTER_ASSISTANT_INPUT_VAULT_KEY` containing 32 random bytes encoded as standard base64, shared among the trusted replicas that process confirmations and kept outside the database. Changing this key invalidates outstanding credential proposals. The database holds an authenticated encrypted envelope bound to the exact form and proposal. Only the matching private admin dispatch can redeem it while the approval is applying and unexpired. The public form and approval endpoints never return the credential.
