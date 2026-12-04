# worldtbs_owner

`worldtbs_owner` 是 WorldTBS 的可选持久化业务 owner 模块：为单进程本地归属的作战单位提供真实 DAO 版本 CAS、代际与执行者拒旧、单 owner 原子状态落盘（单位快照 + `worldtbs charge` + 最近提交回执）以及接入 App 停机第一步的优雅排空协调。

**本模块只持久化已被业务确认的单位结果，不恢复 `Campaign`、`Plan`、施法队列或进行中的战斗进度。** 进程重启或交战中断后，始终从各 `WorldTbsOwner` 读取当前权威状态，经 `worldtbs.FreshBattleUnits` 重定基线开启新交战。

相关文档：

- 引擎规则、升级说明与三层接入边界见 [WorldTBS 框架文档](../../docs/gameplay/world-tbs.md)
- 基础纯内存战役宿主见 [worldtbs 模块说明](../worldtbs/README.md)
- 外部输入排空与 `app.ErrDrainIncomplete` 机制见 [App 与生命周期](../../docs/core/app-lifecycle.md)

## 安装与前置依赖

```sh
# 仅安装持久 owner 层（配合业务自有控制器使用）
roost module add worldtbs_owner

# 同时安装 skillbook 联动（提供 NewPersistentSkillCampaign）
roost module add worldtbs_owner skillbook
```

依赖声明（见 `module.yaml`）：

- **前置模块**：`worldtbs`（安装时自动满足或提前安装）
- **必需 Mod**：`nest`、`dataengine`
- **必需代码生成能力**：`entity`、`dao`、`nest`

安装后在工程内生成以下文件：

| 路径 | 职责 |
| --- | --- |
| `db/def/world_tbs_owner.go` | `WorldTbsOwnerDao` 定义（`coll=world_tbs_owner db=main dbscope=sid schema=1`，单字段 `state_v1` + `dao:"nosync"`） |
| `game/entities/world_tbs_owner/entity.go` | `WorldTbsOwner` 实体定义（`EntityCategoryWorld`，其完整实体 ID 即 `worldtbs.Unit.ID`） |
| `game/handler/worldtbs_owner.go` | 四个内部 Nest handler：`Bootstrap`、`Read`、`Claim`、`Commit`（均为 `rollback=undo durability=async`） |
| `game/handler/worldtbs_owner_settled.go` | `WorldTbsSettled` 包装器，统一走 `nest.RequestSettled` |
| `game/modules/worldtbsstate/{state,codec,state_test}.go` | 状态机纯转移、v1 显式 JSON 编解码（`MaxStateBytes = 64 KiB`）与 8 个核心状态单测 |
| `game/modules/worldowners/owners.go` | 进程单例协调器 `Coordinator`、`Session` 与 App `IngressCloser` 排空集成 |
| `game/modules/worldcampaign/owner_skillbook.go` 与 `owner_skillbook_test.go` | （联动 `skillbook` 时生成）`PersistentSkillCampaign`、`NewPersistentSkillCampaign` 与显式 C3 入口 `NewPersistentSkillCampaignWithMemoryCandidates` |

安装模块不会自动创建任何实体，也不会自动启动任何战役。

## 实体模型、`worldtbs charge` 与版本边界

### `WorldTbsOwner` 与单字段打包

- **实体身份**：`WorldTbsOwner` 是当前 `sid` 本地归属的业务实体，不是 `Player`，也不是跨服租约。业务层分配正整数 `uniqueID`，通过 `worldowners.EntityID(uniqueID)` 构造完整实体 ID，该完整 ID 直接作为 `worldtbs.Unit.ID`。
- **单字段原子落盘**：`WorldTbsOwnerDao` 仅含一个 `State string`（存储键 `state_v1`，编码上限 `MaxStateBytes = 64 KiB`），通过 `worldtbsstate` 显式 v1 编解码器把以下字段作为整体读写：
  - 完整 `worldtbs.Unit`（`EffectsState` 原样透传，不重绘）；
  - `worldtbs_charge`（模块自有作战电荷余额）；
  - `bootstrap_key` 与 `bootstrap_digest`（初始化幂等键与摘要）；
  - `generation`（单调递增代际）与 `executor`（当前会话随机执行者 ID）；
  - `last_commit`（最近一次提交回执：`Key{BattleID, Round, UnitID}`、请求摘要 `Digest`、`ExpectedRevision`、`Revision`）。
- **真实版本源**：持久化版本严格取自框架生成 DAO 的 `owner.Dao().DirtyTracker().Version()`，仅当 Nest 受理并应用变更后才递增。`Unit.Round` 是战斗逻辑轮次，**绝不作为持久化 CAS 版本**。
- **`worldtbs charge` 边界**：`worldtbs charge` 是本模块自有的作战资源，随单字段状态一起原子更新，**不自动映射到 `wallet` 或 `Player`**。

