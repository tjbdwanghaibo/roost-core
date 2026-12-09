#!/usr/bin/env bash
# Local integration only; no downloads or shared services. Requires preinstalled client/ts dependencies.
set -euo pipefail
suite=$(cd "$(dirname "$0")" && pwd -P)
repo=$(cd "$suite/../.." && pwd -P)
cd "$repo"
test -f client/ts/node_modules/typescript/bin/tsc || { echo 'Install the pinned client/ts dependencies before running this test.' >&2; exit 1; }
tmp=$(mktemp -d "${TMPDIR:-/tmp}/roost-clock-check.XXXXXXXX")
trap 'rm -rf -- "$tmp"' EXIT
cp "$suite/lobby-relay.go.txt" "$tmp/main.go"
export GOWORK=off GOPROXY=off GOTOOLCHAIN=local
export FC_TEST_SERVER="$tmp/relay-test" FC_SDK="$tmp/sdk/relay/index.js"
go build -o "$FC_TEST_SERVER" "$tmp/main.go"
node client/ts/node_modules/typescript/bin/tsc -p client/ts/tsconfig.json --outDir "$tmp/sdk"
node --test --test-timeout=30000 --test-concurrency=1 "$suite/ordinary.mjs" "$suite/combined.mjs"
