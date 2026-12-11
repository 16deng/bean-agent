#!/usr/bin/env bash
set -euo pipefail
umask 077

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ]; then
  printf '%s\n' 'usage: bash replay.sh CANDIDATE_TAR NEW_OUTPUT_DIRECTORY [all|audit|failures]' >&2
  exit 2
fi
case "$(uname -s)" in
  Linux) ;;
  *) printf '%s\n' 'The native session adapter requires Linux.' >&2; exit 2 ;;
esac

fixtures=$(cd "$(dirname "$0")/testdata" && pwd -P)
head=ede5b8d2830460c4a2b770a756183833cf6c6da7
archive=$1
output=$2
mode=all
if [ "$#" -eq 3 ]; then mode=$3; fi
test "$(git get-tar-commit-id < "$archive")" = "$head"

mkdir "$output"
output=$(cd "$output" && pwd -P)
mkdir "$output/source" "$output/positive" "$output/negative"
tar -xf "$archive" -C "$output/source"
python3 - "$output" "$fixtures" <<'PY'
import json
import sys
from pathlib import Path

output = Path(sys.argv[1])
fixtures = Path(sys.argv[2])
cmd = output / "source/cmd/bean"
test = cmd / "coding_test.go"
content = test.read_text(encoding="utf-8")
anchor = '\tt.Logf("control receipts seen by the loss fixture:'
if content.count(anchor) != 1:
    raise SystemExit("cannot locate the assertion point in exact candidate")
adjusted = output / "coding_test.go"
adjusted.write_text(
    content.replace(anchor, '\tcheckUnselectedData(t, c, db, f.root, raw, report)\n' + anchor),
    encoding="utf-8",
)
files = {
    str(test): str(adjusted),
    str(cmd / "qa_failures_test.go"): str(fixtures / "live_failures.go"),
    str(cmd / "qa_check_data_test.go"): str(fixtures / "check_data_test.go"),
}
(output / "overlay.json").write_text(json.dumps({"Replace": files}), encoding="utf-8")
PY

cd "$output/source"
audit() {
  BEAN_TEST_LIVE_CODING=1 BEAN_TEST_DROP_RESULT_REPLY=1 BEAN_TEST_KNOWLEDGE=1 \
    BEAN_TEST_EVIDENCE_DIR="$output/positive" \
    sh scripts/test-postgres.sh go test -overlay="$output/overlay.json" -count=1 -v \
      -timeout=8m -run '^TestRealCodingTrial$' ./cmd/bean | tee "$output/audit.log"
}
failures() {
  BEAN_QA_REAL_FAILS=1 BEAN_QA_EVIDENCE="$output/negative" \
    sh scripts/test-postgres.sh go test -overlay="$output/overlay.json" -count=1 -v \
      -timeout=15m -run '^TestIndependentLiveFailures$' ./cmd/bean | tee "$output/negative.log"
}
case "$mode" in
  all) audit; failures ;;
  audit) audit ;;
  failures) failures ;;
  *) printf '%s\n' 'Choose all, audit or failures.' >&2; exit 2 ;;
esac