## 核心入口

### 1. 获取进程单例协调器：`worldowners.FromRegistry`

在 `DataEngine` 进入 `Ready()` 状态后（例如业务服务启动完成后的初始化或运行阶段），通过 `app.Registry` 获取本进程唯一的 `*worldowners.Coordinator`：

```go
coord, err := worldowners.FromRegistry(registry)
if err != nil {
    return err
}
```

首次调用会校验就绪的 `DataEngine`、`*nest.NestMgr` 与 `WorldTbsOwner` 生命周期句柄，并将协调器通过 `app.AddIngress(registry, "worldtbs-owner", c)` 登记到 App 停机第一步。

### 2. 初始化与读取：`Bootstrap` / `Read`

```go
entityID, err := worldowners.EntityID(uniqueID)
if err != nil { return err }

// 先 GetOrCreate（先 load 后 create），再执行 settled Bootstrap
snap, err := coord.Bootstrap(ctx, uniqueID, worldtbsstate.BootstrapRequest{
    Key: "init-unit-101",
    Unit: worldtbs.Unit{
        ID: worldtbs.UnitID(entityID), Zone: 1, Epoch: 1,
        Faction: 1, HP: 100, MaxHP: 100, Power: 15, Actions: 1,
    },
    Charge: 3,
})

// 读取当前权威快照与真实 DAO Revision
latest, err := coord.Read(ctx, uniqueID)
```

- `Bootstrap` 先尝试加载已有实体再创建，避免过期重试复活已删数据；相同 `Key` 与相同请求内容重试时幂等返回当前状态，**绝不重置已消耗的血量或 `worldtbs charge`**；同 `Key` 异内容或不同 `Key` 重复初始化返回 `worldtbsstate.ErrConflict`。

### 3. 开启受控会话：`Open` 与 `Session`

若未使用 `skillbook` 联动，可直接通过 `coord.Open(ctx, uniqueIDs, builder)` 接入可信的自有控制器：

1. **本地防重占用**：按排序去重后的 `uniqueIDs` 检查并占用 `occupied` 集合（若任一单位已在本地交战中返回 `worldtbsstate.ErrBusy`）。
2. **逐单位加载并 `Claim`**：对每个单位执行 `lifecycle.Get` → `Read` → `Claim(ExpectedRevision, executor)`，递增 `Generation`、写入本次会话的随机 `Executor` 并清空 `Last` 回执；若中途任一单位 claim 失败，自动清理占用且不改任何单位的 HP 或电荷。
3. **受管构造与收尾**：在已受理的作用域内调用 `Builder(ctx, session)`，构造方在其中调用 `session.Inputs()` 获取当前 `([]worldtbs.Unit, map[worldtbs.UnitID]int64)` 并返回控制器的无参关闭函数 `closer`。
4. **会话接口**：
   - `session.Inputs()`：返回本次会话 claim 到的权威单位快照与 `worldtbs charge` 映射。
   - `session.Commit(ctx, commit)`：携带预期 DAO 版本、代际与执行者向 `WorldTbsSettled.Commit` 提交单 owner 业务投影，并校验返回快照严格匹配预期新版本与数值。
   - `session.Close()`：幂等关闭会话，等待构造完成并执行 `closer`，仅在 `closer` 正常返回后释放 `occupied` 与 `sessions` 占用。

### 4. 底层 settled 通道：`handler.WorldTbsSettled`

`handler.NewWorldTbsSettled(client)` 显式要求 `WorldTbsRequester` 提供 `RequestSettled` 方法，而不是普通生成代码使用的 `Request`：

- 普通 `Request` 在调用方上下文超时后并不会取消已受理的写入；
- `WorldTbsSettled` 的 `Bootstrap`、`Read`、`Claim`、`Commit` 全部经 `RequestSettled` 发送，并对返回的 `state.Snapshot` 做实体 ID 与状态合法性复核。

## 与 `skillbook` 联动

同时安装 `worldtbs_owner` 与 `skillbook` 后，可直接使用 `worldcampaign.PersistentSkillCampaign` 驱动完整的技能前摇 + WorldTBS 结算 + 持久 owner 落盘：

