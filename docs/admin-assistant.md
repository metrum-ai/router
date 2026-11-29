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
      api: openai-responses
      reasoning_effort: medium
      model: gpt-6-luna
      api_key_env: OPENAI_API_KEY
      max_rounds: 12
      max_tool_calls: 24
      max_tokens: 16384
      requests_per_minute: 12
      daily_token_budget: 500000
      timeout: 50s
```

The default embedded backend uses Eino’s Go agent runner inside the router process. Both backends use the same scoped tool contract. The in-process agent receives an index of the six router-owned administration skills. Both Eino and external Pi can call `read_skill({})` for the names and descriptions, or `read_skill({"name":"…"})` for one indexed Markdown document. Skill reads count toward the turn’s tool-call limit. To reuse a configured provider, set the assistant’s provider and model alias and omit the assistant endpoint and credential reference. The router resolves both from the same provider. An explicitly configured assistant endpoint requires its own credential reference. To run Pi over RPC, configure the external process backend described below. Router releases ship without Node or Pi.

For OpenRouter, set `provider: openrouter`, `api_key_env: OPENROUTER_API_KEY`, and a model ID supported by your OpenRouter account. The default OpenRouter base URL is `https://openrouter.ai/api/v1`. Supply credentials through the router process environment. An unavailable key disables the assistant.

Open `/admin/` to chat. If the deployment sets a custom console prefix, open that root with a trailing slash. When the assistant is disabled or the user lacks the assistant grant, the console opens the reports overview. Each inline report links to its full page.

Ask “Chart requests by hour for the last 24 hours.” The router validates the tool parameters and obtains the series from the same scoped usage report as the console. Only server-generated series are passed to the chart renderer. Conversation history stays in the browser for the current view. The configured model receives conversation text and authorized tool results.

Each run permits up to 12 model rounds and 24 tool calls. Operators can lower either bound. The default completion allowance is 16,384 tokens across the run. An explicit positive `max_tokens` sets the run allowance. Tool-enabled requests leave one quarter of that allowance (rounded up, capped at 4,096 tokens) for a final answer with tools disabled. At the default, tools can use up to 12,288 output tokens. A smaller provider-request cap still applies. When a bound is reached, the answer identifies the limit and uses the results gathered so far.

Request and token counters apply per router process. The minute counter uses UTC minute boundaries. The token counter resets at UTC midnight and on process restart. A turn that exceeds an admission limit receives HTTP 429.

OpenAI defaults to `api: openai-responses`. The embedded backend uses the configured upstream reasoning effort. Supported levels are `low`, `medium` (default), and `high`. Reasoning tokens count toward the output limit and are included once in provider usage. Each request uses inline conversation and function results with `store: false`. Hosted tools, item references, and previous-response or conversation IDs are rejected. OpenRouter defaults to `api: openai-completions`. For a compatible endpoint, configure a dedicated credential environment variable. The built-in OpenAI and OpenRouter credential names are bound to their respective HTTPS origins. On failure, the console shows a reason such as provider rejection, timeout or rate limit. Look for `assistant_run_failed` in the router log. Its fields include the failure class, upstream HTTP status when available, and recognized provider error codes or parameter names. Prompt text, model output and provider error messages are excluded.

The assistant can also create a custom report layout. The router validates the entire layout before the browser opens its sandbox. The frame accepts a small set of layout elements and predefined labels. Its data comes from session-authorized reads for metric series, summaries, requests, request details and security events. Each read checks the operation permission and domain, uses CSRF protection and records an audit event. The opaque frame blocks network connections and form submissions. Full report links open in the console outside the frame.

The embedded provider checks cover live OpenAI Responses with function tools and reasoning, and an OpenRouter-compatible streaming fixture. Eino is pinned to v0.9.23. Changes to that dependency require a reviewed pull request.

### Verify a live Responses turn

For the embedded backend, run the following opt-in gate from the repository root. It bills the OpenAI API key for a synthetic tool call and continuation. The test reports the request count, tool call count and aggregate token usage.

```sh
ROUTER_TEST_LIVE_EMBEDDED_RESPONSES=1 \
  go test ./internal/router -run '^TestAssistantResponsesLiveEmbedded$' -count=1 -v
```

### External Pi process

Set `server.admin_reports.assistant.backend.mode` to `external_process` to launch an operator-installed Pi 1.6.0 executable over RPC. Restart the router after changing the backend settings so its startup probe verifies the new executable and resources. The assistant's `provider` and `model` select entries in the operator's Pi configuration. Configure the upstream URL and credentials there. The router still authorizes every offered tool, enforces admission limits and tracks usage reported by Pi. Direct requests bypass the Go provider relay, so the operator's provider owns the upstream token cap.

