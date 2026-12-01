# 2026-12-01 复跑说明

环境为 Linux amd64、Go 1.27.2、.NET SDK 10.0.402。将 `SRC` 设为被测 main 的绝对检出路径，`E` 设为本证据目录的绝对路径，`OUT` 设为可写的临时目录绝对路径。下列命令使用该检出的模块、CLI、模板和查看器源码。

## 排期撤回重排

```bash
export GOWORK=off
cp "$E/agenda.go.txt" "$OUT/agenda.go"
cd "$SRC"
go run "$OUT/agenda.go"
```

当前输出两项 `pass=false`，退出 1。正常对照和两条迟到请求各使用新的队列、引擎和内存账本。判断依据为实际派发和结算后的单位 ID。[输出](agenda.log)

## 关卡发布与客户端解析

```bash
mkdir -p "$OUT/rig"
cp "$E/export.go.txt" "$OUT/rig/export.go"
cp "$E/Program.cs.txt" "$OUT/rig/Program.cs"
cp "$E/Review.csproj.txt" "$OUT/rig/Review.csproj"
cd "$SRC"
go run "$OUT/rig/export.go" "$OUT/rig"
export CoreSource="$SRC"
cd "$OUT/rig"
dotnet build Review.csproj
dotnet bin/Debug/net10.0/Review.dll identity.json boundary.json
```

输入由正式 `Level.Content` 写出。C# 用 System.Text.Json 读取这些数值，调用仓库的 `RigDefinitions.Validate`。当前边界值使其退出 1。仓库自带的 .NET 测试可在源码根目录用 `dotnet run --project client/physics-viewer/tests/Prediction.Tests.csproj` 运行。[两端输出](rig.log) · [仓库查看器测试](viewer-tests.log)

## 超限通知测试

```bash
cd "$SRC"
go test -count=30 -run '^TestOverLimitRenotifiesWhileStillWaiting$' ./framework/sync/entitysync
rel=framework/sync/entitysync/over_limit_test.go
patch -o "$OUT/over_limit_test.go" "$SRC/$rel" < "$E/schedule-gap.patch"
python3 - "$SRC/$rel" "$OUT/over_limit_test.go" "$OUT/overlimit.json" <<'PYTHON'
import json, sys
from pathlib import Path
source, replacement, overlay = sys.argv[1:]
Path(overlay).write_text(json.dumps({"Replace": {source: replacement}}))
PYTHON
go test -overlay "$OUT/overlimit.json" -count=3 -v -run '^TestOverLimitRenotifiesWhileStillWaiting$' ./framework/sync/entitysync
```

Overlay 只在第一、第二次 Flush 之间暂停 40 ms。未改动运行时代码或断言。初次多包运行出现一次失败，未加暂停的单例连跑 30 次通过，加暂停后 3 次均命中同一断言。[初次运行](packages.log) · [30 次单例](repeat.log) · [停顿对照](schedule-gap.log)

## 旧问题与其他包

AOI 使用[上次探针](../main-review-20261121/README.md)的 seam.go 和 modes.go，在本轮 `SRC` 下运行。Gate 的生成和 overlay 准备沿用[此前说明](../main-review-20261120-02/README.md)，overlay 指向本目录的 gate-fixture.go.txt。Gate 替身改用当前版本按 SessionID 登记的绑定表，关闭事件附上发起方真实的测试绑定和接收方序号，并对 0 帧显式断言。

```bash
cd "$OUT/demo"
go test -mod=mod -buildvcs=false -overlay "$OUT/gate.json" -count=1 -v -run '^Test(PartitionGateViewLifecycle|ReviewPartitionCloseWithSecondLogin)$' ./internal/service/game
cd "$SRC"
go test -count=1 ./gameplay/worldtbs/... ./cmd/worldtbs-replay ./gameplay/physics ./service/physicsroom ./framework/sync/entitysync/... ./gameplay/regionsummary ./gameplay/ai/decision ./framework/entity
go test -count=3 ./framework/sync/entitysync
go test -count=1 -run '^(TestGenerateDAODeclaredCompanions|TestDeclaredCompanionKindsRemainReserved|TestDAOSyncReleaseGeneratedVersions)$' ./codegen/internal/roost
```

生成和 DAO 测试使用可执行的 protoc。Gate 使用同一 main 生成的 game-demo，go.mod 的核心依赖替换为同一检出。[Gate](gate.log) · [AOI](aoi.log) · [核心包](packages.log) · [entitysync 三轮](entity-repeat.log) · [生成器测试](codegen.log)
