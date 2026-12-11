#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd -P)
repo=$(cd "$1" && pwd -P)
mode=${2:-all}
if [[ "$mode" != all && "$mode" != io ]]; then
    printf 'usage: bash replay.sh REPO [all|io]\n' >&2
    exit 2
fi
before=c9bbceed9f6d1acab10fa48d28e8c0c172e150a4
after=f138891244ad3fb01afd2e74bc3e594b7d018934
master=8de98e6b3fd5673d505fd467d80722c8ea723344
current=0ecbe836ed8f9acfe58278e53d79c9de75d44023
preview=$(git -C "$repo" merge-tree --write-tree "$master" "$after")
latest=$(git -C "$repo" merge-tree --write-tree "$current" "$after")
test "$preview" = 53fea291840d573a410e978c8e79a860ede18d56
test "$latest" = 532f4c64d15a425caaea8e2fd94b330f47a5e636
test "$(git -C "$repo" diff --name-only "$current...$after" | wc -l)" -eq 8
git -C "$repo" diff --check "$current...$after"

work=$(mktemp -d)
mkdir -p "$work/before" "$work/after" "$work/preview" "$work/latest" "$work/fixture/bin" "$work/fixture/home"
git -C "$repo" archive "$before" | tar -xf - -C "$work/before"
git -C "$repo" archive "$after" | tar -xf - -C "$work/after"
git -C "$repo" archive "$preview" | tar -xf - -C "$work/preview"
git -C "$repo" archive "$latest" | tar -xf - -C "$work/latest"
printf '{}\n' > "$work/fixture/home/auth.json"
python_bin=$(command -v python3)
{ printf '#!%s\n' "$python_bin"; tail -n +2 "$here/codex-fixture.py"; } > "$work/fixture/bin/codex"
chmod 700 "$work/fixture/bin/codex"
gofmt < "$here/launcher_probe_test.go" > "$work/launcher_probe_test.go"
export CGO_ENABLED=1 GORACE=atexit_sleep_ms=0
export BEAN_PR22_FIXTURE_BIN="$work/fixture/bin" BEAN_PR22_FIXTURE_HOME="$work/fixture/home"
unset BEAN_TEST_LIVE_CODING BEAN_TEST_KNOWLEDGE BEAN_QA_OUTBOX_FAULT BEAN_QA_OUTBOX_TRACE

disk_probe() {
    local src="$1" label="$2" tests="$3"
    shift 3
    local overlay="$work/overlay-$label"
    mkdir "$overlay"
    (
        cd "$src"
        python3 "$here/make-overlay.py" "$src" "$here" "$overlay" &&
        go build -mod=readonly -trimpath "$@" -o "$overlay/bean" ./cmd/bean &&
        go build -mod=readonly -trimpath "$@" -overlay="$overlay/build.json" -o "$overlay/bean-injected" ./cmd/bean &&
        BEAN_QA_NORMAL_BIN="$overlay/bean" BEAN_QA_INJECTED_BIN="$overlay/bean-injected" \
            sh scripts/test-postgres.sh go test -count=1 -v "$@" -overlay="$overlay/test.json" -run "$tests" ./cmd/bean
    ) 2>&1 | tee "$work/$label.log"
}

if disk_probe "$work/before" before '^TestLauncherLocalOutboxIOBoundary$'; then
    printf 'The old commit unexpectedly passed its post-write EIO assertion.\n' >&2
    exit 1
fi
python3 - "$work/before.log" <<'PY'
import pathlib
import sys
log = pathlib.Path(sys.argv[1]).read_text()
assert "fault=durable-read-eio state=needs_check trace[start complete publish lost]=[1 0 0 1]" in log
assert "FAIL: TestLauncherLocalOutboxIOBoundary/durable-read-eio" in log
assert "PASS: TestLauncherLocalOutboxIOBoundary/partial-save-eio" in log
PY

cases='^(TestLauncherLocalOutboxIOBoundary|TestUnverifiedPendingOutboxStaysLocal)$'
disk_probe "$work/after" after-ordinary "$cases"
disk_probe "$work/after" after-race "$cases" -race
disk_probe "$work/preview" preview-ordinary "$cases"

if [[ "$mode" == all ]]; then
    latest_cases='^(TestLauncherLocalOutboxIOBoundary|TestUnverifiedPendingOutboxStaysLocal|TestLostCodingAttemptNeedsCheck|TestRetrySavedCodingResult|TestReviewOwnerWorkflow|TestReworkPreservesIssueAndExactVersions|TestMainHandoffCLI)$'
    disk_probe "$work/latest" latest-race "$latest_cases" -race

    launcher() {
        local src="$1" label="$2"
        shift 2
        (
            cd "$src"
            export BEAN_PR22_CANDIDATE_BIN="$work/bean-$label"
            go build -mod=readonly -trimpath "$@" -o "$BEAN_PR22_CANDIDATE_BIN" ./cmd/bean
            printf '{"Replace":{"%s":"%s"}}\n' "$PWD/cmd/bean/launcher_probe_test.go" "$work/launcher_probe_test.go" > "$work/$label.json"
            sh scripts/test-postgres.sh go test -count=1 -v "$@" -overlay="$work/$label.json" -run '^TestMergedLauncherBoundary$' ./cmd/bean
        )
    }

    (
        cd "$work/after"
        launcher "$work/after" seven-ordinary
        launcher "$work/after" seven-race -race
        go test -race -count=20 ./internal/outbox ./internal/client ./internal/live
        sh scripts/test-postgres.sh bash ci/check_go.sh
        sh scripts/test-postgres.sh go test -race -count=1 ./...
    )
    (
        cd "$work/preview"
        launcher "$work/preview" preview-seven
        sh scripts/test-postgres.sh go test -race -count=1 -v \
            -run '^(TestLostCodingAttemptNeedsCheck|TestRetrySavedCodingResult|TestReworkPreservesIssueAndExactVersions|TestReviewOwnerWorkflow)$' ./cmd/bean
        sh scripts/test-postgres.sh bash ci/check_go.sh
        sh scripts/test-postgres.sh go test -race -count=1 ./...
    )
fi
printf 'Replay output directory: %s\n' "$work"
