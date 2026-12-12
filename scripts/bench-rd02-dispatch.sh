#!/bin/sh
# Start and verify a fresh loopback-only cluster for the opt-in baseline test.
set -eu
if [ "$#" -eq 0 ]; then
    echo "usage: sh scripts/bench-rd02-dispatch.sh COMMAND [ARG...]" >&2
    exit 2
fi
umask 077
bin=${PG_BIN:-}
if [ -z "$bin" ]; then bin=$(pg_config --bindir); fi
root=$(mktemp -d "${TMPDIR:-/tmp}/bean-rd02-bench.XXXXXXXX")
root=$(cd "$root" && pwd -P)
finish() {
    if [ -f "$root/db/postmaster.pid" ]; then
        "$bin/pg_ctl" -D "$root/db" -m fast -w stop >/dev/null || return
    fi
    case "${root##*/}" in bean-rd02-bench.????????) rm -rf -- "$root";; esac
}
trap finish EXIT
trap 'exit 1' INT TERM HUP
port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1])')
password=$(python3 -c 'import secrets; print(secrets.token_hex(24))')
printf '%s\n' "$password" >"$root/password"
"$bin/initdb" -D "$root/db" --no-locale -E UTF8 --auth=scram-sha-256 -U bean_fixture --pwfile="$root/password" >"$root/init.log"
if ! "$bin/pg_ctl" -D "$root/db" -l "$root/postgres.log" \
        -o "-c listen_addresses=127.0.0.1 -c unix_socket_directories='' -p $port" -w start >/dev/null; then
    echo "Could not start a private RD-02 benchmark database" >&2
    exit 1
fi
rm -f "$root/password"
export BEAN_BENCH_RD02_DISPATCH=1 BEAN_BENCH_RD02_CLUSTER="$root"
export BEAN_TEST_DATABASE_URL="postgres://bean_fixture:$password@127.0.0.1:$port/postgres?sslmode=disable"
"$@"
