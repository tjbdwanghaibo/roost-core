#!/usr/bin/env bash
# Fresh generated business consumer. Only connects to a NATS child owned by this run.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
fixture="$root/scripts/testdata/fps-gate-rounds"
export GOWORK=off GOPROXY=off GOTOOLCHAIN=local GOMAXPROCS="${GOMAXPROCS:-3}" GOTELEMETRY=off
for x in go protoc python3 nats-server; do command -v "$x" >/dev/null || { echo "missing $x" >&2; exit 1; }; done
export GOCACHE="$(go env GOCACHE)"
out=$(mktemp -d "${ROOST_FPS_ROUNDS_OUTPUT_PARENT:-${TMPDIR:-/tmp}}/fps-gate-rounds.XXXXXX")
out=$(cd "$out" && pwd -P)
echo "Generated consumer, binaries and loopback evidence: $out"
export GOMODCACHE="$(go env GOMODCACHE)"
mkdir "$out/home" "$out/bin" "$out/tmp"
export HOME="$out/home" PATH="$out/bin:$PATH" TMPDIR="$out/tmp"
cd "$root"
go build -mod=readonly -o "$out/bin/roost" ./codegen/cmd/roost
roost project new fps-gate-rounds -module example.com/fps-gate-rounds -out "$out/project" -template game --skip-deps >"$out/generate.log" 2>&1
cd "$out/project"
core=github.com/tjbdwanghaibo/roost-core
go mod edit -replace "$core=$root"
cp "$root/scripts/testdata/route-protocol-fixture/protocol/def/session_route.go" protocol/def/
roost module add room bag >>"$out/generate.log" 2>&1
export FPS_ROUNDS_MAP="$root/service/fpsroom/testdata/authority-lane"
actual=$(go list -mod=readonly -m -f '{{.Dir}}' "$core")
[[ $(cd "$actual" && pwd -P) == "$root" ]] || { echo "wrong core: $actual" >&2; exit 1; }
for template in "$fixture"/*_test.go.tmpl; do cp "$template" "game/handler/$(basename "$template" .tmpl)"; done
go test -mod=readonly -c -o "$out/bin/check.test" ./game/handler
go version -m "$out/bin/check.test" > "$out/buildinfo.log"
python3 -B "$fixture/private-nats.py" "$out" | tee "$out/check.log"
grep -q '^--- PASS: TestGeneratedGateGameReconnect ' "$out/check.log"
grep -q '^--- PASS: TestGeneratedGateFPSRounds ' "$out/check.log"
grep -q '^--- PASS: TestGeneratedGateFPSReservedRounds ' "$out/check.log"
grep -q '^--- PASS: TestGeneratedGateFPSRoomCapacityCode ' "$out/check.log"
grep -q '^--- PASS: TestGeneratedGateFPSReuse ' "$out/check.log"
if grep -Eq '^[[:space:]]*--- SKIP:' "$out/check.log"; then exit 1; fi
