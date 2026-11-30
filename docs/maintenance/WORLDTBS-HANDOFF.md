# WorldTBS 接手说明

**已于 2026-11-30 以一个 squash 提交合入 `main`，尚未发版。** 功能回归通过；默认调度没有变；可选构图 `Config.DirectSiegeCommit` 已进代码、默认关闭，是否打开还等目标机数据和延迟预算。

## 从哪里看

| 要做的事 | 入口 |
|---|---|
| 看默认行为、战线输入、按战区结算、账本恢复和可选构图 | [内核说明](../framework/WORLD-TBS.md)、[`gameplay/worldtbs`](../../gameplay/worldtbs/)；构图在 `scheduler.go` |
| 跟一场可重复的三回合战斗 | [回放说明](../framework/WORLD-TBS-FIELD-REPLAY.md)、[`cmd/worldtbs-replay`](../../cmd/worldtbs-replay/)；固定输入和完整期望战报在 `testdata/` |
| 在生成工程中接入 | [可选模块及其四个场景](../../modules/worldtbs/README.md)；不接管全局时钟或地图，不修改 Player DAO |
| 看性能结论、复跑对照、准备目标机验收 | [性能文档](../performance/WORLD-TBS.md)、[工具与本机结果](../../scripts/perf/worldtbs/README.md) |

## 现在的状态

1. **可选构图已落成代码，默认关闭。** `Config.DirectSiegeCommit` 打开后，Siege 相出击方的提交直接等前相端点和每个目标城的主击，不建本相的两次恒等归并；单城 128 人 644 → 388 个调度节点。前驱是逐条枚举的，不依赖下标。**不要恢复按 `after[0]` / `after[1:]` 裁边的旧写法**：一支部队攻两座城时，只调换前驱次序、不增删依赖，那种写法就丢掉第二座城到源席位提交的路径。守住这一点的测试：冻结图指纹（默认图钉在引入开关之前的形状，开关打开的图钉在评审过的显式前驱形状）、每座城主击到出击方提交的可达性、多城取消后恢复、部分回执分歧拒绝、16 种回执子集重放，后几项在两种构图上各跑一遍。
2. **默认路径每轮少约 12% 垃圾，调度图不变。** 同一份已归一化清单不再重复建去重表，收口时不再深拷贝账本已给出独占副本的回执，提交与派线闭包变小，按相查 stage 不再建 map。单城 128 人一轮约 620 KB → 543 KB（开关打开 440 KB），有预算测试。`SnapshotStore.Results` 的契约现在写明返回的切片归调用方所有；自己实现账本的宿主要遵守。
3. **本机配对结果（12 组，不是目标机验收）。** 开关相对默认：混跑吞吐 +26%，混跑远区 p95 低 32–37 µs；远区独跑无差别。默认相对改动前：吞吐 +9～10%，城战后远区 p95 低约 6 µs。
4. **「城战结束后立刻发远区」的 p95：开关比现在的默认高 4–5 µs，原因是 GC 相位，已有直接证据。** 远区请求两种构图走同一段代码；城战更快结束，紧跟的请求更常撞上城战自己触发的那次 GC。进程加 64 MB 常驻内存、或请求晚到约 130 µs 以上时，差值在 ±0.3 µs 内。与改动前的默认相比，开关不更慢（−3.50 / −0.44 µs，不显著）。相位扫描的四条判据在运行前写定并先行提交，全部满足。
5. **缺目标机负载、GC 条件与预算，所以开关默认关闭。** 需要维护者提供的具体项在[性能文档第 5 节](../performance/WORLD-TBS.md)：目标机 CPU 与配额、`GOMAXPROCS`；`GOGC` / `GOMEMLIMIT` 与进程常驻堆；战区与计算 worker 数、`MaxActive`；代表性城规模与并发城战数；远区是否真的在城战完成后才触发；mixed 与 after 各自可接受的绝对 p95（µs）。拿到后在空闲的代表性机器上跑 `sh scripts/perf/worldtbs/local.sh <新目录> 20`，判读 after 时同时看背靠背 p95、撞上 GC 的占比和未撞上时的 p95。

## 没做和没查明的

- 要让小堆进程里 after 的占比降到 5% 以下，每轮垃圾还得再减约一半（构图、账本受理的几张表、两遍清单去重表、`Wait` 的回执副本）。本轮没有做，也只有估算。
- 相位扫描里三件判据之外的现象没有查明：延迟 300–400 µs 时更快的构图 p95 反而低 1–2 µs；带 `gctrace` 的那一轮里显式前驱补丁的 p50 偏高 0.3–1.5 µs；空闲 400 µs 以上远区请求本身变慢。
- 生成工程的战役模块只在默认构图下验证过；开关不改生成模板，模块用宿主传入的 `Config`，没有在开关打开的情况下跑它的四个场景。
- 没有 Linux、目标机、多城并发、磁盘账本或长寿命进程的数据。

## 复跑

仓库根目录，Go 命令带 `GOWORK=off`：

```sh
go test -race -count=1 ./gameplay/worldtbs/... ./cmd/worldtbs-replay
go test -count=1 ./gameplay/worldtbs/...           # 不带 -race 才包含分配预算测试
go vet ./gameplay/worldtbs/... ./cmd/worldtbs-replay
go vet -tags worldtbsperf ./scripts/perf/worldtbs/...
out=$(mktemp -d)
go run ./cmd/worldtbs-replay -input cmd/worldtbs-replay/testdata/p0-input.json \
  -workers 1 -compare-workers 4 > "$out/replay.json"
cmp "$out/replay.json" cmd/worldtbs-replay/testdata/p0-trace.json
sh scripts/perf/worldtbs/local.sh /tmp/wtbs-local 12   # 本机配对，约 6 分钟，目录必须尚不存在
```

本轮实际跑过：上面的测试与 `vet`；回放输出与已提交的 `p0-trace.json` 逐字节相同；`local.sh` 一次完整运行（结果已归档）；根包 `go test -count=1 .`；全新 `game` 工程指向本检出后 `roost module add worldtbs` + `roost module verify`，结果 4/4、0 跳过，build、vet、ID 和生成一致性四项检查通过。全部模块联装的 `scripts/test-modules-generated.sh` 本轮没有跑。

## 合入之后

- **原开发分支 `feat/worldtbs-handoff` 不要推送。** 它的早期提交带过不能公开的外部对照材料；合入 `main` 用的是 squash，`main` 的历史里没有这些内容。
- **移出仓库的材料**（早期性能分析文档、旧证据目录、一次性构建脚本）和各次运行的逐进程原始数据在维护者本机主检出的 `artifacts/perf/`（`worldtbs-archive-20261129`、`worldtbs-after-gc-20261128`、`worldtbs-direct-20261129`），由 Git 忽略；其中的结论已并入性能文档第 3、4 节，摘要在 `docs/performance/benchmarks/worldtbs-*`。
- 没有发版，没有打 tag；`CHANGELOG.md` 的 Unreleased 已有一条。全部模块联装的 `scripts/test-modules-generated.sh` 已把 `worldtbs` 列入，发版前的 pretag 会跑到它。
