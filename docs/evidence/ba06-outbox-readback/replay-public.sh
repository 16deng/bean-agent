#!/usr/bin/env bash
set -euo pipefail
evidence=$(cd "$(dirname "$0")" && pwd -P)
repo=$(cd "$1" && pwd -P)
selection="$2"
chosen_mode=${3:-all}
case "$selection" in
  a) expected=6c0373c5e9f7a711c3120b0fcd968c434f7e9b21 ;;
  merge) expected=191274f7c9cda19c8c4bd6556af8cfd273b4142f ;;
  *) exit 2 ;;
esac
case "$chosen_mode" in all|io) ;; *) exit 2 ;; esac
archive=$(mktemp)
git -C "$repo" archive --format=tar --output="$archive" "$expected"
label="public-$selection-$chosen_mode"
timeline=$(mktemp)
logs=$(mktemp -d)
printf 'Replay logs: %s\n' "$logs"
stamp() { printf '%s %s\n' "$(date -Iseconds)" "$*" | tee -a "$timeline"; }
test "$(git get-tar-commit-id < "$archive")" = "$expected"
: > "$timeline"
stamp "start $label $expected"
trap 'replacement_status=$?; stamp "finish $label exit=$replacement_status"; exit "$replacement_status"' EXIT
work=$(mktemp -d /tmp/bean-pr22-public-integrated.XXXXXXXX)
mkdir "$work/src" "$work/fixture-bin" "$work/codex-home"
tar -xf "$archive" -C "$work/src"
printf '{}\n' > "$work/codex-home/auth.json"
export CGO_ENABLED=1
export GORACE=atexit_sleep_ms=0
export BEAN_PR22_FIXTURE_BIN="$work/fixture-bin"
export BEAN_PR22_FIXTURE_HOME="$work/codex-home"
unset BEAN_TEST_LIVE_CODING BEAN_TEST_KNOWLEDGE BEAN_QA_OUTBOX_FAULT BEAN_QA_OUTBOX_TRACE
python_bin=$(command -v python3)
{ printf '#!%s\n' "$python_bin"; tail -n +2 "$evidence/codex-fixture.py"; } > "$work/fixture-bin/codex"
chmod 700 "$work/fixture-bin/codex"
cd "$work/src"
python3 "$evidence/make-overlay.py" "$PWD" "$evidence" "$work"
python3 - "$work/test.json" "$PWD" "$evidence/launcher_probe_test.go" <<'PY'
import json
import pathlib
import sys
f = pathlib.Path(sys.argv[1])
m = json.loads(f.read_text())
m["Replace"][f"{sys.argv[2]}/cmd/bean/launcher_probe_test.go"] = sys.argv[3]
f.write_text(json.dumps(m))
PY
for mode in ordinary race; do
    stamp "start launcher and outbox $mode"
    flags=()
    if [[ "$mode" == race ]]; then flags=(-race); fi
    export BEAN_QA_NORMAL_BIN="$work/bean-$mode"
    export BEAN_PR22_CANDIDATE_BIN="$BEAN_QA_NORMAL_BIN"
    export BEAN_QA_INJECTED_BIN="$work/bean-injected-$mode"
    go build -mod=readonly -trimpath "${flags[@]}" -o "$BEAN_QA_NORMAL_BIN" ./cmd/bean
    go build -mod=readonly -trimpath "${flags[@]}" -overlay="$work/build.json" -o "$BEAN_QA_INJECTED_BIN" ./cmd/bean
    if [[ "$chosen_mode" == io ]]; then
        chosen='^(TestLauncherLocalOutboxIOBoundary|TestUnverifiedPendingOutboxStaysLocal)$'
    else
        chosen='^(TestMergedLauncherBoundary|TestLauncherLocalOutboxIOBoundary|TestUnverifiedPendingOutboxStaysLocal)$'
    fi
    sh scripts/test-postgres.sh go test -v -count=1 "${flags[@]}" -overlay="$work/test.json" -run "$chosen" ./cmd/bean 2>&1 |
        tee "$logs/$label-launchers-$mode.log"
    stamp "finish launcher and outbox $mode"
done
if [[ "$chosen_mode" == io ]]; then exit 0; fi
stamp "start full ordinary"
sh scripts/test-postgres.sh bash ci/check_go.sh 2>&1 | tee "$logs/$label-full.log"
stamp "finish full ordinary"
stamp "start full race"
sh scripts/test-postgres.sh go test -race -count=1 ./... 2>&1 | tee "$logs/$label-full-race.log"
stamp "finish full race"