#!/usr/bin/env bash
set -euo pipefail

if (( $# > 1 )) || [[ $# -eq 1 && ${1-} != --postgres ]]; then
  echo "usage: bash ci/check_go.sh [--postgres]" >&2
  exit 2
fi

if [[ ! -f go.mod ]]; then
  if (( $# == 1 )); then
    echo "ERROR Go product checks (--postgres): no root go.mod" >&2
    exit 1
  fi
  echo "SKIP Go product checks: no root go.mod"
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    echo "Go product checks were skipped because the root go.mod is absent." >> "$GITHUB_STEP_SUMMARY"
  fi
  exit 0
fi

go version
go build ./...
go vet ./...

if (( $# == 1 )); then
  exec sh scripts/test-postgres.sh python3 ci/postgres_go.py
fi

go test -count=1 ./...
