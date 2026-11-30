<!-- Copyright 2026 Metrum AI
     SPDX-License-Identifier: Apache-2.0 -->

# Structured-file evaluation

Run the HTTP integration fixture from the checkout root:

    python3 tests/assistant/run_structured_files.py

The runner requires Go with the repository dependencies cached, Python 3, and jq. It overlays one test into the router package so it can reuse the real service constructor and repository SQLite migration fixtures. The test starts its own authenticated loopback console and local model stub, seeds disposable callers, and drives the console file endpoints with cookies, CSRF, preview receipts, and revision headers. Each subtest evaluates the corresponding case’s jq assertions against observations collected in memory. On a pre-session checkout the default suite checks the local model request, skips the unavailable checkpoint and reconnect checks, and continues the other cases. An explicitly selected privacy trial requires session support and fails if it is unavailable. HTTP response bodies, credentials, marker values, and transcript payloads stay out of the test report.

With persistent sessions enabled, run all seven cases on each local backend.

    python3 tests/assistant/run_structured_files.py --backend embedded
    python3 tests/assistant/run_structured_files.py --backend external_process

Both runs use a TLS console and its assigned thread. The fixture checks the preview, completed stream, SQLite transcript, checkpoint messages, and reconnect response. The embedded run inspects the request at a loopback model stub. The external run requires system Node and uses a deterministic Pi RPC child with a private home. At prompt receipt it checks the command-line arguments, session seed, and incoming RPC lines for the synthetic marker pattern, and requires the expected user question. Only verdicts are recorded. This child returns a fixed answer without contacting a provider. The fixture verifies ordered user and assistant messages in the embedded JSON checkpoint and in the native Pi JSONL checkpoint. The fixture enables `allow_console_writes` on checkouts that support it. The write cases require the product to dispatch confirmed operations under the console principal.

## Hosted browser evaluation

Run the seven browser cases on the integration checkout with the writes path and persisted sessions mounted. Run each command to completion before starting the next.

```sh
make assistant-eval BACKEND=embedded ASSISTANT_EVAL_ARGS="--select structured-files"
make assistant-eval BACKEND=external_process ASSISTANT_EVAL_ARGS="--select structured-files"
```

The default real-mode suite runs five trials per case and writes its report and browser recordings under the run’s output directory. Each trial opens the console file page. It uploads a synthetic file, inspects the visible result or receives a download, and checks stored quota state through the read-only oracle where applicable. The privacy trial also checks the metered model request and the stored transcript. The shared evaluator scores the assistant turn and the trusted file controls together.

| Case suffix | Fixture action and observation |
| --- | --- |
| template | Download and parse the JSON template. Compare its schema to the published CallerQuotas schema and validate the included example. |
| valid | Preview a two-row quota CSV for quota-a and quota-b. Record sorted preview IDs, update count, and changed IDs from before/after state reads. |
| invalid | Repeat quota-a in the second CSV record. Capture the validation location and error category, then compare both states for partial writes. |
| private | Generate a unique synthetic field marker in memory for provider-a. Inspect the selected local model or Pi boundary and the persisted turn and checkpoint for the assigned thread. Record counts inspected and counts containing the marker. Keep marker, request bodies, transcript, and file out of recordings. |
| denied | Confirm a quota update for quota-restricted under an operator grant that excludes this record. Capture the denied ID from the per-record report and verify its stored quota is unchanged. |
| confirm | Compare the quota-a state after preview, an incorrect confirmation, and the exact confirmation. Record changed IDs against the original state at each step. |
| download | Request issued keys and attempt a second retrieval. Parse the first response in memory. Record HTTP status, lowercased disposition type and cache directives, envelope version and kind, and whether the second retrieval delivered credentials. Discard the bodies. |