```yaml
server:
  admin_reports:
    assistant:
      enabled: true
      provider: openai
      model: gpt-6-luna
      api: openai-responses
      reasoning_effort: medium
      backend:
        mode: external_process
        external_process:
          executable: /opt/pi/bin/pi
          pass_env: [PI_CODING_AGENT_DIR, PATH]
          skill_dirs:
            - /etc/router/pi-skills/reporting
```

An explicit absolute `agent_dir` takes precedence over an allow-listed `PI_CODING_AGENT_DIR`. Otherwise the run gets a private agent directory. The same precedence applies to `session_dir` and `PI_CODING_AGENT_SESSION_DIR`; a configured session parent must exist and receives a private, temporary child directory for each run. The router never writes a provider manifest into the operator's agent directory. Pass a provider credential name explicitly only when the operator's provider needs it. An executable whose shebang uses `env node` may need an explicit `PATH` containing Node 24.

Each `skill_dirs` entry names one absolute directory containing a regular `SKILL.md`. The router indexes only the configured directories, in order. Each document needs YAML front matter with a unique lowercase, hyphen-separated skill name and a description. External Pi receives only this index in its system instructions. The router rejects symbolic links in the configured path and pins the selected file for the turn. Auto-discovery, filesystem tools, and MCP remain disabled. The router supplies its scoped RPC extension.

### External AG-UI service

Configure the HTTPS run endpoint and a dedicated shared signing key. The service owns its model configuration. Set the key in both processes to the same high-entropy value of at least 32 bytes. The router reads the key at the start of every browser turn. Coordinate key rotation with the service. The service timeout covers all requests and tool continuations in a turn. The shorter of this timeout and the assistant timeout applies.

```yaml
server:
  admin_reports:
    enabled: true
    assistant:
      enabled: true
      backend:
        mode: external_service
        external_service:
          url: https://assistant.example.org/ag-ui/run
          signing_key_env: AGUI_SERVICE_SIGNING_KEY
          timeout: 30s
```

The service receives an AG-UI run POST. Verify the HS256 bearer JWT with the dedicated key, then check issuer `router-assistant`, audience equal to the full configured URL, scope `ag-ui:run`, expiration, and `body_sha256` against the lowercase SHA-256 hex digest of the exact HTTP body. Require `sub == threadId` and `jti == runId`. Atomically reject reused run IDs until expiration. Each continuation gets a fresh assertion valid for at most one minute. The thread ID is random and private to the authorized browser request. The router sends fresh HTTP headers and rejects redirects. The assertion grants no access to router endpoints.

Respond with `text/event-stream`. Echo the supplied thread and run IDs in `RUN_STARTED` and `RUN_FINISHED`. Return text with AG-UI text start/content/end events. Request tools with sequential tool call start/args/end events using unique call IDs and JSON object arguments. The router validates each complete round, executes only tools offered for the current console session, and sends their projected results in the next POST. The service cannot submit tool results, render UI events directly, or call back later. Browser credentials and CSRF tokens stay in the router. Disconnecting the browser cancels outstanding service requests.

Discovery checks local credential availability. The run connects to the configured endpoint and verifies its TLS certificate. Since AG-UI does not require a token usage report, the router retains the conservative admission reservation for the turn.

### Embedded provider conformance evidence

On 2026-11-29 the opt-in embedded Anthropic Messages test passed against
`api.anthropic.com/v1/messages` with configured model `claude-sonnet-4-6`.
The synthetic tool ran once and the continuation returned its expected count.
Both requests returned HTTP 200. The relay reported 2,229 aggregate tokens
across the two requests. The test logs only the configured model, HTTP statuses,
aggregate token usage and pass status. To repeat with an authorized Anthropic
credential, set `ROUTER_TEST_LIVE_EMBEDDED_ANTHROPIC=1` and run
`go test ./internal/router -run '^TestAssistantAnthropicLiveEmbedded$' -count=1 -v`.

The [2026-10-23 Bedrock evidence](evidence/bedrock/2026-10-23/README.md)
contains two router-translated Messages stream captures used by
`TestBedrockArchivedMessagesPrefixes`. The embedded parser accepts the text
block in `messages-stream.txt` and the tool-use block in
`anthropic-tools-stream.json`. Each recording ends at the block stop. The
parser reports unexpected EOF for both. This offline check covers the
router-facing Messages framing only. Direct embedded Bedrock execution, AWS
wire framing and SigV4 remain unverified by this replay.

## Conversation data handling

