#!/usr/bin/env bash
# DL1 acceptance. Run from any directory; never install dependencies or start Docker.
set -euo pipefail

usage() {
  cat <<'EOF'
Usage: scripts/test-relay-delivery.sh [offline|go|ts|dotnet|real|r3|recovery|seats|interop]
  offline (default)  Go DL1 unit tests (Lobby: memory), TS and .NET offline SDK tests.
  go | ts | dotnet   Run just one offline component. No npm install or online restore.
  real              Run the following four suites serially, not the offline tests again:
    r3              Private loopback File/R3 leader-loss and cold-restart store test.
    recovery        Independent Relay takeover with three NATS processes, Redis and etcd.
    seats           Real TCP per-seat legacy/session matrix, slow seat, replay and isolation.
    interop         Build and run Go, TS and C# peers together, including the pinned old SDK.
  ROOST_RELAY_DELIVERY_REAL=1 with no arguments selects real. No shared service URL needed.
  Dependencies: cached Go modules; TS needs Node >=22 and client/ts/node_modules;
  C# needs the .NET 10 SDK/runtime and offline netstandard2.1 references. real also needs
  nats-server (>=2.12.1), curl, etcd, redis-server, Python 3 and Git history for the old SDK.
  Missing dependencies are NOT a pass. Run the individual commands for available components.
EOF
}
fail() { printf 'DL1 FAIL: %s\n' "$*" >&2; exit 1; }
missing() { printf 'DL1 NOT RUN: %s\n' "$*" >&2; return 2; }
need() { local cmd; for cmd do command -v "$cmd" >/dev/null || { missing "missing command: $cmd"; return 2; }; done; }

