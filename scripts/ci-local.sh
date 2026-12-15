#!/usr/bin/env bash
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
# Run from the checkout being verified. Use --fast for a stack member after
# running the full suite on the integration head. CI_BASE_SHA is the PR base.
# Bash parses this complete function before starting jobs. A later worktree
# edit cannot splice different commands into a run that already passed entry.
main() {
set -euo pipefail
case "${1:-}" in
  "") mode=full ;;
  --fast) mode=fast ;;
  *) echo "usage: scripts/ci-local.sh [--fast]" >&2; exit 2 ;;
esac
root=$(git rev-parse --show-toplevel)
sha=$(git rev-parse HEAD)
base=$(git rev-parse --verify "${CI_BASE_SHA:-origin/main}^{commit}")
runner_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner_root=$(git -C "$runner_dir" rev-parse --show-toplevel)
runner_sha=$(git -C "$runner_root" rev-parse HEAD)
if ! git -C "$runner_root" diff --quiet "$runner_sha" -- scripts/ci-local.sh scripts/ci-local-postgres.sh; then
  echo "Commit changes to the local CI runner and its PostgreSQL helper before running" >&2
  exit 1
fi
out="$root/audit/ci-local"
mkdir -p "$out"
scratch=$(mktemp -d)
logs=$(mktemp -d "$out/$sha.$mode.logs.XXXXXX")
report="$out/$sha.txt"
if [[ $mode == fast ]]; then report="$out/$sha.fast.txt"; fi
# The EXIT trap invokes cleanup.
# shellcheck disable=SC2329
cleanup() {
  cd "$root"
  git worktree remove --force "$scratch/tree" >/dev/null 2>&1 || true
  rm -rf -- "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
git worktree add --quiet --detach "$scratch/tree" "$sha"
cd "$scratch/tree"
if [[ $root == "$runner_root" ]]; then
  postgres_helper="$scratch/tree/scripts/ci-local-postgres.sh"
else
  postgres_helper="$scratch/ci-local-postgres.sh"
  git -C "$runner_root" show "$runner_sha:scripts/ci-local-postgres.sh" >"$postgres_helper"
fi
unset AWS_BEARER_TOKEN_BEDROCK ROUTER_TEST_PG_DSN GOVERNANCE_LOAD_POSTGRES_DSN \
  AUTHZ_TEST_POSTGRES_DSN OPS09_POSTGRES_TEST_DSN USAGE_B_POSTGRES_TEST_DSN \
  SMART_ROUTER_POSTGRES_TEST_DSN SMART_ROUTER_POSTGRES_TEST_ALLOW
export GOMAXPROCS=${GOMAXPROCS:-2}
export RUNNER_TEMP="$scratch"
# Lockfiles fix package identity; reuse cached tarballs while allowing cold installs.
export npm_config_prefer_offline=${npm_config_prefer_offline:-true}
web=internal/router/admindist/web
printf 'head %s\nbase %s\nrunner %s\nmode %s\nlogs %s\n' "$sha" "$base" "$runner_sha" "$mode" "$logs" > "$logs/summary"
failed=0
record() { printf '%-9s %s\n' "$1" "$2" | tee -a "$logs/summary"; }
job() {
  local name=$1
  shift
  if ("$@") >"$logs/$name.log" 2>&1; then record PASS "$name"
  else record FAIL "$name"; failed=1; fi
}
# A command group passed to job must explicitly propagate intermediate failures.
# The job wrapper invokes this function by name.
# shellcheck disable=SC2329
format() { local files; files=$(gofmt -l .) && [[ -z $files ]] || { echo "$files"; return 1; }; }
# The job wrapper invokes this function by name.
# shellcheck disable=SC2329
admin_typecheck() {
  npm ci --prefix "$web" --no-audit --no-fund &&
    npx --prefix "$web" tsc --noEmit -p "$web"
}
# The job wrapper invokes this function by name.
# shellcheck disable=SC2329
replay() {
  npx --prefix "$web" playwright install --only-shell chromium &&
    node --test tests/assistant/browser/*.test.mjs &&
    python3 -m unittest discover -s tests/assistant
}
# The job wrapper invokes this function by name.
# shellcheck disable=SC2329
offline() {
  # Match the complete ft-example workflow job deadline, including npm installs.
  timeout --kill-after=10s 20m bash -eu -o pipefail -s <<'OFFLINE'
make ft-example-test
go build -o "$RUNNER_TEMP/ft-example-router" ./cmd/metrum-ai-router
ROUTER_TEST_BINARY="$RUNNER_TEMP/ft-example-router" uv run --with bcrypt --with jsonschema==4.26.0 python -m unittest discover -s examples/fine-tune-qwen3p8-27b/run3 -p 'test_*.py' -v
uv run --with pyyaml --with jsonschema==4.26.0 python examples/fine-tune-qwen3p8-27b/eval/router_e2e.py --router-bin "$RUNNER_TEMP/ft-example-router"
OFFLINE
}
# The job wrapper invokes this function by name.
# shellcheck disable=SC2329
docs_site() {
  cd docs-site && npm ci --no-audit --no-fund &&
    DOCS_ROUTER_VERSION=ci DOCS_ROUTER_BUILD_DATE=1970-01-01T00:00:00Z npm run build
}
job DCO python3 scripts/check_dco.py "$base..$sha"
if [[ $mode == fast ]]; then
  job gofmt format
  job vet go vet ./...
  job build go build ./...
else
  job go-toolchain python3 scripts/check_go_toolchain.py
  job ci-go make ci-go # Includes gofmt and vet, before any npm/uv directories exist.
  job ci-windows make ci-windows
  pids=()
  for index in 0 1 2 3 4 5; do
    python3 scripts/ci_router_shards.py --shard-count 6 --shard-index "$index" >"$logs/router-$index.log" 2>&1 &
    pids+=("$!")
  done
  for index in "${!pids[@]}"; do
    if wait "${pids[index]}"; then record PASS "router-$index"
    else record FAIL "router-$index"; failed=1; fi
  done
  job ci-python make ci-python
  job ci-examples make ci-examples
  job compat-mock make compat-mock
  job source-headers python3 scripts/check_source_headers.py
  job docs-qa make docs-qa
  job docs-site-build docs_site
  job admin-typecheck admin_typecheck
  if [[ -d tests/assistant/browser ]] || grep -q '^  assistant-replay:' .github/workflows/admin-typecheck.yml; then
    job assistant-replay replay
  else record N/A 'assistant-replay (suite absent at this head)'; fi
  job offline offline
  if bash "$postgres_helper" >"$logs/postgres.log" 2>&1; then
    record PASS postgres
  else
    rc=$?
    if [[ $rc == 77 ]]; then record CI-ONLY 'postgres (local server binaries unavailable)'
    else record FAIL postgres; failed=1; fi
  fi
  if grep -q '^  tls-acme:' .github/workflows/ci.yml; then
    if command -v pebble >/dev/null && command -v pebble-challtestsrv >/dev/null; then
      job tls-acme env TLSACME_REQUIRE_PEBBLE=1 go test ./internal/tlsacme/... -count=1 -run TestPebble -v
    else record CI-ONLY 'TLS ACME (Pebble and pebble-challtestsrv unavailable)'; fi
  fi
  if [[ -f .github/workflows/multi-instance.yml ]]; then
    record CI-ONLY 'Router instance isolation / two-users (privileged account provisioning)'
  fi
  record CI-ONLY 'CodeQL, Harbor non-root task images, hosted artifact/security scans'
fi
verdict=PASS
if ((failed)); then verdict=FAIL; fi
printf 'ci-local %s %s %s (%s jobs passed, %s failed)\n' "$sha" "$mode" "$verdict" \
  "$(grep -c '^PASS ' "$logs/summary" || true)" "$(grep -c '^FAIL ' "$logs/summary" || true)" | tee -a "$logs/summary"
cp "$logs/summary" "$logs/final"
mv "$logs/final" "$report"
exit "$failed"
}
main "$@"