The assistant resolves a console user's current thread from the authenticated subject and domain. Fetch it with `GET api/assistant/thread`. Purge the current conversation with `DELETE api/assistant/thread` using the same Origin, CSRF header, cookie and assistant grant as a run. The next lookup creates a fresh thread ID.

The storage policy permits conversation content only in dedicated conversation, transcript and agent-state tables in the usage database. Request and usage rows, logs, audit, metrics, usage exports and reports must exclude conversation content. A deletion audit may identify the subject, thread and action. A secret-bearing tool result must become a redacted marker before transcript or checkpoint storage. Trusted credential inputs and one-time secret deliveries must bypass both stores.

Whole-database backups can include conversation tables. Purging the current conversation removes its live database records. Existing backup copies follow the database operator's backup retention and disposal policy.


Under the console prefix, the client posts its issued thread ID to `api/assistant/agent/default/connect` to restore the conversation. During an active run the same connection follows saved progress across replicas. Stop uses a CSRF-protected POST to `api/assistant/agent/default/stop/{threadId}`. Clearing fences pending writes and cancels the run. The embedded backend retains bounded conversation history and uses the dedicated agent-state store for Eino checkpoints. External Pi uses its private session file with `--session`. Incompatible saved state requires starting a new conversation.

On reload, each saved form or proposal reference is resolved against the current subject and domain. Pending forms remain editable, submitted forms link to their reviewed proposal, and expired cards have no confirmation control. Starting a new conversation removes its references immediately. The independent write records continue under their existing retention and audit policies.

The default idle interval is 168 hours. Configure `server.admin_reports.assistant.idle_retention` with a positive duration. Opening the current thread or settling a turn refreshes its expiry. Lookup removes an expired thread immediately. Enabled routers sweep for idle threads at least once per minute in batches of up to 256. A non-dry-run usage retention job also performs a sweep. The browser transcript retains the 16 most recent turns. Each turn appends sanitized AG-UI events to a journal capped at 1 MiB. Tool arguments and raw tool responses are withheld. Reviewed result cards are stored separately within the same journal. Space is reserved for the final answer and terminal event. On reconnect the router reconstructs the messages and cards, and checks current access before restoring a visual.

## Confirmed caller changes

Set `server.admin_reports.assistant.allow_console_writes: true` to enable confirmed changes in a database-backed console. The default is false. This is the only control-plane write path for browser sessions. A signed-in Basic or OIDC operator needs assistant use and the target operation grant. The assistant prepares caller edits (model groups, rates and descriptive labels), quota changes or revocations. Review the exact method, resource, body and revision before confirming. For rotation or revocation, type the displayed phrase exactly.

To check a provider or a proposed target list, request validation. Review the form and select **Run validation**. Provider validation checks the submitted base URL, dialect, and optional credential environment variable name. Group validation checks a list of live catalog references. Each requires the corresponding admin write grant, and group validation also requires global catalog read. These checks leave the active configuration and revision unchanged. The assistant receives only the outcome.

To add a provider, provision its API key in the router service environment on each replica, directly or through a deployment secret. Restart or roll out the service after changing its environment. In the provider form, enter the environment variable name (for example, `PROVIDER_API_KEY`), the base URL and the dialect. The form requires global provider write permission. Global provider read also enables edit prefill. An edit can change the reference while retaining the model catalog, headers and routing settings. Review the proposed fields before confirming.

To issue a caller, specify the project and environment. The form collects the owner, allowed model groups and an optional key slug. It requires caller issuance in the target domain and global config read for group choices. Save the issued token from the confirming browser before dismissing it or leaving the page. If delivery is interrupted, check the caller before rotating its credential. To rotate an existing credential, specify its caller ID. Rotation requires the caller rotate grant in the target domain. Confirmation replaces the old credential and shows the new token once in the confirming browser.

The router saves the reviewed operation, canonical body, target domain, revision and idempotency key in the usage database. With a deployment migration job, run `metrum-ai-router-migrate --scope assistant-approvals --action apply --config <bootstrap.yaml>` before enabling console writes. The auto-safe usage migration policy provisions the optional table when console writes are enabled.

The same signed-in subject, identity source and domain can review and confirm the exact operation on another device for five minutes. Reload restores proposal cards and their server-recorded state. Canceling a pending proposal withdraws it across devices. The router rechecks current grants before showing the operation and before dispatch. Proposals remain visible for seven days after expiry. An hourly cleanup removes older records independently of administrative audit retention. Confirmation requires same-origin CSRF validation and dispatches through the mounted admin v1 chain with the operation's authorization, concurrency, rate controls, idempotency and audit. Audit identifies the console principal and session subject. A stale revision requires a new proposal. Machine clients continue to use their normal authenticated admin API.

