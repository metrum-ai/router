<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Evaluation infrastructure (#330)

The eval-infra tracker relocated from #271/#94. This document describes the
preregistered matrix, pairwise coverage generator, report schema, and bounded
nightly direct-provider canary. Pull-request CI validates infrastructure
deterministically; paid requests run only from `main` in the protected
`evaluation` Actions environment.

## Preregistered matrix (EVAL-01, EVAL-03)

`evaluators/eval-infra/preregistered-matrix.yaml` is the preregistration:

- **Modes** (EVAL-01): `direct` (exact provider/model), `fixed-router`
  (same model pinned through the router), `dynamic-group` (routing policy).
  Identical tasks, client versions, tool implementation, caps, and verifier;
  the seed is recorded, without claiming temperature zero is deterministic.
- **Cells** (EVAL-03): each cell declares its suite, mode, environment,
  `sample_size` tasks per cell (chosen before evaluation, accumulated across
  nights), and allowed regression deltas
  (`allowed_score_delta`, `allowed_error_rate`). A single trial of a cell is
  a smoke gate, never broad statistical certification. Regression thresholds
  reference `config/evaluation-policy.example.json`.
- **Task gates** (EVAL-05): `max_time_to_first_event_ms`,
  `max_completion_latency_ms`, `max_tool_turns`, and
  `max_cost_per_verified_task_usd` — cost includes failed attempts.

Validate it (runs in the PR gate):

```sh
python3 scripts/eval_infra_matrix.py            # validate
python3 scripts/eval_infra_matrix.py --emit     # resolved pairwise coverage
```

## Pairwise coverage (ARCH-06)

The supported request-shape matrix is covered by **pairwise combinations plus
mandatory high-risk triples** (stream+tools+reasoning; image+tools+fallback;
continuation+restart+caller-isolation), not by an unbounded Cartesian
product. Excluded combinations are enumerated in the matrix file with
reasons; the validator fails when a pair is neither covered nor explicitly
excluded.

## Report schema (EVAL-03, EVAL-05, AGENT-01)

`scripts/eval_report_schema.py` validates evaluation reports:

- per-cell attempts, passes, optional Wilson 95% pass-rate CI, and paired
  baseline outcomes (wins/losses);
- per-task `time_to_first_event_ms`, `completion_latency_ms`, `tool_turns`,
  `cost_usd` (gated against the matrix task gates; failures count toward
  cost);
- provenance: pinned `client_versions` (an unbounded `latest` is rejected),
  `seed`, and `task_image_digests` (`sha256:` pinned, per AGENT-01).

```sh
python3 scripts/eval_report_schema.py path/to/report.json
```

### Pinned baseline and current-stable canary (AGENT-01)

AGENT-01 requires the supported pinned baseline and, separately reported, a
current-stable canary. A cell declares which one it is in provenance:

```json
"provenance": {"baseline_kind": "pinned", "client_versions": {"openai": "7.45.1"}}
```

```json
"provenance": {"baseline_kind": "current-stable", "baseline_of": "<pinned cell_id>", "client_versions": {"openai": "7.46.0"}}
```

`baseline_kind` accepts `pinned` or `current-stable`. A current-stable cell must
name its pinned baseline in `baseline_of`, and the validator rejects a report
where that cell is missing, where the referenced cell is not itself
`baseline_kind: pinned`, or where the canary is present without its baseline.
The pinned baseline is therefore never replaced by the canary; both are reported
side by side.

Missing controls or insufficient samples are reported as violations; they
cannot silently become certification.

### Bounded nightly run (#762)

`.github/workflows/eval-infra-nightly.yml` runs on a daily schedule or manual
dispatch, with both jobs restricted to `main` and protected by the existing
`evaluation` environment. It has no pull-request trigger. The non-Docker job
generates its local router caller at runtime. Both jobs use the
environment-scoped `COMPAT_MATRIX_OPENAI_API_KEY` provider credential.
The non-Docker job runs the
four preregistered differential-canary rows. The three Humaneval rows remain
explicitly listed as expected-missing in the aggregate until their live
evaluation runtime is available; they do not fail nightly collection. An
unexpected missing live cell or task-level gate violation still fails the
nightly job. An under-sampled rolling window is reported without certification
and does not fail collection. The hosted Docker
job runs the bespoke HARBOR-02…HARBOR-06 task trees live each night through the
Router, using their independent task verifiers. HARBOR-07…HARBOR-18 remain
offline fixture stubs in v5.0.0; their live task implementations move to v5.1
and are tracked in [#999](https://github.com/metrum-ai/router/issues/999). The
sanitized Harbor result records each cell's cost only from the Router's
measured `request_usage` rows; a cell without usage rows has no cost value and
fails the live job rather than substituting an estimate.

The enforced ceiling is **$1.50 total per workflow run and per UTC night**:
$1.00 for the non-Docker canary and $0.50 for Harbor. Before the first provider
request, the canary reserves a conservative bound for all direct and router
calls, pinned and current-stable, and adds reservations from earlier same-day
runs. The aggregate combines the current report with retained reports from the
previous 30 nightly workflow runs across dates, plus all earlier same-day runs
for spend accounting. Harbor runs after the canary, sums earlier same-day Harbor reservations,
and sets the relay's reservation cap to the remaining portion of its $0.50
allowance. Same-day history is downloaded from sanitized workflow artifacts; a
missing or malformed prior report fails closed. Each canary invocation also
has a $0.50 guard. The canary report labels Router charges from local usage
rows as measured `request_usage` spend, and labels direct-provider charges as a
list-rate estimate; the latter is not invoice reconciled. The `nightly_cost`
and aggregate `cost_basis` report fields identify these sources explicitly.
Gate violations from reports older than 30 days are listed in
`historical_gate_violations` with the age window in
`historical_gate_violation_max_age_days`; they do not fail a later nightly
run. The rolling
artifact reports task attempts, passes, Wilson 95% intervals, paired outcomes,
missing/under-sampled cells, violations and cost totals. It is evidence only,
not a certification claim.

Each live Harbor cell reports the HTTP status counts of provider attempts completed during the trial and the number of responses reporting positive token usage. A relay transport failure before a response uses status 599. These counts help diagnose zero rewards alongside the verifier result and router usage rows.

Harbor's per-cell `charged_usd` values come from the Router usage rows created
during that cell's single live trial. The first main-branch nightly run is the
first source of measured live costs; before that, no Harbor cell cost is
reported. The relay's $0.50 reservation cap is an upper-bound safety control,
not a reported cell cost.

Before making provider calls, the hosted Harbor job runs a Docker-backed,
provider-free function-call replay through the same OpenAI Responses adapter
used by the live cells. Its bounded `preflight.json` artifact records only the
exit code, verifier reward, and mock request count; it contains no prompts or
provider data.

The workflow retains only schema reports, the rolling aggregate, and the
sanitized Harbor result summary for 90 days. Prompts, raw provider responses,
credentials, router logs and temporary usage databases are not uploaded. Key
rotation is performed on the existing
`evaluation` environment secrets, one provider at a time, then checked with a
manual main-branch run. Break glass is to remove or disable the affected
environment secret and let the run fail closed; do not copy the key to a
repository secret or use a local fallback. PR, fork and offline CI lanes never
receive these keys.

## Direct-provider differential canary (ARCH-05)

The last ARCH-05 layer compares the router against the provider itself. The same
fixed probes go to the exact provider/model (`canary-direct`) and to the same
model pinned through the router (`canary-router-pinned`); a divergence needs the
outside reference, so router-only tests cannot produce it.

- Probes and their pure local checks live in
  `evaluators/eval-infra/canary-probes.json`. A nonce is generated per run and
  injected into the prompts, so a canned answer cannot pass. No model grades
  another model.
- The report uses the same schema as the other cells, so the preregistered
  latency and cost gates apply unchanged. Both canary cells are preregistered in
  the matrix with `allowed_error_rate: 0.10`.
- The hard gate is a **router regression**: a probe the direct call passed and
  the router call failed. A probe only the direct call failed is provider noise
  and is reported as such, never counted against the router.

```sh
# offline: probes, classification, report and gates against local servers
python3 scripts/direct_provider_canary_test.py

# live, paid, opt-in (never part of test-fast)
CANARY_DIRECT_BASE_URL=... CANARY_DIRECT_API_KEY=... CANARY_DIRECT_MODEL=... \
CANARY_ROUTER_BASE_URL=... CANARY_ROUTER_API_KEY=... CANARY_ROUTER_MODEL_GROUP=... \
make eval-canary CANARY_REPORT=canary.json
make eval-canary-validate CANARY_REPORT=canary.json
```

`CANARY_MAX_COST_USD` (default `0.50`) bounds the run: the direct side stops the
run before the router side if it is already over budget. Exit codes: `0` pass,
`1` gate violation, `2` configuration error.

### Pinned baseline and current-stable canary rows (AGENT-01)

The canary runs twice and merges the two reports, so the pinned baseline and the
current-stable canary are reported side by side and the canary can never replace
its baseline:

```sh
# pinned: the exact dated model on both sides
... CANARY_DIRECT_MODEL=gpt-4o-mini-2024-07-18 ... \
  python3 scripts/direct_provider_canary.py run --baseline-kind pinned --report-out pinned.json

# current-stable: the alias that currently resolves to it
... CANARY_DIRECT_MODEL=gpt-4o-mini ... \
  python3 scripts/direct_provider_canary.py run --baseline-kind current-stable --report-out stable.json

python3 scripts/direct_provider_canary.py merge --pinned pinned.json --current-stable stable.json \
  --report-out canary.json
```

`merge` refuses runs whose cells or probe sets differ, refuses a report whose
pinned cells do not declare `baseline_kind: pinned`, and sets each
`<cell>-current-stable` row's `provenance.baseline_of` to its pinned cell before
validating the merged report with the same schema and gates.

## What still needs paid runs

- Nightly repeated trials of the three Humaneval rows in `nightly-live`
  (EVAL-01/03/05); the current nightly workflow runs only the four
  non-Docker differential-canary rows.
- Additional repeated live runs of the direct-provider differential canary
  (ARCH-05) are recorded by the nightly workflow and accumulate toward the
  preregistered sample size.
- Real-client runs with images and reasoning (AGENT-06).
- Live task implementations and measurements for HARBOR-07…HARBOR-18, which
  remain offline fixture stubs in v5.0.0 and move to v5.1 (#999).

Cells without a supported live runtime remain explicit as missing or blocked;
they are never counted as passing or certified.

Metrum AI