```go
// 标准持久化技能战役（每步通过字节/JSON 检查点隔离施法候选）
camp, err := worldcampaign.NewPersistentSkillCampaign(ctx, registry, skillbattle.Config{
    Workers:       2,
    CombatProfile: worldtbs.SkillCombatV2,
    CombatSeed:    seedHex64,
}, []int64{101, 102})
if err != nil {
    return err
}
defer func() { _ = camp.Close() }()

nextRound, err := camp.NextRound()
if err != nil {
    return err
}
res, err := camp.Step(ctx, skillbattle.Round{
    ID:     "clash-1",
    Number: nextRound,
    Casts:  []worldtbs.Order{{Line: 1, Slot: 1, Phase: worldtbs.Clash, Source: unitA, Target: unitB}},
})
if errors.Is(err, skillbattle.ErrFenced) {
    // Step 内部已调用 owners.Close()；放弃本实例，下次直接重新 NewPersistentSkillCampaign
    return err
}
```

### 显式 C3 入口：`NewPersistentSkillCampaignWithMemoryCandidates`

```go
camp, err := worldcampaign.NewPersistentSkillCampaignWithMemoryCandidates(ctx, registry, cfg, uniqueIDs)
```

- 将进程内施法候选边界切换为强类型 `skillcast.Candidate`（不受 64 MiB 字节检查点限制，减少编解码开销），会话准入、真实业务 `Commit` 与协调关闭语义保持完全不变。
- 该模式对单场交战固定不可热切；回退只需为后续新交战换回 `NewPersistentSkillCampaign`。同样**不启用重启续战**。

### 联动使用约束

- `cfg.Commit` **必须为 `nil`**，否则直接返回 `worldtbsstate.ErrInvalid`（防止外部传入自定义回调绕过 `session.Commit` 持久化边界）。
- `cfg.Program` 由内部从 `skillbook` 查找并绑定 `skill.<PROJECT>.worldtbs.volley`。
- 使用完毕后务必调用 `camp.Close()`；只有旧实例排空并释放占用后，才能对同一批 `uniqueIDs` 重新开战。

## 单 owner 原子提交、`ErrFenced` 与持久性边界

1. **单 owner 原子与 `async` 持久性**：
   - `handlerWorldTbsOwnerBootstrap`、`Read`、`Claim`、`Commit` 均标注 `//roost:nest rollback=undo durability=async`。
   - 借助单字段 `SetState(raw)`，单 owner 的单位状态、`worldtbs charge` 与最近回执同进同退，不会出现只扣电荷不扣血的半成品。
   - `durability=async` 沿用工程异步持久策略：**返回成功表示 WAL 追加已确认，不等同于磁盘 `fsync` 或 Mongo 投影完成**。
2. **代际拒旧与防 ABA**：
   - 每次 `Claim` 单调递增 `Generation` 并绑定随机 `Executor`；旧会话即使残留请求，也会因 `Generation` 或 `Executor` 不匹配被 `state.Apply` 拒绝（返回 `ErrGeneration`）。
   - `state.Apply` 同时校验 `ExpectedRevision`（真实 DAO 版本）、`Before == s.Unit`、`ChargeBefore == s.Charge` 以及严格递增的 `Round`；同一 `Key{BattleID, Round, UnitID}` 且完整请求摘要一致的重试返回幂等成功，异内容返回 `ErrConflict`。
3. **任一 owner 失败即 `ErrFenced`**：
   - 整轮纯计算通过后，按 `UnitID` 升序逐 owner 同步执行 `Session.Commit`。
   - 任一 owner 提交报错、版本/代际冲突、超时结果不明或返回快照与预期不符，`Session.Commit` 立即把会话标为 fenced 并返回包装 `skillbattle.ErrFenced` 的错误，`skillbattle.Campaign` 随即封锁整场交战。
   - **已提交的前置 owner 保持为已确认事实，绝不回滚**；调用方放弃旧实例，下一场交战从权威实体重新读取状态开局。

## 停机排空与 `app.ErrDrainIncomplete` 边界

`worldowners.Coordinator` 通过 `app.AddIngress(registry, "worldtbs-owner", c)` 参与 App 停机第一步：

1. `CloseIngress(ctx)` 首次调用立即置 `closing = true`，拒绝后续所有 `Bootstrap`、`Read`、`Open` 与 `Commit`。
2. 后台收尾协程对当前所有活跃 `Session` 逐个执行 `s.Close()`（等待 `Builder` 完成并调用 `closeController(closer)`），然后等待 `operations.Wait()` 确保所有在途请求退出。
3. **排空失败不放锁**：
   - 若任一 `closer` 发生 panic，`closeController` 捕获并包装为 `worldtbsstate.ErrCloseIncomplete`。
   - `Session.Close()` 在 `closeErr != nil` 时**不会从 `occupied` 和 `sessions` 中删除该会话**，也不会重试已部分执行的 `closer`。
   - `CloseIngress` 随后返回 `errors.Join(app.ErrDrainIncomplete, c.stopErr)`；若等待 `ctx` 先到期，则返回 `ctx.Err()` 且后台排空继续进行（再次调用可继续等待同一收尾）。
   - App 收到 `app.ErrDrainIncomplete` 或 ctx 错误后，将停机判定为不完整，跳过 `Service.Shutdown`、**保持 Nest、DataEngine 与单实例锁不被提前释放**，防止残余回调访问已停依赖或引发脑裂。

