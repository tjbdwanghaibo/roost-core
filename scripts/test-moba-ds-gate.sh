#!/usr/bin/env bash
# Compile the original mobads workload plus the opt-in Gate probe from this checkout.
# The root module already pins Gate/NATS dependencies. Do not mutate examples/go.mod.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
suite="$root/examples/genrecheck/mobads"
export GOWORK=off GOTELEMETRY=off
for x in git go python3 nats-server; do command -v "$x" >/dev/null || { echo "missing $x" >&2; exit 1; }; done
out=$(mktemp -d "${ROOST_MOBA_GATE_OUTPUT_PARENT:-${TMPDIR:-/tmp}}/moba-ds-gate.XXXXXX")
out=$(cd "$out" && pwd -P)
printf 'Run directory: %s\n' "$out"
cd "$root"
go test -mod=readonly -tags mobagate -c -o "$out/probe.test" "$suite"/*.go
python3 -B "$suite/run_gate.py" "$out"
