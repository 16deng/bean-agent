#!/bin/sh
# Run one command inside a new PostgreSQL cluster with a private Unix socket.
set -eu
if [ "$#" -eq 0 ]; then echo "usage: sh scripts/test-postgres.sh COMMAND [ARG...]" >&2; exit 2; fi
bin=${PG_BIN:-}
if [ -z "$bin" ]; then bin=$(pg_config --bindir); fi
root=$(mktemp -d /tmp/bean-test-pg.XXXXXXXX)
finish() {
    if [ -f "$root/db/postmaster.pid" ]; then "$bin/pg_ctl" -D "$root/db" -m fast -w stop >/dev/null || return; fi
    case "$root" in /tmp/bean-test-pg.????????) rm -rf -- "$root";; esac
}
trap finish EXIT
trap 'exit 1' INT TERM HUP
mkdir -m 700 "$root/sock"
"$bin/initdb" -D "$root/db" --no-locale -E UTF8 -A trust -U bean_fixture >"$root/init.log"
"$bin/pg_ctl" -D "$root/db" -l "$root/postgres.log" -o "-c listen_addresses='' -k '$root/sock' -p 54812" -w start >/dev/null
export BEAN_TEST_DATABASE_URL="postgres://bean_fixture@/postgres?host=$root/sock&port=54812&sslmode=disable"
"$@"
