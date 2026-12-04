# 合成休闲实战指南

合成休闲（单人棋盘合成、生产器充能、订单交付、限时挑战与激励广告到账）后端的核心诉求是：**客户端支持离线连续操作，服务端作为唯一权威按序重放并防篡改**。本指南说明如何复用 `enter`、`wallet`、`stamina` 三个标准模块，并在单 `Player` 实体事务内落地离线批命令幂等、设备接管围栏、惰性充能、限时挑战定时器与广告回调防重。

快速生成并保留一套可编译的合成休闲示例工程：

```bash
ROOST_MERGE_CASUAL_KEEP=1 bash scripts/test-merge-casual-generated.sh
```

完整的多系统参考应用见 [game-demo](../../demo/README.md)；如果玩法更侧重多工坊生产队列与离线收益箱积分，可对照阅读 [放置模拟实战指南](idle-sim.md)。

## 1. 架构与领域建模

单人合成玩法的全部持久状态均归属按静态 SID 路由的 `Player` 实体：棋盘、仓库、生产器充能、命令回执、广告账本、限时挑战与货币体力都在同一把 `Player` Nest 锁内原子变更，无需 Remote、Saga 或帧同步。

```mermaid
flowchart LR
    C[客户端离线批命令\nEpoch / Seq / Base] --> S[生成 Sender]
    S --> N[Nest 锁 Player]
    N --> V[核对 Epoch / Seq / Base\n按服务端时钟惰性恢复充能]
    V --> E[执行棋盘命令并产出 Effect\n金币交 wallet / 体力交 stamina]
    E --> T[替换挑战实体定时器\nMergeWakeTimer]
    T --> W[WAL 提交 async → Mongo 投影]
    W --> R[返回回执 Receipt / 裁剪视图 View]
    R --> C
    T -. 到期投递 Tick .-> N
```

### 实体与状态归属

| 业务状态 | 拥有者与框架能力 | 设计要点 |
| --- | --- | --- |
| 建档标记与初始金币 | `enter` 模块 + `event.EnterFirst` 监听 | 建棋盘前校验 `Enter().Built()`；初始金币在首次建档事件同事务经 `wallet` 发放 |
| 金币 | `wallet` 模块（`PlayerDao.Wallet`） | 通过 `Wallet().Add` 与棋盘同事务提交；长期防重由合成 `Seq` 回执保证，不依赖 `wallet` 短期去重窗 |
| 体力 | `stamina` 模块（连带 `rules`） | 生产/开挑战用 `Spend`，广告发体力用 `Grant`（校验足额发放），读数用 `Current(now)` |
| 棋盘、仓库、充能、订单与账本 | `PlayerDao.MergeState`（`dao:"nosync"`） | 原始 JSON 含私有随机密钥与回执账本，严禁加 `sync` 标签直接下发 |
| 限时挑战期限 | `Player` 实体定时器 + `MergeWakeTimer` | `roost add timer --entity Player`，到期投递 Tick 判负，加载后不追帧 |
| 棋盘数值配置 | `configdata` Store / Snapshot | 首登时按值捕获 `Rules` 冻结进存档，热更仅影响新玩家（体力规则除外） |
| 激励广告到账 | 服务端内部入口 `Sync_MergeAd` | HMAC-SHA256 验签 + 广告账本去重 + 按业务日限次 + `stamina.Grant` 同事务 |

## 2. 模块复用与核心实现

标准起盘命令直接装入建档、钱包与体力模块，并为 `Player` 开启实体定时器：

```bash
roost project new merge-casual-practice -module example.com/merge-casual-practice -template game
roost module add enter wallet stamina
roost add timer --entity Player
```

关键工程配置：
- 在 `db/def/player.go` 的 `PlayerDao` 末尾追加 ``MergeState string `store:"merge_state" dao:"nosync"` `` 与 ``MergeWakeTimer int64 `store:"merge_wake_timer" dao:"nosync"` ``。新增存储字段时老文档会按零值读取，无需迁移。
- 体力规则沿用 `stamina` 模块自带的 `game/components/stamina/rules.go`（从 `stamina.*` 配置读取，默认上限 100、硬顶 999、每 5 分钟恢复 1 点），不要硬改该文件，否则会破坏 `stamina` 自带校验。
- 业务 handler 锁接口 `IMergePlayerEntity` 嵌入生成的 `view.PlayerEntity` 与 `*playerentity.TimerComponent`（接口名含 `Entity` 供 Nest 生成器识别锁目标）。视图和回执查询用 `durability=memory`，写接口用缺省 `async` + `rollback=undo`。

```go
//roost:nest rollback=undo
func handlerMergeLogin(player IMergePlayerEntity, key string, ticket uint64, nowUnixMilli int64, rules casual.Rules) (casual.View, error)

//roost:nest rollback=undo
func handlerMergeBatch(player IMergePlayerEntity, commands []casual.Command, nowUnixMilli int64) ([]casual.Receipt, error)

//roost:nest rollback=undo
func handlerMergeAd(player IMergePlayerEntity, proof casual.AdProof, verificationKey string, epoch uint64, nowUnixMilli int64) (casual.AdReceipt, error)
```