## 单测与真实 Mongo/WAL 集成验证

### 1. 模块快速校验（单测与接线门禁）

在生成工程根目录执行：

```sh
# 模块基线校验（校验 state 8 项单测；若装了 skillbook 同时校验 2 项门禁单测）
roost module verify worldtbs_owner --json

# 带竞态检测运行三个模块包单测
go test -race -count=1 ./game/modules/worldtbsstate ./game/modules/worldowners ./game/modules/worldcampaign
```

`worldtbsstate` 内置的 8 个核心单测覆盖：初始化不重置余额（`TestWorldtbsOwnerBootstrapDoesNotReset`）、真实版本契约（`TestWorldtbsOwnerRealRevisionContract`）、代际防 ABA（`TestWorldtbsOwnerGenerationRejectsABA`）、重复与内容冲突（`TestWorldtbsOwnerDuplicateAndContentConflict`）、旧窗口与跳轮（`TestWorldtbsOwnerOldWindowAndSkippedRound`）、完整字段编解码（`TestWorldtbsOwnerCodecAndCompleteUnit`）、非法载荷拒绝（`TestWorldtbsOwnerCodecRejectsMalformed`）与失败不污染输入（`TestWorldtbsOwnerErrorsDoNotMutateInput`）。

> 注意：上述模块单测仅验证编解码、状态机与门禁接线，**不证明真实 WAL/Mongo 持久性**。

### 2. 隔离 Mongo + 文件 WAL 真实持久化集成验证

`roost-core` 仓库提供端到端集成验证脚本 `scripts/test-worldtbs-owner-generated.sh`，会现场构建 `roost` CLI、生成包含 `worldtbs_owner + skillbook` 的独立临时工程、挂载 `scripts/testdata/worldtbs-owner/` 下的集成测试，并在隔离的 Mongo 副本集与本地文件 WAL 上运行全部 8 项 `TestWorldtbsOwnerReal*` 用例（涵盖单 owner 原子提交、崩溃重启开新局、投影故障、settled 取消、构造与 closer panic 触发 `app.ErrDrainIncomplete` 保留锁等）：

```sh
# 仅跑生成工程构建与 race 单测（不连 Mongo）
ROOST_WORLDTBS_OUTPUT=/tmp/worldtbs-owner-check \
  bash scripts/test-worldtbs-owner-generated.sh

# 运行完整隔离 Mongo + 文件 WAL 真实持久化验证（8 项 TestWorldtbsOwnerReal*）
ROOST_WORLDTBS_OUTPUT=/tmp/worldtbs-owner-real \
ROOST_WORLDTBS_REAL=1 \
ROOST_DATAENGINE_IT_MONGO_URI="mongodb://127.0.0.1:27017/?replicaSet=rs0" \
  bash scripts/test-worldtbs-owner-generated.sh

# 同时验证显式 C3 内存候选路径（额外运行 worldtbsmemorycandidate 构建标签）
ROOST_WORLDTBS_OUTPUT=/tmp/worldtbs-owner-c3 \
ROOST_WORLDTBS_REAL=1 \
ROOST_WORLDTBS_MEMORY_CANDIDATES=1 \
ROOST_DATAENGINE_IT_MONGO_URI="mongodb://127.0.0.1:27017/?replicaSet=rs0" \
  bash scripts/test-worldtbs-owner-generated.sh
```

脚本要求 `ROOST_WORLDTBS_OUTPUT` 指向尚不存在的新目录，每次运行使用独立数据库前缀 `roost_worldtbs_it_<PPID>_<PID>` 与独立 WAL 目录，不触碰生产库。

## 限制

- **仅本地 `sid` 归属**：`WorldTbsOwner` 采用 `dbscope=sid`，不提供跨服实体迁移或跨多 owner 的分布式原子事务。
- **单字段编码上限**：单 owner 状态经 JSON 编码后不得超过 `64 KiB`（`worldtbsstate.MaxStateBytes`），修改 `WorldTbsOwnerDao` 结构需显式升级 codec/schema。
- **不跨重启续战**：不持久化 `Campaign`、`Plan`、未释放的付费前摇或历史战报；进程重启后未结算的前摇直接丢弃。
- **服务端权威输入**：`uniqueID`、初始属性、`worldtbs charge` 与战线命令均须由服务端权威产生与鉴权，严禁直接信任客户端输入。
