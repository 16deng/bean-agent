#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 3 || ! $2 =~ ^(red|green)$ ]]; then
    echo 'usage: bash run-one.sh COMMIT.tar red|green NEW_OUTPUT_DIR' >&2
    exit 2
fi

archive=$(realpath "$1")
expected=$2
mkdir -- "$3"
result=$(realpath "$3")
fixture=$(realpath "$(dirname -- "${BASH_SOURCE[0]}")/joint_knowledge_test.go")
work=$(mktemp -d /tmp/bean-k05-replay.XXXXXXXX)
trap 'rm -r -- "$work"' EXIT

git get-tar-commit-id <"$archive" >"$result/commit.txt"
TZ=Asia/Shanghai date --iso-8601=seconds >"$result/time.txt"
{
    sed -n 's/^PRETTY_NAME=//p' /etc/os-release
    uname -sr
    go version
    "${PG_BIN:-$(pg_config --bindir)}/postgres" --version
} >"$result/environment.txt"

tar -xf "$archive" -C "$work"
# Both paths written to the overlay are inside the ASCII mktemp directory.
mkdir -- "$work/.k05"
cp -- "$fixture" "$work/.k05/fixture.go"
printf '{"Replace":{"%s":"%s"}}\n' "$work/cmd/bean/k05_joint_knowledge_test.go" "$work/.k05/fixture.go" >"$work/.k05/overlay.json"

cd "$work"
export BEAN_K05_OUTPUT_DIR="$result"
status=0
sh scripts/test-postgres.sh go test -overlay="$work/.k05/overlay.json" -count=1 -v -timeout=4m \
    -run '^TestK05CheckedRetryReadsApprovedKnowledgeAndSignsCode$' ./cmd/bean >"$result/test.log" 2>&1 || status=$?
echo "$status" >"$result/go-test-exit.txt"
cat -- "$result/test.log"

if [[ $expected == red ]]; then
    [[ $status == 1 ]]
    grep -q 'started replacement in stored retry_running: HTTP 404 not_found' "$result/test.log"
    grep -q 'started replacement in stored retry_running: knowledge read failed: not_found' "$result/test.log"
    [[ ! -f "$result/signed-inspection.json" ]]
else
    [[ $status == 0 ]]
    grep -q 'started replacement in stored retry_running: HTTP 200' "$result/test.log"
    grep -q 'go_before=1 go_after=0 actor=main' "$result/test.log"
    [[ -s "$result/signed-inspection.json" ]]
fi
