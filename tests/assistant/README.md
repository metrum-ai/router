<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Console assistant evaluation

Run from the checkout root with the locked admin web dependencies, Playwright Chromium, jq, Python, Node, npm and Go installed. The real evaluation uses the OpenAI API key and incurs provider charges.

    npm ci --prefix internal/router/admindist/web
    npx --prefix internal/router/admindist/web playwright install chromium
    make assistant-eval

Each real trial starts a freshly seeded router with its own assistant budget. All conversation turns in that trial share the same router. Console and oracle reads generate audit events, so reusing a busy router would push earlier seeded events off the assistant’s recent-events page. The independent report query filters by the synthetic client before pagination. The case still requires a nonempty UTC-day reference and every expected timestamp, status and outcome in both the tool result and the visible table.

The real run builds the router, prepares the fixture tools and starts an isolated loopback service with an ephemeral database. A Unix socket carries independent admin API queries. An authenticated loopback meter counts model tokens and forwards requests to OpenAI. The browser receives the fixture credentials and the read-only oracle credential. The harness records three trials for each case. The optional selection chooses a subset for diagnosis.

    make assistant-eval ASSISTANT_EVAL_ARGS="--binary /path/to/previous-release --select core --output /path/to/new-report"
    make assistant-eval ASSISTANT_EVAL_ARGS="--mode replay --output /path/to/new-replay-report"

The output directory must be new. Inspect report.json for individual failures and token counts, and report.md for case outcomes. Replay uses saved, redacted fixture events and independent oracle values to render the current UI and run the same assertions without a model call. Reported spend is an estimate based on token counts and the checked-in evaluation price snapshot. Keep the first baseline and each later candidate report in separate directories.

A core case requires three passes. An extended case requires two. A completed stream that admits a failed read, returns a structured error from a required tool, omits data or renders the wrong representation fails its assertions. A case designed to test denial checks the expected role-specific outcome. Keep the redacted report with the commit used for the evaluation.

### Comparing a candidate for preview

Pass `--accepted-baseline /path/to/report.json` to the real evaluation.
The operator selects the accepted report. Its SHA-256 identifies the comparison
in both output formats. Both reports must contain the same 30 core IDs with
three first-attempt trials each. A case passes only at three successes.
Preview eligibility requires a strictly higher case pass rate and retention
of every previously passing case. A missing baseline leaves the run ineligible.
The overall PASS verdict and process exit status still require the full suite
to pass. JSON and Markdown reports list the reason and issue for each changed case.

Real evaluations configure the example assistant for 4,000,000 daily model
tokens and 90 requests per minute. Preserve earlier daily-budget failures in
their original reports when comparing runs.

### Reviewed replay fixtures in CI

Run `node tests/assistant/replay-reviewed.mjs` after installing the web dependencies
and Playwright Chromium. CI checks the designated first recording for every case,
including failed trials. The manifest pins each recording by SHA-256 and preserves
the real first trial’s failure codes. The browser replays the recorded stream
against the current embedded UI and compares the exact assertion codes. An
unexpected pass also signals drift and requires review. The real runner’s
`no-model-request` check depends on provider metering and is excluded from
the browser comparison.

A green replay job means the reviewed browser outcomes reproduced. Product
pass counts and preview eligibility come from the complete three-trial real
evaluation identified by the manifest’s source report digest.

On the evaluator-only branch, CI loads the renderer, complete case bank and browser assertions from the reviewed candidate. The manifest records the case hash and any change reason and issue references from its real report. Integrated branches exercise their checked-out versions.

Select the agent for real trials with `make assistant-eval BACKEND=embedded` or `make assistant-eval BACKEND=external_process`. For external trials, set `ROUTER_TEST_PI_EXECUTABLE` to the absolute path of the installed Pi 1.6.0 CLI. Each trial uses private Pi credentials for the loopback meter. The official provider credential stays in the meter process. The evaluator checks the selected backend during discovery and records the backend in its report.
