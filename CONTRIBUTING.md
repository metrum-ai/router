# Contributing to Metrum AI Router

Thank you for contributing.

Please read the [Code of Conduct](CODE_OF_CONDUCT.md), project
[governance](GOVERNANCE.md), and [support boundaries](SUPPORT.md) before
participating. Vulnerabilities must use the private process in
[SECURITY.md](SECURITY.md), not a public issue.

## License

This project is licensed under the Apache License, Version 2.0. Unless a
contribution is explicitly identified and accepted under different terms in
writing, every contribution intentionally submitted for inclusion in this
project is provided under the same Apache-2.0 terms (inbound = outbound). By
submitting a contribution, you agree that the project may distribute it under
those terms.

Do not submit material that you do not have the right to contribute. Identify
third-party material and any applicable license, notice, attribution, or other
redistribution requirement in the contribution.

## Developer Certificate of Origin

Every commit must include a `Signed-off-by` trailer certifying the Developer
Certificate of Origin, version 1.1 (https://developercertificate.org/). Add the
trailer with:

```text
git commit --signoff
```

The trailer must use your real name and an email address you are authorized to
use:

```text
Signed-off-by: Your Name <you@example.com>
```

Signing off states that you created the contribution, or otherwise have the
right to submit it under the project's license, and that you understand the
contribution and sign-off are public records.

Keep each commit's sign-off intact when rebasing, squashing, or amending work.

## Development

CI runs on ephemeral, repository-restricted `router-arc` Actions Runner
Controller pods on DigitalOcean Kubernetes, not the legacy Pikachu pool.
Do not assume persistent HOME, installed tools or warm caches. Follow the
[ARC runner runbook](docs/ci-arc-runners.md); host cache maintenance remains a
separate legacy job. No provider-backed workflows are dispatched automatically
by this documentation audit.

Validate changes with the repository Make targets (no internal `rtk` wrapper
required):

```bash
python3 scripts/local_dev_bootstrap.py --out-dir tmp/local-dev
# Weighted coding-agent local router (uv; keys from env.json):
# make local-router
make test-fast
make test
make docs-qa
make lrp-test
```

PR checklist:

1. `make test-fast` passes for the change surface you touched.
2. `make test` is the full credential-free suite. It runs once on the merge-queue combined SHA; run it locally when you change API compatibility, Harbor task verifiers, packaging, or docs claims.
3. Provider-backed Harbor, Inspect, and live API compatibility stay manual. Dispatch those protected workflows only for a promotion or major combined routing change.
4. Docs or claim wording stays aligned with implemented behavior.
5. No secrets (`env.json`, `commerce.env.json`, `license.json`, tokens) are added.
6. Commits include `Signed-off-by`.

Learned Routing Policy tests (Python, uv): `make lrp-test`. Do not commit
`tmp/local-dev`, `env.json`, `commerce.env.json`, `license.json`, or `license.key`.

### Local CI

Run `scripts/ci-local.sh` from the checkout under review. It tests the committed
HEAD in a clean worktree. You can also invoke the script by path from a sibling
checkout. Commit changes to the runner and its PostgreSQL helper first. The
summary records both the tested commit and runner commit. Set `CI_BASE_SHA` to the PR base for the DCO check
(default `origin/main`). The summary and individual job logs are under
`audit/ci-local/`. For stacked changes run the full suite on the integrated
head and `scripts/ci-local.sh --fast` on each member. Include the exact head
and summary in the PR body. The PostgreSQL job uses a private local server
when installed (`PG_BINDIR` can select its bin directory). Run
`scripts/ci-local-postgres.sh` separately for the database cases. Each case
gets its own database on a private socket, including the tagged policy tests
and the migration tests that require named disposable databases. Missing or
skipped expected cases fail the job. The summary
identifies jobs that still require hosted CI.

Run `make admin-e2e` and `make admin-e2e FULL=1` for changes to the admin API or routerctl. The suite uses SQLite, the shipped CLI, and a local mock provider. For manual checks, run `make admin-test-server`. The existing browser reports suite runs with `make admin-ui-e2e`.
