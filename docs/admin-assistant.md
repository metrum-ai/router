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
      max_tokens: 2048
      requests_per_minute: 12
      daily_token_budget: 500000
      timeout: 50s
```

The default embedded backend uses Eino’s Go agent runner inside the router process. Both backends use the same scoped tool contract. The in-process agent reads the six bundled administration skills as Markdown. To reuse a configured provider, set the assistant’s provider and model alias and omit the assistant endpoint and credential reference. The router resolves both from the same provider. An explicitly configured assistant endpoint requires its own credential reference. To run Pi over RPC, configure the external process backend described below. Router releases ship without Node or Pi.

For OpenRouter, set `provider: openrouter`, `api_key_env: OPENROUTER_API_KEY`, and a model ID supported by your OpenRouter account. The default OpenRouter base URL is `https://openrouter.ai/api/v1`. Supply credentials through the router process environment. An unavailable key disables the assistant.

Open `/admin/` to chat. If the deployment sets a custom console prefix, open that root with a trailing slash. When the assistant is disabled or the user lacks the assistant grant, the console opens the reports overview. Each inline report links to its full page.

Ask “Chart requests by hour for the last 24 hours.” The router validates the tool parameters and obtains the series from the same scoped usage report as the console. Only server-generated series are passed to the chart renderer. Conversation history stays in the browser for the current view. The configured model receives conversation text and authorized tool results.

Each run permits up to 12 model rounds and 24 tool calls. Operators can lower either bound. The router reserves up to one quarter of the completion token allowance (at most 512 tokens) for one final answer with tools disabled. When a bound is reached, the answer identifies the limit and uses the results gathered so far.

Request and token counters apply per router process. The minute counter uses UTC minute boundaries. The token counter resets at UTC midnight and on process restart. A turn that exceeds an admission limit receives HTTP 429.

OpenAI defaults to `api: openai-responses`. The embedded backend uses the configured upstream reasoning effort. Supported levels are `low`, `medium` (default), and `high`. Reasoning tokens count toward the output limit and are included once in provider usage. Each request uses inline conversation and function results with `store: false`. Hosted tools, item references, and previous-response or conversation IDs are rejected. OpenRouter defaults to `api: openai-completions`. For a compatible endpoint, configure a dedicated credential environment variable. The built-in OpenAI and OpenRouter credential names are bound to their respective HTTPS origins. On failure, the console shows a reason such as provider rejection, timeout or rate limit. Look for `assistant_run_failed` in the router log. Its fields include the failure class, upstream HTTP status when available, and recognized provider error codes or parameter names. Prompt text, model output and provider error messages are excluded.

The assistant can also create a custom report layout. The router validates the entire layout before the browser opens its sandbox. The frame accepts a small set of layout elements and predefined labels. Its data comes from session-authorized reads for metric series, summaries, requests, request details and security events. Each read checks the operation permission and domain, uses CSRF protection and records an audit event. The opaque frame blocks network connections and form submissions. Full report links open in the console outside the frame.

For Anthropic Messages, set `provider: anthropic`, select an explicit model, and supply `ANTHROPIC_API_KEY`. The router keeps signed thinking blocks inside the provider conversation while sending answer text and controlled tool results to the browser.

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

Each `skill_dirs` entry names one absolute directory containing a regular `SKILL.md`. The launcher passes both `--skill DIR` and `--append-system-prompt DIR/SKILL.md` in configuration order. Auto-discovery, filesystem tools, and MCP remain disabled. The router supplies its scoped RPC extension.
