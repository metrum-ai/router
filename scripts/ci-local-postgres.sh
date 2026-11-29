#!/usr/bin/env bash
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

# Run the dedicated PostgreSQL step from .github/workflows/ci.yml on a private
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
  if [[ -x $candidate/postgres && -x $candidate/initdb && -x $candidate/pg_ctl ]] &&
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
export ROUTER_TEST_PG_DSN="host=$cluster port=5432 user=router_ci dbname=postgres sslmode=disable"
go test ./internal/router -run '^TestAutomaticContainmentPostgresNotifiesBetweenServicesAndPersistsOnRestart$' -count=1 -v
