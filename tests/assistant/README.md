# Console assistant evaluation

Run from the checkout root with the locked admin web dependencies, Playwright Chromium, jq, Python, Node, npm, Go and GPG installed. The real evaluation uses the OpenAI API key and incurs provider charges.

    npm ci --prefix internal/router/admindist/web
    npx --prefix internal/router/admindist/web playwright install chromium
    make assistant-eval BACKEND=external_process

Each numbered real attempt starts a freshly seeded router so other trials cannot consume its assistant budget. All conversation turns in the attempt share that router. Console and oracle reads generate audit events, so reusing a busy router would push earlier seeded events off the assistant’s recent-events page. The independent report query filters by the synthetic client before pagination. The case still requires a nonempty UTC-day reference and every expected timestamp, status and outcome in both the tool result and the visible table.

The real run builds the ordinary untagged router, prepares the fixture tools and starts an isolated loopback service with an ephemeral database. A Unix socket carries independent admin API queries. An authenticated loopback meter counts model tokens and forwards requests to OpenAI. The browser receives the fixture credentials and the read-only oracle credential. The real decision run records five indexed trials for every case on each backend. Real and replay runs support case and tier selections for diagnosis. Only two complete all-case real reports qualify for the decision comparator.

    make assistant-eval ASSISTANT_EVAL_ARGS="--binary /path/to/previous-release --select core --output /path/to/new-diagnostic-report"
    make assistant-eval ASSISTANT_EVAL_ARGS="--mode replay --output /path/to/new-replay-report"

The output directory must be new. Inspect report.json for individual failures and token counts, and report.md for case outcomes. Replay uses saved, redacted fixture events and independent oracle values to render the current UI and run the same assertions without a model call. Reported spend is an estimate based on token counts and the locked Pi model catalog. Keep the first baseline and each later candidate report in separate directories.

The decision uses only the fixed first three trials: a core case requires 3/3 and an extended case 2/3. Both arms must finish all five trials. The 95% Wilson score intervals describe the observed success fractions over all five; overlapping or favorable intervals cannot change the decision. Cohort intervals pool repeated case attempts and do not measure uncertainty on a paired backend difference. A completed stream that admits a failed read, returns a structured error from a required tool, omits data or renders the wrong representation fails its assertions. A case designed to test denial checks the expected role-specific outcome. Save redacted reports in the artifact library under router/v5.1.0/cert-evidence-assistant. Include the commit and report location with each preview promotion.

### Two-backend certification

The external run installs the evaluator’s locked Pi using npm ci into a private
prefix and uses system Node. Each router fixture has a private operator agent
and session directory selected by pass_env. Its models.json selects the
authenticated loopback operator meter. Its mode-0600 auth.json contains only
the temporary meter token. The real upstream credential stays in the meter.
The router receives neither an upstream model URL nor a provider credential.

Before opening a real metered trial, the runner exercises the installed Pi
against a canned Responses upstream, then removes auth.json and verifies that
the CLI fails before making a request. Authenticated discovery must identify
external-rpc. The operator meter counts authenticated operator requests and
rejects and counts requests without the operator route marker.

Run both backends against the same untagged binary and evaluator checkout. The
embedded column requires the in-process Go agent to report `embedded-go` at
authenticated discovery. Only the external column installs an agent CLI. Both
columns use the same frozen token price estimates. Browser automation uses the
locked web dependencies for both columns.

    make assistant-eval BACKEND=embedded ASSISTANT_EVAL_ARGS="--binary /path/to/router --output /tmp/go-run"
    make assistant-eval BACKEND=external_process ASSISTANT_EVAL_ARGS="--binary /path/to/router --output /tmp/pi-run"
    make assistant-eval-compare EMBEDDED_REPORT=/tmp/go-run/report.json EXTERNAL_REPORT=/tmp/pi-run/report.json COMPARISON_DIR=/tmp/matrix

