#!/usr/bin/env bash
# 验收业务 Room 的 Mongo 冷恢复；不读取外部数据库地址，不用假 owner。由 bash 调用。
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
for cmd in go protoc python3 mongod mongosh nats-server etcd; do
  command -v "$cmd" >/dev/null || { echo "missing: $cmd" >&2; exit 1; }
done
out=$(mktemp -d "${JOLT_RECOVERY_OUTPUT_PARENT:-${TMPDIR:-/tmp}}/jolt-room-recovery.XXXXXX")
out=$(cd "$out" && pwd -P)
printf 'Independent generated consumer, WAL and process logs: %s\n' "$out"
export GOWORK=off GOTOOLCHAIN=local GOTELEMETRY=off
# 在切到隔离 HOME 前保留调用方的 Go 缓存；不安装全局 roost 或改本机配置。
export GOMODCACHE="$(go env GOMODCACHE)" GOCACHE="$(go env GOCACHE)"
mkdir "$out/bin" "$out/home"
export HOME="$out/home" PATH="$out/bin:$PATH"
core=github.com/tjbdwanghaibo/roost-core
cd "$root"
go build -mod=readonly -o "$out/bin/roost" ./codegen/cmd/roost
(
  if [[ -n ${ROOST_JOLT_ENV:-} ]]; then source "$ROOST_JOLT_ENV"; fi
  [[ $(go env CGO_ENABLED) == 1 ]] || { echo 'Jolt requires cgo' >&2; exit 1; }
  go build -mod=readonly -tags=jolt -o "$out/bin/jolt-owner" ./scripts/testdata/jolt-room-owner
)
"$out/bin/roost" project new joltrecovery -module example.com/joltrecovery -out "$out/project" -template game --skip-deps >"$out/generate.log" 2>&1
cd "$out/project"
go mod edit -replace "$core=$root"
"$out/bin/roost" module add room >>"$out/generate.log" 2>&1
actual=$(go list -mod=readonly -m -f '{{.Dir}}' "$core")
[[ $(cd "$actual" && pwd -P) == "$root" ]] || { echo "wrong core: $actual" >&2; exit 1; }
cp "$root/scripts/testdata/jolt-room-real/recovery_test.go.tmpl" game/handler/jolt_recovery_test.go
go test -mod=readonly -c -o "$out/bin/recovery.test" ./game/handler
python3 -B "$root/scripts/testdata/jolt-room-real/recovery_cluster.py" "$out" | tee "$out/test.log"
