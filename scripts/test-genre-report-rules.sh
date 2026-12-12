#!/usr/bin/env bash
# Test the same rule sources and export fixtures as the full generated consumers,
# without generating the DAO/Nest scaffolding. Optional: ROOST_REPORT_OUT=/existing/dir.
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
if [[ -n "${ROOST_REPORT_OUT:-}" ]]; then
  ROOST_REPORT_OUT="$(cd -- "$ROOST_REPORT_OUT" && pwd -P)"
  export ROOST_REPORT_OUT
fi
work="$(mktemp -d "${TMPDIR:-/tmp}/roost-genre-reports.XXXXXX")"
trap 'rm -rf "$work"' EXIT
cd "$repo"
export GOWORK=off
for genre in auto-chess card-rpg; do
  case "$genre" in
    auto-chess) names=(rules state match report_test);;
    card-rpg) names=(catalog profile battle report_test);;
  esac
  mkdir "$work/$genre"
  for name in "${names[@]}"; do cp "scripts/testdata/$genre/$name.go.txt" "$work/$genre/$name.go"; done
  go test -count=1 -v -run 'ReportProduction$' "$work/$genre/"*.go
done
