#!/usr/bin/env bash
set -euo pipefail
umask 077

candidate=75eb365648e4500e378ac3c116d902e0c53e5adb
joint=508dfec4d2b70229037f64528a014088e9931a19
if [[ $# != 3 || $(uname -s) != Linux ]]; then
    echo 'usage on Linux: bash replay.sh REPOSITORY SOURCE_OBJECT NEW_OUTPUT_DIR' >&2
    exit 2
fi
repo=$(realpath "$1")
object=$2
if [[ $object != "$candidate" && $object != "$joint" ]]; then
    echo 'source object does not match the published BA-06 candidate or joint tree' >&2
    exit 2
fi
git -C "$repo" cat-file -e "$object"
command -v codex >/dev/null
fixture=$(realpath "$(dirname -- "${BASH_SOURCE[0]}")/native_resume_test.go")
mkdir -- "$3"
out=$(realpath "$3")
work=$(mktemp -d /tmp/bean-ba06-native.XXXXXXXX)
trap 'rm -r -- "$work"' EXIT

git -C "$repo" archive "$object" | tar -x -C "$work"
mkdir -- "$work/.ba06"
cp -- "$fixture" "$work/.ba06/fixture.go"
printf '{"Replace":{"%s":"%s"}}\n' "$work/cmd/bean/ba06_native_resume_probe_test.go" "$work/.ba06/fixture.go" >"$work/.ba06/overlay.json"
{
    printf 'source_object=%s\n' "$object"
    printf 'object_type=%s\n' "$(git -C "$repo" cat-file -t "$object")"
    TZ=Asia/Shanghai date --iso-8601=seconds
    sed -n 's/^PRETTY_NAME=//p' /etc/os-release
    uname -sr
    go version
    codex --version
    "${PG_BIN:-$(pg_config --bindir)}/postgres" --version
} >"$out/provenance.txt"

cd "$work"
export BEAN_TEST_LIVE_RETRY=1 BEAN_TEST_EVIDENCE_DIR="$out"
if ! sh scripts/test-postgres.sh go test -overlay="$work/.ba06/overlay.json" -count=1 -v -timeout=12m \
    -run '^TestRealCheckedRetryCoding$' ./cmd/bean >"$out/native.log" 2>&1; then
    echo 'Native replay failed. See native.log in the private output directory.' >&2
    exit 1
fi
grep -q '^--- PASS: TestRealCheckedRetryCoding' "$out/native.log"
[[ -s "$out/observations.json" ]]
if [[ $object == "$joint" ]]; then
    sh scripts/test-postgres.sh go test -count=1 -v -timeout=4m \
        -run '^Test(ArchivedVersionsHTTP|ListLateCLIWalksArchive|DiscussionOpensExactArchivedCode|RetiredCodingResultIsOnlyArchived|ArchivedVersions|ArchiveRequiresBoundBytes)$' \
        ./cmd/bean ./internal/client >"$out/archive.log" 2>&1
    for test in ArchivedVersionsHTTP ListLateCLIWalksArchive DiscussionOpensExactArchivedCode \
        RetiredCodingResultIsOnlyArchived ArchivedVersions ArchiveRequiresBoundBytes; do
        grep -q "^--- PASS: Test$test (" "$out/archive.log"
    done
fi
printf 'PASS %s\n' "$object"
cat -- "$out/observations.json"
