#!/usr/bin/env bash
# Invoke INSIDE the project's existing serial lock. No nested locks, downloads,
# production database access, battle recovery store or automatic evidence cleanup.
set -euo pipefail
repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
: "${ROOST_WORLDTBS_OUTPUT:?set a new retained output directory}"
out="$ROOST_WORLDTBS_OUTPUT"
if [[ -e "$out" ]]; then echo "output must be new: $out" >&2; exit 1; fi
if [[ "${ROOST_WORLDTBS_REAL:-0}" == 1 ]]; then
 : "${ROOST_DATAENGINE_IT_MONGO_URI:?local isolated Mongo replica-set URI required}"
fi
mkdir -p "$out"
export GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local GOWORK=off
export GOMAXPROCS="${GOMAXPROCS:-4}" GOFLAGS=-p=1 PYTHONDONTWRITEBYTECODE=1
export ROOST_WORLDTBS_DB="roost_worldtbs_it_${PPID}_$$"
export ROOST_WORLDTBS_WAL="$out/persistence"
cd "$repo"
go build -p=1 -o "$out/roost" ./codegen/cmd/roost
"$out/roost" project new worldtbs-owner-check -module example.com/worldtbs-owner-check -out "$out/project" -template game --skip-deps > "$out/generate.log" 2>&1
cd "$out/project"
go mod edit -replace "github.com/tjbdwanghaibo/roost-core=$repo"
"$out/roost" module add worldtbs_owner skillbook >> "$out/generate.log" 2>&1
modules_sh="$repo/scripts/testdata/genre-common/modules.sh"
bash "$modules_sh" verify "$out/roost" "$repo" "$out/module-verify.json" worldtbs worldtbs_owner skillbook | tee "$out/module-verify.log"
go test -mod=mod -race -count=1 -p=1 -parallel=1 -timeout 5m -v ./game/modules/worldtbsstate ./game/modules/worldowners ./game/modules/worldcampaign | tee "$out/module-race.log"
if [[ "${ROOST_WORLDTBS_MEMORY_CANDIDATES:-0}" == 1 ]]; then
 go test -mod=mod -race -tags=worldtbsmemorycandidate -count=1 -p=1 -parallel=1 -timeout 5m -v ./game/modules/worldtbsstate ./game/modules/worldowners ./game/modules/worldcampaign | tee "$out/module-memory-race.log"
fi
for source in "$repo"/scripts/testdata/worldtbs-owner/*_test.go; do
 destination="game/handler/$(basename "$source")"
 test ! -e "$destination"
 cp "$source" "$destination"
done
gofmt -w game/handler/*_test.go
go vet -mod=mod -p=1 ./...
go build -mod=mod -p=1 ./...
if [[ "${ROOST_WORLDTBS_REAL:-0}" == 1 ]]; then
 go test -mod=mod -race -c -p=1 -o "$out/worldtbs-owner.test" ./game/handler
 shasum -a 256 "$out/roost" "$out/worldtbs-owner.test" > "$out/binaries.sha256"
 "$out/worldtbs-owner.test" -test.count=1 -test.parallel=1 -test.timeout=5m -test.v -test.run '^TestWorldtbsOwnerReal' | tee "$out/real.log"
 passed="$(grep -c '^--- PASS: TestWorldtbsOwnerReal' "$out/real.log" || true)"
 if [[ "$passed" != 8 ]] || grep -q '^--- SKIP:' "$out/real.log"; then
  echo "expected 8 actual real-persistence passes and no skips, got $passed" >&2; exit 1
 fi
else
 echo 'REAL PERSISTENCE NOT RUN: generated-module build/race verification only.'
fi
if [[ "${ROOST_WORLDTBS_MEMORY_CANDIDATES:-0}" == 1 ]]; then
 go vet -mod=mod -tags=worldtbsmemorycandidate -p=1 ./...
 go build -mod=mod -tags=worldtbsmemorycandidate -p=1 ./...
 if [[ "${ROOST_WORLDTBS_REAL:-0}" == 1 ]]; then
  export ROOST_WORLDTBS_DB="${ROOST_WORLDTBS_DB}_memory"
  export ROOST_WORLDTBS_WAL="$out/persistence-memory"
  go test -mod=mod -race -tags=worldtbsmemorycandidate -c -p=1 -o "$out/worldtbs-owner-memory.test" ./game/handler
  shasum -a 256 "$out/worldtbs-owner-memory.test" >> "$out/binaries.sha256"
  "$out/worldtbs-owner-memory.test" -test.count=1 -test.parallel=1 -test.timeout=5m -test.v -test.run '^TestWorldtbsOwnerReal' | tee "$out/real-memory.log"
  passed="$(grep -c '^--- PASS: TestWorldtbsOwnerReal' "$out/real-memory.log" || true)"
  if [[ "$passed" != 8 ]] || grep -q '^--- SKIP:' "$out/real-memory.log"; then
   echo "expected 8 actual memory-candidate persistence passes and no skips, got $passed" >&2; exit 1
  fi
 fi
fi
"$out/roost" id check
"$out/roost" generate --check
printf 'retained generated project and evidence: %s\nisolated database prefix: %s\n' "$out" "$ROOST_WORLDTBS_DB"
