#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
    echo 'usage: bash replay.sh NEW_OUTPUT_DIRECTORY' >&2
    exit 2
fi

here=$(cd "$(dirname "$0")" && pwd -P)
out=$(realpath -m -- "$1")
mkdir -- "$out" "$out/artifacts"
work=$(mktemp -d /tmp/bean-ba08-overlay.XXXXXXXX)
cleanup() {
    case "$work" in /tmp/bean-ba08-overlay.????????) rm -rf -- "$work";; esac
}
trap cleanup EXIT

master=fb29fa7b4be312e3a2ba02c727cae0e60e53ebfb
handoff=156d49923bceb849d8179b42e3a74b5bafe24d8e
expected_tree=0ec8fdb5dc35d07e043985c72ccc205b0bc6a20b
objects="$work/objects.git"
source="$work/source"
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
export GOENV=off GOFLAGS= GOWORK=off GOTOOLCHAIN=local GOTELEMETRY=off GOPROXY=off GOSUMDB=off CGO_ENABLED=1
export GORACE=atexit_sleep_ms=0
export BEAN_BA08_EVIDENCE_DIR="$out/artifacts"

source_git() {
    git --git-dir "$objects" --work-tree "$source" -c core.autocrlf=false -c core.eol=lf -c core.filemode=true "$@"
}

mkdir "$source"
{
    go version
    PG_BIN=${PG_BIN:-$(pg_config --bindir)}
    export PG_BIN
    "$PG_BIN/pg_ctl" --version
    git init --quiet --bare --object-format=sha1 "$objects"
    git --git-dir "$objects" -c credential.helper= fetch --quiet --no-tags --no-recurse-submodules \
        https://github.com/16deng/bean-agent.git "$master" "$handoff"
    tree=$(git --git-dir "$objects" merge-tree --write-tree "$master" "$handoff")
    printf 'master=%s\npr_36=%s\ntree=%s\n' "$master" "$handoff" "$tree"
    test "$tree" = "$expected_tree"
    source_git read-tree "$tree"
    source_git checkout-index --all --force
    (cd "$here" && sha256sum testdata/same_run_test.go replay.sh)
} > "$out/environment.log" 2>&1
cat "$out/environment.log"

cp -- "$here/testdata/same_run_test.go" "$work/same_run_test.go"
printf '{"Replace":{"%s/cmd/bean/ba08_samerun_overlay_test.go":"%s/same_run_test.go"}}\n' "$source" "$work" > "$work/overlay.json"
cd "$source"

status=0
sh scripts/test-postgres.sh go test -mod=readonly -overlay "$work/overlay.json" -race -count=1 -v \
    -run '^TestKnowledgeSurvivesMainHandoff$' ./cmd/bean 2>&1 | tee "$out/race.log" || status=$?

if ! source_git diff --quiet || [[ -n $(source_git ls-files --others) ]]; then
    echo 'candidate files changed during the test' | tee -a "$out/race.log" >&2
    status=1
fi
if (( status == 0 )) && ! grep -q '^--- PASS: TestKnowledgeSurvivesMainHandoff ' "$out/race.log"; then
    echo 'the joint test did not report PASS' | tee -a "$out/race.log" >&2
    status=1
fi
(
    cd "$out"
    sha256sum environment.log race.log
    find artifacts -type f -print0 | sort -z | xargs -0r sha256sum --
) > "$out/SHA256SUMS"
exit "$status"
