#!/usr/bin/env bash
# 生成工程的 Room + 真正的托管 Relay、原生 PhysX / Jolt 两轮纵切；缺依赖即失败，不降级/跳过。
# 先按 scripts/jolt/build-native.sh 构建 SDK，source 其 env.sh（也可传 ROOST_JOLT_ENV）。
# 需要 go、protoc、python3、nats-server、etcd、redis-server、本平台可用的 PhysX bridge。
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd -P)
fixture="$root/scripts/testdata/room-rounds"
for exe in go protoc python3 nats-server etcd redis-server; do
  command -v "$exe" >/dev/null || { echo "missing: $exe" >&2; exit 1; }
done
out=$(mktemp -d "${ROOST_ROUNDS_OUTPUT_PARENT:-${TMPDIR:-/tmp}}/room-rounds.XXXXXX")
out=$(cd "$out" && pwd -P)
echo "Isolated consumer, binary provenance and logs: $out"
export GOWORK=off GOTOOLCHAIN=local GOTELEMETRY=off
# 不读共享 workspace；只在新目录写工程及生成器配置。模块和编译缓存仍可重用。
export GOMODCACHE="$(go env GOMODCACHE)" GOCACHE="$(go env GOCACHE)"
mkdir "$out/bin" "$out/home"
export HOME="$out/home" PATH="$out/bin:$PATH"
cd "$root"
core=github.com/tjbdwanghaibo/roost-core
consumer=example.com/room-rounds
build() { echo "Building $1 ..."; go build -mod=readonly -o "$out/bin/$1" "${@:2}"; }
build roost ./codegen/cmd/roost
build physx-owner -tags=physx ./wiring/physicsroom/cmd/physicsroom-local
(
  if [[ -n ${ROOST_JOLT_ENV:-} ]]; then source "$ROOST_JOLT_ENV"; fi
  [[ $(go env CGO_ENABLED) == 1 ]] || { echo 'Jolt requires cgo' >&2; exit 1; }
  build jolt-owner -tags=jolt ./scripts/testdata/jolt-room-owner
)
for name in roost physx-owner jolt-owner; do go version -m "$out/bin/$name" > "$out/$name.buildinfo"; done
roost project new room-rounds -module "$consumer" -out "$out/project" -template game --skip-deps >"$out/generate.log" 2>&1
cd "$out/project"
go mod edit -replace "$core=$root"
roost module add room >>"$out/generate.log" 2>&1
actual=$(go list -mod=readonly -m -f '{{.Dir}}' "$core")
[[ $(cd "$actual" && pwd -P) == "$root" ]] || { echo "wrong core: $actual" >&2; exit 1; }
for tmpl in "$fixture"/*_test.go.tmpl; do cp "$tmpl" "game/handler/$(basename "$tmpl" .tmpl)"; done
# 只运行本纵切，不把服务缺失、标签缺失或拼错测试名报告为通过。
go test -mod=readonly -c -o "$out/bin/rounds.test" ./game/handler
python3 -B "$fixture/private-cluster.py" "$out" | tee "$out/test.log"
for mode in relay physx jolt; do
  grep -Eq "^[[:space:]]*--- PASS: TestBusinessRoomRounds/$mode \(" "$out/test.log" || { echo "missing passing two-round scenario: $mode" >&2; exit 1; }
done
if grep -Eq '^[[:space:]]*--- SKIP' "$out/test.log"; then exit 1; fi
