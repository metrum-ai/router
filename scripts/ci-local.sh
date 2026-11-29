#!/usr/bin/env bash
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
# Run from the checkout being verified. Use --fast for a stack member after
# running the full suite on the integration head. CI_BASE_SHA is the PR base.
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
out="$root/audit/ci-local"
mkdir -p "$out"
scratch=$(mktemp -d)
logs=$(mktemp -d "$out/$sha.$mode.logs.XXXXXX")
report="$out/$sha.txt"
if [[ $mode == fast ]]; then report="$out/$sha.fast.txt"; fi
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
unset AWS_BEARER_TOKEN_BEDROCK
export GOMAXPROCS=${GOMAXPROCS:-2}
export RUNNER_TEMP="$scratch"
web=internal/router/admindist/web
printf 'head %s\nbase %s\nmode %s\nlogs %s\n' "$sha" "$base" "$mode" "$logs" > "$logs/summary"
failed=0
record() { printf '%-9s %s\n' "$1" "$2" | tee -a "$logs/summary"; }
job() {
  local name=$1
  shift
  if ("$@") >"$logs/$name.log" 2>&1; then record PASS "$name"
  else record FAIL "$name"; failed=1; fi
}
# A command group passed to job must explicitly propagate intermediate failures.
format() { local files; files=$(gofmt -l .) && [[ -z $files ]] || { echo "$files"; return 1; }; }
admin_typecheck() {
  npm ci --prefix "$web" --no-audit --no-fund &&
    npx --prefix "$web" tsc --noEmit -p "$web"
}
replay() {
  npx --prefix "$web" playwright install --only-shell chromium &&
    node --test tests/assistant/browser/*.test.mjs &&
    python3 -m unittest discover -s tests/assistant
}
offline() {
  make ft-example-test &&
    go build -o "$scratch/ft-example-router" ./cmd/metrum-ai-router &&
    ROUTER_TEST_BINARY="$scratch/ft-example-router" uv run --with bcrypt --with jsonschema==4.26.0 python -m unittest discover -s examples/fine-tune-qwen3p8-27b/run3 -p 'test_*.py' -v &&
    uv run --with pyyaml --with jsonschema==4.26.0 python examples/fine-tune-qwen3p8-27b/eval/router_e2e.py --router-bin "$scratch/ft-example-router"
}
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
  if "$runner_dir/ci-local-postgres.sh" >"$logs/postgres.log" 2>&1; then
    record PASS postgres
  else
    rc=$?
    if [[ $rc == 77 ]]; then record CI-ONLY 'postgres (local server binaries unavailable)'
    else record FAIL postgres; failed=1; fi
  fi
  record CI-ONLY 'CodeQL, Docker image jobs, hosted artifact/security scans and service-backed jobs without local fixtures'
fi
verdict=PASS
if ((failed)); then verdict=FAIL; fi
printf 'ci-local %s %s %s (%s jobs passed, %s failed)\n' "$sha" "$mode" "$verdict" \
  "$(grep -c '^PASS ' "$logs/summary" || true)" "$(grep -c '^FAIL ' "$logs/summary" || true)" | tee -a "$logs/summary"
cp "$logs/summary" "$logs/final"
mv "$logs/final" "$report"
exit "$failed"
