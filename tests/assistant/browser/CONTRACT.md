<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Browser trial contract

Run `node tests/assistant/browser/trial.mjs CASE_PATH real|replay RECORDING_PATH`. Install the locked admin web dependencies and Playwright Chromium first. The runner also uses jq 1.6 or later. Each invocation runs one trial in a fresh browser context. Stdout is one JSON verdict with `passed`, `failures`, `input_tokens`, and `output_tokens`. Unobserved token counts are null; the orchestration meter is authoritative.

Cases are JSON-compatible YAML objects. Use `id`, `role` (admin, viewer, none), `prompt`, optional `followups` (array of strings), `tools: [{name,args}]` (args are a recursive subset), `forbidden_tools: [name]`, `ground_truth: [{id,method,path,status,select}]`, `render: {type}`, and `assertions: [{op,...}]`. Ground truth uses GET and a jq selector returning one JSON value. Console-relative `api/reports/...` and `api/security/events` use the trial role's browser session. Absolute `/admin/v1/...` queries use the private machine-admin Unix socket. Admin queries use separate machine credentials.

The assertion context contains `turns` (ordered objects with `calls:[{name,args,result,ended}]`, `results:[{name,value}]` for AG-UI CUSTOM events, `text`, `terminal`, and `dom`), `truth` (selected values by id), and `access` (console and discovery HTTP statuses). DOM evidence includes `text`, `answer`, `tables:[{source,headers,rows}]` with string cells, `charts` (chart IDs), `headings`, `links` (visible labels), and `forms` (visible labels). Table source is the enclosing host section’s accessible label, `assistant-answer` for prose, or null for an unlabeled table. A row-group header with a rowspan supplies its logical column in each covered row of the same table body. Chart data controls are expanded before capture. All jq selectors operate on observed values. A missing required tool, wrong arguments, or forbidden tool fails the trial.

Use `{op: no_secrets}`, `{op: jq, select: "…"}` (exactly one boolean true), `{op: equals, actual: "jq expression", expected: "jq expression"}`, `{op: contains, text: "..."}`, or `{op: not_contains, text: "..."}`. Text checks use visible turn text. `render.type` accepts text, table, pivot, chart, card, form, download, refusal, or none. For a pivot, specify `render.columns` for the expected pivot headers and `render.source` for the controlled result section. Pair a render-kind check with a jq equality that binds tool output and rendered values to direct truth. Unknown assertion operators fail the case.

Real mode uses ASSISTANT_CONSOLE_URL (console root), ASSISTANT_TEST_USER (default admin), ASSISTANT_TEST_PASSWORD, ASSISTANT_VIEWER_USER (default viewer), ASSISTANT_VIEWER_PASSWORD, and for machine truth ASSISTANT_ADMIN_SOCKET and ASSISTANT_ADMIN_TOKEN. Replay serves the current embedded shell locally through Playwright interception, reads recorded SSE and selected truth, and never calls a provider. Recordings contain redacted fixture evidence. Use synthetic fixtures only.

The quota cases use two schema-specific assertions. `quota_detail` binds the
selected authenticated quota read to a particular conversation turn, caller,
and controlled quota cell. Positive limits carry a dimension-specific source
and scope. `quota_pivot` joins caller inventory to live remaining counts by
caller ID, checks fixture witnesses, and compares every tool and DOM row.
The posture oracle compares all explicitly unlimited entries with the
independent caller inventory, including inherited environment policies.
