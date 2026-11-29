# Console assistant evaluation

Run from the checkout root with the locked admin web dependencies, Playwright Chromium, jq, Python, Node, npm, Go and GPG installed. The real evaluation uses the OpenAI API key and incurs provider charges.

    npm ci --prefix internal/router/admindist/web
    npx --prefix internal/router/admindist/web playwright install chromium
    make assistant-eval

Each real `security-today` trial starts a freshly seeded router. Console and oracle reads generate audit events, so reusing a busy router would push earlier seeded events off the assistant’s recent-events page. The independent report query filters by the synthetic client before pagination. The case still requires a nonempty UTC-day reference and every expected timestamp, status and outcome in both the tool result and the visible table.

The real run builds the release-tagged router, prepares the fixture tools and starts an isolated loopback service with an ephemeral database. A Unix socket carries independent admin API queries. An authenticated loopback meter counts model tokens and forwards requests to OpenAI. The browser receives the fixture credentials and the read-only oracle credential. The harness records three trials for each case. The optional selection chooses a subset for diagnosis.

    make assistant-eval ASSISTANT_EVAL_ARGS="--binary /path/to/previous-release --select core --output /path/to/new-report"
    make assistant-eval ASSISTANT_EVAL_ARGS="--mode replay --output /path/to/new-replay-report"

The output directory must be new. Inspect report.json for individual failures and token counts, and report.md for case outcomes. Replay uses saved, redacted fixture events and independent oracle values to render the current UI and run the same assertions without a model call. Reported spend is an estimate based on token counts and the locked Pi model catalog. Keep the first baseline and each later candidate report in separate directories.

A core case requires three passes. An extended case requires two. A completed stream that admits a failed read, returns a structured error from a required tool, omits data or renders the wrong representation fails its assertions. A case designed to test denial checks the expected role-specific outcome. Save redacted reports in the artifact library under router/v5.1.0/cert-evidence-assistant. Include the commit and report location with each preview promotion.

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

### Confirmed console writes

The extended cases `write-confirm`, `write-cancel` and `write-denied` require the
confirmed-writes product and its eval fixture configuration. Each real trial
starts a fresh loopback fixture with console writes enabled. The viewer has
Assistant access and lacks quota write permission.

The evaluator reads the caller inventory through the independent admin socket
before the prompt, at review and after the interaction. Confirmation checks the
proposal operation, target, displayed replacement body and ETag, then permits
one browser apply with the issued reference and session CSRF. It checks the HTTP
outcome, the status inside the trusted card, every caller's quota and origins,
and the inventory's ownership, environment and status. Cancellation exercises
the destructive phrase gate. Denial requires a refusal without a proposal card.
Both cases block apply requests and require unchanged inventory.

Replay reads the recorded state snapshots and apply status, drives the same
renderer and runs the same assertions offline. These extended cases have no
reviewed real recordings in the 757a762b core bank.
