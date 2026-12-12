#!/usr/bin/env bash
# Run from any working directory. The two network tests bind localhost only.
# A fresh output directory holds both real report exports and the per-seat logs.
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
out="$(mktemp -d "${TMPDIR:-/tmp}/roost-genre-check.XXXXXX")"
out="$(cd "$out" && pwd)"
export ROOST_REPORT_OUT="$out" GOWORK=off
printf 'Output: %s\n' "$out"
cd "$repo"
bash scripts/test-genre-report-rules.sh | tee "$out/producers.log"
for name in auto-chess card-rpg; do
  cmp "$out/$name.json" "examples/genrecheck/reportplayer/testdata/$name.json" || {
    echo "Fresh $name report differs from the checked-in example. Review the producer or update the example intentionally." >&2; exit 1;
  }
done
go test -count=1 ./gameplay/battlereport
node --test examples/genrecheck/reportplayer/player.test.mjs
cd examples
go test -count=1 -v ./genrecheck/reportplayer | tee "$out/playback.log"
# Sequential to avoid one workload contending with the other. No -race for timing.
for suite in mmofight mobads; do
  go test -count=1 -v "./genrecheck/$suite" | tee "$out/$suite.log"
done
printf 'Reports and raw local measurements: %s\n' "$out"