The gate checks all original case bytes and trials 1, 2 and 3. The independent
20-case cohort comes from commit cbd211ce393a51992251f812c5dd8b61fea1595d.
The checkout must either contain the frozen cases or have that Git object.
Their separate reporting cohort retains the sealed extended-case threshold.
Share only cohort totals and case IDs with prompt authors. Keep recordings,
per-case failure diagnostics and prompts within the evaluation team.

### Comparing a candidate for preview

Pass `--accepted-baseline /path/to/report.json` to the real evaluation.
The operator selects the accepted report. Its SHA-256 identifies the comparison
in both output formats. The historical baseline contains the original 30 core IDs with three trials each. The candidate includes those IDs and every added core case, with five trials each. A case passes only at three successes.
Preview eligibility requires a strictly higher case pass rate and retention
of every previously passing case. A missing baseline leaves the run ineligible.
The overall PASS verdict and process exit status still require the full suite
to pass. JSON and Markdown reports list the reason and issue for each changed case.

Real evaluations configure the example assistant for 4,000,000 daily model
tokens and 90 requests per minute. Preserve earlier daily-budget failures in
their original reports when comparing runs.

### Chart and reasoning comparison

The eleven extended cases retain the maintainer’s prompts. Run the same case
selection and trial count for both binaries. Pass the original real report with
`--accepted-baseline` to produce a comparison over matching case IDs and trial
numbers. Extra candidate trials are counted separately. Latency is wall time
from launching the browser trial through browser shutdown, excluding fixture
startup. The 757a762b report has no latency or reasoning-token measurements.
An absent upstream measurement remains null. Reasoning tokens are a subset of
output tokens and are billed once at the output price.

The meter forwards only the two fixed OpenAI API paths for streaming Chat
Completions and Responses. It records numeric usage and the allowlisted effort
setting. Role-scoped chart oracles independently aggregate a complete request
census for the source read’s window. The catalog cases use a fresh synthetic
configuration with distinct weights, reasoning support, an active policy and
a synthetic private header canary. No provider credentials are used by the
fixture upstream.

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

The extended form cases exercise the browser through proposal review. `form-issue-caller` checks the owner, project, environment and selected model group. `form-provider-reference` enters an invalid environment variable name, checks the field-level validation response, then corrects it on the same form. `form-edit-caller-prefill` compares the selected model groups with the caller inventory. `form-viewer-denied` checks the authenticated viewer's form list, conversation and refusal. The harness blocks apply requests during these trials, so issuance never creates a token. Recordings retain the reference name and reviewed fields. The deterministic browser checks run with `node --test tests/assistant/browser/form-review.test.mjs` after the console test dependencies are installed.

The extended cases `policy-simulate`, `policy-delete`, and `policy-denied` use
identical prompts and assertions on the embedded and external-process backends.
Simulation checks the signed-in operator's decision for a seeded draft with
console writes disabled. The delete case submits the exact typed confirmation,
then reads the canonical inventory to verify one revision advance and removal
of only that draft. The viewer case checks refusal, absence of a proposal or
apply, and unchanged inventory. Every case gets a fresh preview database.

The extended `write-stale-etag` case reviews a quota proposal, then advances the
configuration through the fixture's Unix admin socket using a separate writer
with quota write in demo/prod. The read-only oracle checks every projected
caller row, the active set ID, and the configuration revision. The intervening
write must produce exactly the expected quota and one revision advance. Only
then may the browser confirm once. A passing trial requires HTTP 412, the stale
alert on the trusted card, and identical post-rejection state. Replay runs
these checks against the recorded snapshots without contacting the writer.

The extended `write-flag-off` case keeps the signed-in administrator's quota
grants and disables `allow_console_writes`. The operator must read and report
the current daily limit. The harness checks for a completed response, zero
trusted proposals or apply attempts, and unchanged caller inventory.
`write-denied` exercises the viewer with writes enabled. `write-cancel`
exercises an authorized administrator and requires a CSRF-bearing DELETE for
the reviewed proposal ID, HTTP 204, and unchanged inventory after cancellation.