### 登录接管、批命令提交与结果未知恢复

调用方不传业务时间：`nowUnixMilli` 由生成的分发包装自动注入当前消息冻结的 `fctx.NowMilli()`；`playerEntityID`、`Rules`、私有密钥和广告验签密钥均由服务端提供，公网入口只接收命令动作、格子坐标与 `Epoch` / `Seq` / `Base`。

```go
// 已鉴权入口：首登建棋盘或新设备接管，随后提交一条合成命令
func loginAndMerge(ctx context.Context, client nest.Client, catalog *configdata.Store,
	playerEntityID int64, key string, ticket uint64) ([]mergecasual.Receipt, error) {
	rules, err := mergecasual.CaptureRules(catalog.Current())
	if err != nil {
		return nil, err
	}
	s := syncsender.NewMergeCasualSender(client)
	view, err := s.Sync_MergeLogin(ctx, playerEntityID, key, ticket, rules)
	if err != nil {
		return nil, err
	}
	cmd := mergecasual.Command{Epoch: view.Epoch, Seq: view.NextSeq, Base: view.Revision, Kind: "merge", A: 0, B: 1}
	return s.Sync_MergeBatch(ctx, playerEntityID, []mergecasual.Command{cmd})
}

// 提交超时或断线（结果未知）时：先读视图判断原 Seq 是否已落盘，已执行取原回执，未执行原样重发
func resolveUnknown(ctx context.Context, client nest.Client, playerEntityID int64,
	sent mergecasual.Command) (mergecasual.Receipt, error) {
	s := syncsender.NewMergeCasualSender(client)
	view, err := s.Sync_MergeView(ctx, playerEntityID)
	if err != nil {
		return mergecasual.Receipt{}, err
	}
	if sent.Seq < view.NextSeq {
		// 按当前 Epoch 查旧回执，新设备也可查到旧设备已提交的操作
		return s.Sync_MergeReceipt(ctx, playerEntityID, view.Epoch, sent.Seq)
	}
	receipts, err := s.Sync_MergeBatch(ctx, playerEntityID, []mergecasual.Command{sent})
	if err != nil {
		return mergecasual.Receipt{}, err
	}
	return receipts[0], nil
}
```

### 核心源码导航

| 顺序 | 示例源码 | 关注重点 |
| --- | --- | --- |
| 1 | `game/modules/mergecasual/rules.go`（[源](../../scripts/testdata/merge-casual/rules.go.txt)） | `configdata` 校验发布与首登规则快照冻结 |
| 2 | `game/modules/mergecasual/state.go`（[源](../../scripts/testdata/merge-casual/state.go.txt)） | 私有字段裁剪、惰性充能余数保留、`Purse` / `Effect` 与模块解耦 |
| 3 | `game/modules/mergecasual/operations.go`（[源](../../scripts/testdata/merge-casual/operations.go.txt)） | 查旧回执 → 验 `Epoch/Seq/Base` → 恢复充能 → 执行并交出 `Effect` |
| 4 | `game/modules/mergecasual/reward.go`（[源](../../scripts/testdata/merge-casual/reward.go.txt)） | HMAC 验签、玩家绑定、广告去重与业务日限次 |
| 5 | `game/handler/merge_casual.go` & `timer_handlers.go`（[handler](../../scripts/testdata/merge-casual/handlers.go.txt) / [timer](../../scripts/testdata/merge-casual/timer_handlers.go.txt)） | `mergeSpend` 事务联动与挑战期限三重校验 |
| 6 | `game/entities/player/merge_casual.go`（[源](../../scripts/testdata/merge-casual/first_enter.go.txt)） | `event.EnterFirst` 发放初始金币 |

### 惰性充能与限时挑战流程

```mermaid
sequenceDiagram
    participant C as 已鉴权入口
    participant N as Nest
    participant P as Player DAO
    participant T as 实体定时器
    C->>N: start（Epoch / Seq / Base）
    N->>P: stamina.Spend 扣体力，记挑战 ID 与期限
    N->>T: RemoveTimer 旧节点 → NewTimerAt 登记新期限
    N-->>C: 回执
    C->>N: merge（期限前合出目标等级）
    N->>P: 先按服务器时间判是否过期，未过期则判胜
    N->>T: 挑战结束，删除节点
    T->>N: 到期且仍在进行：投递 Tick
    N->>P: 核对节点 ID / 挑战 ID / 原期限后判负
```

- **双轨惰性恢复**：生产器次数（示例每 5 秒恢复 1 次，上限 3）不在后台挂定时器，而是收到命令或显式 `recover` 时按服务器时间一次性算完，保留未满一周期的余数、满格时截断溢出；体力由 `stamina` 模块按同样思路在 `Current` / `Spend` / `Grant` 时惰性结算。读视图不推进充能，客户端重连后需先发 `recover` 再做本地预测。
- **挑战判定以服务器时间为准**：即使到期 Tick 尚未投递，超过期限到达的合成命令也会先按 `nowUnixMilli` 判负；离线期间到期的定时器节点在冷加载后只触发一次（框架不追帧），因此只收口当前挑战、不自动补开局或补产出。

