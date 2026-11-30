#!/usr/bin/env bash
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

# Run the router PostgreSQL acceptance cases on a private
# Unix socket. --check only detects support. Exit 77 means CI-only on this host.
set -euo pipefail
case "${1:-}" in
  ""|--check) ;;
  *) echo "usage: $0 [--check]" >&2; exit 2 ;;
esac
[[ $# -le 1 ]] || exit 2

unavailable() {
  echo "CI-only: $*" >&2
  exit 77
}
[[ $(id -u) != 0 ]] || unavailable "PostgreSQL requires an unprivileged account"

candidates=()
if [[ -n ${PG_BINDIR:-} ]]; then
  candidates+=("$PG_BINDIR")
else
  if command -v pg_config >/dev/null; then
    candidates+=("$(pg_config --bindir)")
  fi
  if command -v initdb >/dev/null; then
    candidates+=("$(dirname "$(command -v initdb)")")
  fi
  shopt -s nullglob
  candidates+=(/usr/lib/postgresql/*/bin)
  # Cached distribution pinned by embedded-postgres v2.0.1 in go.mod.
  candidates+=("${XDG_CACHE_HOME:-$HOME/.cache}"/embedded-postgres/v2/postgresql-18.6.1-*/postgresql-18.6.1-*/bin)
fi
bindir=
for candidate in "${candidates[@]}"; do
  if [[ -x $candidate/postgres && -x $candidate/initdb && -x $candidate/createdb && -x $candidate/pg_ctl ]] &&
     "$candidate/postgres" --version >/dev/null 2>&1; then
    bindir=$candidate
    break
  fi
done
if [[ -z $bindir && -n ${PG_BINDIR:-} ]]; then
  echo "Invalid PG_BINDIR: expected working PostgreSQL server tools" >&2
  exit 1
fi
[[ -n $bindir ]] || unavailable "install PostgreSQL server tools or set PG_BINDIR to a local installation"
"$bindir/postgres" --version
[[ ${1:-} != --check ]] || exit 0


umask 077
# Short private pathname avoids socket length limits. Concurrent runs use
# different socket directories and never bind a TCP port.
cluster=$(mktemp -d /tmp/router-ci-pg.XXXXXXXX)
cleanup() {
  if [[ -f $cluster/data/postmaster.pid ]]; then
    "$bindir/pg_ctl" -D "$cluster/data" -m immediate -w stop || return 1
  fi
  rm -rf -- "$cluster"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

"$bindir/initdb" -D "$cluster/data" -U router_ci --locale=C --encoding=UTF8 --auth-local=trust --auth-host=reject >/dev/null
"$bindir/pg_ctl" -D "$cluster/data" -l "$cluster/server.log" \
  -o "-c listen_addresses='' -c unix_socket_directories=$cluster -c unix_socket_permissions=0700 -p 5432" -w start
# Compile once, including explicit policy acceptance, from the caller's checkout.
go test -c -tags authzpostgres -o "$cluster/router.test" ./internal/router
cd internal/router
test_bin="$cluster/router.test"
listed=$("$test_bin" -test.list '^Test')
failed=0
run_case() {
  local name=$1 variable=${2:-ROUTER_TEST_PG_DSN} database=${3:-${1:0:60}} allow=${4:-}
  if ! grep -Fxq "$name" <<<"$listed"; then
    echo "Missing PostgreSQL test: $name" >&2
    failed=1
    return
  fi
  # Every case, including legacy migrations with destructive setup, gets a new
  # database. Preserve each legacy test's disposable database name interlock.
  "$bindir/createdb" -h "$cluster" -p 5432 -U router_ci "$database"
  local dsn="host=$cluster port=5432 user=router_ci dbname=$database sslmode=disable"
  if ! env "$variable=$dsn" SMART_ROUTER_POSTGRES_TEST_ALLOW="$allow" \
      "$test_bin" -test.run "^$name$" -test.count=1 -test.timeout=5m -test.v >"$cluster/case.log" 2>&1 ||
     ! grep -Fq -- "--- PASS: $name (" "$cluster/case.log" ||
     grep -Fq -- '--- SKIP:' "$cluster/case.log"; then
    failed=1
  fi
  cat "$cluster/case.log"
}

for name in AutomaticContainmentPostgresNotifiesBetweenServicesAndPersistsOnRestart \
    ConfigAdminPostgresStore AdminAuditChainMigrationBackfillsPostgresInBatches \
    ConcurrentPostgresControlAuditWritersProduceOneChain HierarchyAuditPostgresIndexOrder \
    ConcurrentAdminRetention AdminRetentionFirstPruneAcrossChainMigration \
    ConfigAdminGroupWriteNotifiesPostgres ConfigRevisionNotifierReloadsOnActivate \
    ConfigRevisionNotifierFiltersOtherScopes ConfigRevisionNotifierPollerFallbackAfterNotifierStop \
    PostgresConfigRuntimeAdvisoryLocks; do
  run_case "Test$name"
done
run_case TestConsoleApprovalStore ASSISTANT_APPROVAL_TEST_POSTGRES_DSN
run_case TestAssistantInputMigrationPostgres
run_case TestGovernanceLoadAuditExportPostgres GOVERNANCE_LOAD_POSTGRES_DSN
run_case TestPolicyPostgresNotificationCommitAndScope AUTHZ_TEST_POSTGRES_DSN
run_case TestPolicyPostgresLockCancellationAndPolling AUTHZ_TEST_POSTGRES_DSN
run_case TestUsageWriterPostgres OPS09_POSTGRES_TEST_DSN
run_case TestUsageProvenancePostgresSchema USAGE_B_POSTGRES_TEST_DSN usage_b_provenance
run_case TestTokenBreakdownPostgresParity USAGE_B_POSTGRES_TEST_DSN usage_b_provenance_339
while read -r name allow database; do
  run_case "Test$name" SMART_ROUTER_POSTGRES_TEST_DSN "$database" "$allow"
done <<'CASES'
UsageExplicitBootstrapPostgres issue-507-stage2 smart_router_issue_507_stage2
MigrationOperationalPostgresAdvisoryLockAndTimeouts issue-507-stage4 smart_router_issue_507_stage4
MigrationDataJobPostgresDuplicateOrdinalIdempotent issue-740 smart_router_issue_740
MigrationDataJobPostgresOwnershipStaysOnAdvisorySession issue-746 smart_router_issue_746
UsageSchemaContractPostgresTextDefaults issue-720 smart_router_issue_720
UsageSchemaContractPostgresIndexes issue-713-indexes smart_router_issue_713_indexes
UsageSchemaContractPostgresFullStore issue-713 smart_router_issue_713
ReasoningTelemetryPostgresParity issue-571 smart_router_issue_571
ResponseAffinitySchema12PostgresUpgradeAndDown issue-665-affinity smart_router_issue_665
CASES
exit "$failed"