Console input forms use schema version 2 of the independent `assistant-inputs` migration. An authenticated browser retrieves its forms at `GET /admin/api/assistant/forms`. Submitting or cancelling uses a fresh same-origin CSRF token. Submission stores a proposal bound to the configuration revision at form creation. A separate browser confirmation applies it through the mounted admin operation. The owner, issuer, login mechanism, domain and runtime scope must match on restore. Forms expire after at most five minutes.

Provider credentials use an environment variable or secret reference provisioned on the router host. Secret controls are private browser inputs. Durable forms accept references only and never send secret values to the model.

### Console governance grants

Set these policy lines under `server.admin_auth.authorization` for the authenticated console subject. This example uses a Basic-auth subject named `basic:operator`. For OIDC, substitute the subject bound to the operator's session.

```yaml
authorization:
  enabled: true
  policy:
    - "p, basic:operator, *, admin:assistant, use"
    - "p, basic:operator, *, admin:policy, read|write|activate|rollback"
    - "g, basic:operator, security-admin, *"
    - "p, basic:operator, *, admin:clients, list|get|review|create|update|enable|disable|delete|register|revoke"
    - "p, basic:operator, *, admin:keys, list|get|issue|rotate|revoke"
```

The policy mutation guard requires both `security-admin` membership and the explicit policy action. Policy set, rule and membership edits use `write`. Activation and rollback use their respective actions. The guard checks the operator's authority to grant each candidate permission and preserves the last enabled normal machine policy administrator. Client and credential writes require security-admin membership, explicit admin:policy write, admin:clients get, and the corresponding admin:clients action. Grant only the actions the operator should perform.

Policy reads and simulation use `admin:policy/read`. Governance writes require `allow_console_writes`, a reviewed proposal and the operator's typed confirmation. The versioned admin handler records the signed-in actor with audit kind `console`.

### Confirm a control-plane backup

With the global `admin:backup/write` grant, ask the assistant to start a control-plane backup and confirm the proposal. The receipt shows the accepted operation ID. Check progress at `GET /admin/v1/operations/{operation_id}` with `admin:operations/read`. Download the completed bundle separately with `admin:backup/read`. If confirmation is interrupted, reopen the proposal for its saved receipt. An unresolved submission stays in doubt to prevent a second backup.

### Delete a retained audit event

Supply the event ID and review the proposed `DELETE /admin/v1/audit-events/{event_id}`. The signed-in operator needs `admin:audit` action `delete` in the credential domain. Type the displayed confirmation phrase to delete the oldest retained usage event at that domain’s checkpoint. Deletion markers are protected.

The router rechecks the event hash and checkpoint under the audit-chain lock. A changed boundary returns HTTP 412 and requires a new review. A retry of a committed confirmation returns its recorded status. Proposal cards and confirmation receipts omit audit event contents.

### Confirming capture maintenance

For `deleteContentCapture`, supply one request ID. The operator needs
`content:capture/delete` in the request's capture-time domain. For
`purgeExpiredContentCaptures`, supply no parameters. Purge requires the global
`content:capture/purge` grant. The confirmation phrase includes the number of
captures. The assistant accepts selections of 1 through 128 rows and declines
request deletions with missing or inconsistent ownership.

Confirmation rechecks the selection inside the audited deletion transaction.
If the selected rows, ownership, or retention metadata have changed, the
confirmation returns HTTP 412. Request a new proposal to review the current
selection. Replaying a successful approval returns the recorded outcome.
Capture bodies and header values stay out of proposal queries, approvals,
and model input.

### Submit a security posture summary

To replace the latest security posture summary, ask for the posture report form. Copy the generation time and observed check statuses from your doctor run. Leave unmeasured checks blank. The router derives severity and overall outcome and shows the summary for confirmation. The reports handler requires `admin:security_reports/write` in your console domain. If confirmation is interrupted, verify the latest report before preparing another submission.

### Label a retained training capture

With console writes and security reports enabled, an operator with the global
`content:training/label` grant can request a training outcome form for a request
ID. Enter the task SHA-256, success and schema-valid flags, and quality from 0
through 1 in the private form. The form also supports an integer seed and a
single expected answer from A through J. Chat receives the submission status.
Confirmation rechecks the original encrypted, complete, retained request capture
and its deletion state. Competing confirmations can record only one outcome.

## Structured files

See the [structured admin files guide](admin-structured-files.md) for templates, uploads, confirmation, credential downloads and CLI examples.