## 3. 并发、断线重连与防重机制

1. **离线批命令原子性与版本冲突**：`Sync_MergeBatch` 单批最多 16 条命令，在同一个 `Player` Nest 事务内顺序执行，每步都基于上一步提交给 `wallet` / `stamina` 后的余额校验。任一步非法（含模块拒绝或业务金币上限拦截），`SetMergeState` 不执行且模块写入由 Nest `rollback=undo` 整批撤销。所有命令均使用请求到达时的服务器时间，客户端无法伪造离线时长刷生产器。
2. **`Epoch` / `Seq` / `Base` 三元防重与设备接管**：

   | 场景 | 服务端行为 | 客户端处理建议 |
   | --- | --- | --- |
   | 原 `Seq`、原命令重放 | 直接返回原回执，`Effect` 为零，不再调用 `wallet` / `stamina` | 读取最新 `View` 刷新当前金币与体力 |
   | 同 `Seq` 换内容、跳号、过期 `Base` | 整批拒绝，零写入 | 先拉 `Sync_MergeView` 重新对齐本地预测，绝不上传整张棋盘覆盖 |
   | 新设备携带递增登录票接管 | 提升 `Epoch` 与 `Revision`，旧设备所有写入立即被拒；同票重试只返视图 | 接入层持久分配登录票；新设备可用新 `Epoch` 查旧 `Seq` 回执 |
   | 服务端事件推进 `Revision` | 挑战到期、广告到账、接管均递增 `Revision`，旧批次被 `Base` 拦下 | 拉取 `View` 合并服务端事实后再重放未决命令 |

3. **有界永久账本而非滑动淘汰**：命令账本与广告账本和资产同事务落盘，长期有效。示例中两者各上限 128 条，**满后拒绝新写而不淘汰旧回执**（淘汰会导致旧请求被误判为新请求重复发奖）。
4. **配置冻结与热更隔离**：`configdata` 热更校验失败时不替换当前快照；首登将整份棋盘 `Rules` 及其 hash 冻结进存档，防止热更改价让已有玩家的离线预测失效。注意 `stamina` 体力规则始终读当前配置，不支持按存档冻结。
5. **广告回调防重与业务日限次**：先查原回执再判证明是否过期（已到账的证明过期后重试仍认原回执，不重发）；同 ID 改内容拒绝；`stamina.Grant` 若被硬顶截断导致发不足则整笔拒绝不吞证明；每日限次按 `clock.BusinessDay`（默认 UTC 零点，见 [时间与定时器](../core/time-and-timers.md)）切日。
6. **DAO 持久键与业务 JSON 升级**：`MergeState`（`merge_state`）与 `MergeWakeTimer`（`merge_wake_timer`）重命名 Go 字段时须保留原 `store` 键；修改 `store` 键或升级 `MergeState` 内 `Schema` 前须执行离线迁移（见 [Schema 迁移](../operations/schema-migration.md)）。

## 4. 框架边界（业务需自补项）

- **账本与存档规模治理**：示例单份 `MergeState` 为整段 JSON（解码上限 256 KiB），命令与广告账本各上限 128 条且满后拒写；生产环境需按棋盘规模拆分存储，并为账本设计归档或分片策略。
- **登录票与接管入口拆分**：示例 `Sync_MergeLogin` 合并了首登与接管（接管仍需传首登密钥）；生产环境应由账号/接入层持久签发登录票，并拆分为“首登建档”与“接管升 Epoch”两个独立入口。
- **真实商业化与外围系统**：激励广告真实平台验签、查单与补偿、内购到账（参考 [purchase](../../modules/purchase/README.md)）、邮件补偿（参考 [mailbox](../../modules/mailbox/README.md)）、活动排行（参考 [领域服务](../services/domain-services.md)）及 `self_sync` 主动推送（参考 [玩家接入](../networking/player-access.md)）需业务按需接入。
- **非适用玩法与压测**：依赖服务端实时物理判分的跑酷/闯关类超休闲不适用此模型；公网鉴权、限流与目标并发下的容量压测需在上线前独立完成。

## 5. 运行端到端示例

默认离线模式（无外部依赖，验证配置热更与快照冻结、离线批命令原子回滚、设备接管、并发生产/领奖防重、广告验签限次、Robot TCP 闭环以及 `enter` / `wallet` / `stamina` / `rules` 模块自检）：

```bash
bash scripts/test-merge-casual-generated.sh
# 成功后保留生成工程以便阅读
ROOST_MERGE_CASUAL_KEEP=1 bash scripts/test-merge-casual-generated.sh
```

真实 WAL / Mongo 崩溃恢复模式（需按 [集成环境说明](../../wiring/scripts/integration/README.md) 准备隔离 Mongo 副本集，验证 SIGKILL 后从未投影 `async` WAL 恢复棋盘/账本/钱包/体力与挑战定时器、冷加载后驱动自动补触发一次且不追帧，以及跨进程重试不重复生产或发奖）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
ROOST_MERGE_CASUAL_REAL=1 bash scripts/test-merge-casual-generated.sh
```