[[ $# -le 1 ]] || { usage >&2; exit 2; }
mode=${1:-offline}
if [[ $# == 0 && ${ROOST_RELAY_DELIVERY_REAL:-0} == 1 ]]; then mode=real; fi
case $mode in -h|--help|help) usage; exit 0;; offline|go|ts|dotnet|real|r3|recovery|seats|interop) ;; *) usage >&2; exit 2;; esac
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$root"
work=$(mktemp -d "${TMPDIR:-/tmp}/roost-dl1.XXXXXX")
ts_out=''
cleanup() { if [[ -n $ts_out ]]; then rm -rf -- "$ts_out"; fi; rm -rf -- "$work"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
export GOWORK=off GOTOOLCHAIN=local GOPROXY=off GONOPROXY=none GOFLAGS=-mod=readonly
export DOTNET_NOLOGO=1 DOTNET_CLI_TELEMETRY_OPTOUT=1 DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE=true

# One package per command. go test can exit zero after a filter typo, no tests, or t.Skip.
checked_go() {
  local expected=$1 name; shift
  "$@" | tee "$work/go.log"
  if grep -Eq '^[[:space:]]*--- SKIP:' "$work/go.log"; then fail "unexpected Go SKIP: ${*: -1}"; fi
  grep -qx PASS "$work/go.log" || fail "no package PASS: ${*: -1}"
  for name in $expected; do
    grep -Eq "^[[:space:]]*--- PASS: $name [(]" "$work/go.log" || fail "no PASS: $name"
  done
}

# Take all test functions from the named DL1 files, not similarly named integration/Redis tests.
# Lobby's backend helper always registers both variants: select (and require PASS for) memory here.
unit_files() {
  local pkg=$1 backend=$2 names pattern expected file files=(); shift 2
  # A glob also matches integration-tagged files; those are not compiled here and have their own runner.
  for file do
    [[ $(head -n 1 "$file") == '//go:build integration'* ]] || files+=("$file")
  done
  names=$(sed -nE 's/^func (Test[A-Za-z0-9_]+)\(.*/\1/p' "${files[@]}")
  [[ -n $names ]] || fail "no tests found in $*"
  pattern="^($(printf '%s\n' "$names" | paste -sd '|' -))$"
  expected=$names
  if [[ -n $backend ]]; then
    pattern="$pattern/^$backend\$"
    expected=$(printf '%s\n' "$names" | sed "s|\$|/$backend|")
  fi
  checked_go "$expected" go test -count=1 -v -run "$pattern" "$pkg"
}
go_units() {
  need go
  checked_go 'TestRelayProtocolGolden TestDeliveryProtocolGolden TestDeliveryChunkGolden' go test -count=1 -v ./client/wire
  checked_go TestLegacyTokenBytesAndDeliveryClaims go test -count=1 -v ./service/relay/token
  unit_files ./client/relay '' client/relay/*delivery*_test.go
  unit_files ./service/relay '' service/relay/*delivery*_test.go
  unit_files ./service/lobby memory service/lobby/delivery_test.go service/lobby/delivery_leave_test.go
  checked_go 'TestPolicyDigestBindsSemanticsNotMapIteration TestDeliveryStoreMemoryContract' go test -count=1 -v ./service/relay/delivery
  unit_files ./wiring/relay '' wiring/relay/delivery_config_test.go wiring/relay/delivery_leave_test.go
}

ts_ready() {
  need node || return 2
  node -e 'process.exit(Number(process.versions.node.split(".")[0]) >= 22 ? 0 : 1)' || { missing 'Node >=22 required'; return 2; }
  [[ -x client/ts/node_modules/.bin/tsc ]] || { missing 'TS offline dependencies missing (client/ts/node_modules/.bin/tsc)'; return 2; }
}
ts_tests() {
  # peer.ts locates client/spec relative to compiled test/. Use a fresh sibling of dist-test:
  # stale JS never counts, module resolution and the path to the real golden files stay correct.
  ts_out=$(mktemp -d "$root/client/ts/.dl1-tests.XXXXXX")
  client/ts/node_modules/.bin/tsc -p client/ts/tsconfig.test.json --outDir "$ts_out"
  local files=("$ts_out/test/golden.test.js" "$ts_out/test/"delivery*.test.js) file
  for file in delivery-codec delivery-client delivery-chunks delivery-outbox; do
    [[ -f $ts_out/test/$file.test.js ]] || fail "missing TS suite $file"
  done
  node --test --test-concurrency=1 --test-reporter=tap "${files[@]}" | tee "$work/ts.tap"
  grep -Eq '^# pass [1-9][0-9]*$' "$work/ts.tap" || fail 'no passing TS tests'
  grep -qx '# skipped 0' "$work/ts.tap" || fail 'unexpected TS skip'
  grep -qx '# todo 0' "$work/ts.tap" || fail 'unexpected TS todo'
}
dotnet_ready() {
  need dotnet || return 2
  dotnet --list-sdks | grep -Eq '^10\.' || { missing '.NET 10 SDK required'; return 2; }
}
dotnet_tests() {
  local proj=Roost.Client.Relay.Tests
  mkdir "$work/empty-feed"
  # The local package cache/installed packs + an empty sole NuGet source. Build current code;
  # --no-restore alone could silently depend on an earlier checkout's obj/project.assets.json.
  dotnet build "client/dotnet/$proj/$proj.csproj" --artifacts-path "$work/cs" --source "$work/empty-feed" -p:NuGetAudit=false --nologo || fail '.NET offline build failed (check SDK/targeting packs and local NuGet cache; no online restore attempted)'
  dotnet "$work/cs/bin/$proj/debug/$proj.dll" "$root" --offline-sdk | tee "$work/cs.log"
  if grep -Eq '(^|[[:space:]])SKIP([:[:space:]]|$)' "$work/cs.log"; then fail 'unexpected .NET SKIP'; fi
  grep -qx 'legacy/DL1 golden, negotiation, application and recovery timelines: ok' "$work/cs.log" || fail 'missing .NET DL1 timelines'
  grep -Eq '^offline SDK: [1-9][0-9]* checks passed \(Go peer not started\)$' "$work/cs.log" || fail 'no passing .NET offline checks'
}

r3() {
  need go nats-server curl
  checked_go 'TestDeliveryStoreRealR3 TestDeliveryStoreRealR3/incompatibleBucketUnmodified TestDeliveryStoreRealR3/serverEnforcesQuotaNoEviction' env ROOST_DELIVERY_STORE_R3_TEST=1 go test -tags=integration -count=1 -v -run '^TestDeliveryStoreRealR3$' ./service/relay/delivery
}
recovery() {
  need go nats-server redis-server etcd
  checked_go 'TestIsolatedDependencyPreflight TestRecoverableRoomProcessDeath' go test -tags=integration -count=1 -p 1 -v ./wiring/integration/relaydeliveryrecovery
}
seats() {
  need go
  local n profile protocol
  local expected='TestTCPMatrix TestTCPSlowSeat/session=true TestTCPSlowSeat/session=false TestTCPProtocolIsolation/session=true TestTCPProtocolIsolation/session=false TestTCPResumeFromAppliedBook TestTCPResumeDiscoversUnseenOfflineStream TestGoSDKDiscoversUnseenOfflineStream'
  expected+=' TestGoSDKCatchUpSurvivesHostChange TestGoSDKCandidateRestoresPagedAuthorityTail TestGoSDKCandidateRetriesDeclinedAuthorityEvent'
  expected+=' TestGoSDKCandidateReadiesAfterRelayAnswersGap TestGoSDKLargeLatestPassesDefaultRelay TestGoSDKExplicitLeaveRejoinStartsNewSeatStream'
  for n in 2 8 20 60 100; do for profile in operations state mixed; do for protocol in legacy session; do
    expected+=" TestTCPMatrix/seats=$n/$profile/$protocol"
  done; done; done
  checked_go "$expected" go test -count=1 -p 1 -v ./internal/relaydeliverytest
}
interop() {
  need go git python3; ts_ready; dotnet_ready
  # No --build (build-only) and no --run-built (could reuse stale binaries).
  python3 internal/relaydeliveryinterop/run.py --work "$work/interop" | tee "$work/interop.log"
  if grep -Eq '(^|[[:space:]])SKIP([:[:space:]]|$)' "$work/interop.log"; then fail 'unexpected SDK peer SKIP'; fi
  local peer
  for peer in go ts cs-tcp cs-ws; do
    grep -Eq "^APPLIED $peer " "$work/interop.log" || fail "no real application trace for $peer"
  done
  local marker
  for peer in ts cs-tcp cs-ws; do
    for marker in "MEMBER_TERM $peer" "CANDIDATE_TAIL $peer" "CANDIDATE_GAP $peer" "GO_APPLIED after-$peer" "NO_CHECKPOINT before-$peer"; do
      [[ $(grep -c "^$marker " "$work/interop.log" || true) == 1 ]] || fail "missing or repeated handover result: $marker"
    done
  done
  grep -Eq '^INTEROP PASS \(' "$work/interop.log" || fail 'no real SDK application-trace PASS'
}

case $mode in
  offline)
    go_units
    incomplete=0
    if ts_ready; then ts_tests; else incomplete=1; fi
    if dotnet_ready; then dotnet_tests; else incomplete=1; fi
    (( incomplete == 0 )) || { missing 'offline suite incomplete; see component dependencies above'; exit 2; }
    ;;
  go) go_units;; ts) ts_ready; ts_tests;; dotnet) dotnet_ready; dotnet_tests;;
  real) r3; recovery; seats; interop;;
  r3) r3;; recovery) recovery;; seats) seats;; interop) interop;;
esac
printf 'DL1 PASS: %s (zero unexpected SKIP)\n' "$mode"
