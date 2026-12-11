#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 2 ]]; then
    echo 'usage: bash run-clean-checks.sh COMMIT.tar NEW_OUTPUT_DIR' >&2
    exit 2
fi

archive=$(realpath "$1")
mkdir -- "$2"
result=$(realpath "$2")
work=$(mktemp -d /tmp/bean-k05-check.XXXXXXXX)
trap 'rm -r -- "$work"' EXIT
git get-tar-commit-id <"$archive" >"$result/commit.txt"
TZ=Asia/Shanghai date --iso-8601=seconds >"$result/time.txt"
tar -xf "$archive" -C "$work"
cd "$work"

sh scripts/test-postgres.sh bash ci/check_go.sh |& tee "$result/ci-check-go.log"
sh scripts/test-postgres.sh go test -race -count=1 -v -timeout=4m \
    -run '^(TestOnlyRunningAttemptReadsPinnedKnowledge|TestApprovedKnowledgeIsAnExactSnapshot|TestKnowledgeRequiresBoundBytes|TestKnowledgeDoesNotForwardArbitraryErrorText)$' \
    ./cmd/bean ./internal/client |& tee "$result/knowledge-race.log"
