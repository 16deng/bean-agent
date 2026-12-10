#!/usr/bin/env bash
set -euo pipefail

if [[ ! -f go.mod ]]; then
  echo "SKIP Go product checks: no root go.mod"
  if [[ -n "${GITHUB_STEP_SUMMARY:-}" ]]; then
    echo "Go product checks were skipped because the root go.mod is absent." >> "$GITHUB_STEP_SUMMARY"
  fi
  exit 0
fi

go version
go build ./...
go vet ./...
go test -count=1 ./...
