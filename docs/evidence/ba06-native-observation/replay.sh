#!/usr/bin/env bash
set -euo pipefail
umask 077
here=$(cd "$(dirname "$0")" && pwd -P)
if [[ $# != 2 ]]; then
  printf '%s\n' 'usage: bash replay.sh CANDIDATE.tar NEW_OUTPUT_DIR' >&2
  exit 2
fi
archive=$(realpath "$1")
result_dir=$2
mkdir "$result_dir"
result_dir=$(realpath "$result_dir")
temp=$(mktemp -d /tmp/bean-native-cut.XXXXXXXX)
trap 'case "$temp" in /tmp/bean-native-cut.????????) rm -rf -- "$temp";; esac' EXIT
if [[ -z ${PG_BIN:-} ]]; then PG_BIN=$(pg_config --bindir); fi
export PG_BIN GOTOOLCHAIN=local GOTELEMETRY=off
expected=c9bbceed9f6d1acab10fa48d28e8c0c172e150a4
head=$(git get-tar-commit-id < "$archive")
[[ "$head" == "$expected" ]]
chosen=${QA_NATIVE_REAL_CODEX:-}
if [[ -z "$chosen" && -x "$HOME/.local/bin/codex" ]]; then chosen="$HOME/.local/bin/codex"; fi
if [[ -z "$chosen" ]]; then chosen=$(command -v codex); fi
real=$(readlink -f "$chosen")
python=$(readlink -f "$(command -v python3)")
[[ -x "$real" && -x "$python" ]]
test -f "${CODEX_HOME:-$HOME/.codex}/auth.json"
mkdir -p "$temp/source" "$temp/shim/bin" "$temp/shim/codex-resources"
tar xf "$archive" -C "$temp/source"
install_path=$(dirname "$(dirname "$real")")
if [[ -x "$install_path/codex-resources/bwrap" ]]; then
  ln -s "$install_path/codex-resources/bwrap" "$temp/shim/codex-resources/bwrap"
fi
ln -s "$python" "$temp/shim/bin/python3"
sed 's/\r$//' "$here/testdata/codex-proxy.py" > "$temp/shim/bin/codex"
chmod 700 "$temp/shim/bin/codex"
"$python" - "$temp/shim/bin/native-cut.json" "$real" "$result_dir" <<'PY'
import json,sys
from pathlib import Path
Path(sys.argv[1]).write_text(json.dumps({'real': sys.argv[2], 'output': sys.argv[3]}),encoding='utf-8')
PY
export QA_NATIVE_CUT_HEAD="$head" QA_NATIVE_CUT_OUTPUT="$result_dir" QA_NATIVE_CUT_BEAN="$temp/bean"
version=$("$real" --version)
export QA_NATIVE_CUT_VERSION="$version"
export PATH="$temp/shim/bin:$PATH"
{
  printf 'started=%s\nhead=%s\n' "$(date -Is)" "$head"
  sha256sum "$archive"
  uname -r
  go version
  "$PG_BIN/postgres" --version
  printf '%s\n' "$version"
} | tee "$result_dir/runtime.txt"
cd "$temp/source"
go build -mod=readonly -o "$QA_NATIVE_CUT_BEAN" ./cmd/bean
gofmt < "$here/testdata/native_cut_test.go" > "$temp/native_cut_test.go"
printf '{"Replace":{"%s":"%s"}}\n' "$PWD/cmd/bean/native_cut_overlay_test.go" "$temp/native_cut_test.go" > "$temp/overlay.json"
status=0
sh scripts/test-postgres.sh go test -count=1 -v -timeout=5m -overlay="$temp/overlay.json" -run '^TestRealWorkerRedThenOwnedSessionLoss$' ./cmd/bean 2>&1 | tee "$result_dir/test.log" || status=$?
printf 'finished=%s\ntest_exit=%s\n' "$(date -Is)" "$status" | tee -a "$result_dir/runtime.txt"
exit "$status"
