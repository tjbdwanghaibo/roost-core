# game-demo 功能逐项说明

`roost project new … -template game-demo` 生成的工程里，每块功能为什么这样写：做了什么，刻意没做什么，边界在哪。照着 demo 写自己的功能，或者想知道某段 demo 代码能不能照搬时，读对应的一节。

怎么生成、运行和验证，见同目录的 [README](README.md)。框架层的契约见[框架文档总览](../docs/README.md)，本文只写 demo 自己的取舍。

文中路径都是生成后工程里的路径。在本目录里，同一个文件多一个 `.tmpl` 后缀。

阅读动线：

- **单服核心读写**：先看[链路](#链路) → 档案与升级邮件 → 实体锁档与跨实体事务，了解模块装配、DAO mutator 与事务边界。
- **跨服务与异步协作**：再看匹配、聊天、副本、送礼 Saga 与公会，对照各类跨进程一致性模型。
- **地图、同步与战斗**：接着看地图/移动/怪物、实体同步、属性/装备/排行榜/技能与锁步战斗。
- **登录、运维与迁移**：最后看登录认证、GM 命令、schema 变更、合服/换服与机器人压测。

## 链路

这一节逐层说明“加道具”这条写入链。六条路径（同步写、事件链、跨服务、saga、帧同步、配置）的横向对比，见[数据流：六条路径](../codegen/docs/DATA_FLOW.zh-CN.md)：每层守什么，失败在哪一层处理，重放靠什么幂等。协议、Controller 和 Nest handler 怎么分工，见[玩家协议处理教程](../docs/networking/player-access.md)。

```
TCP (player access)
  → game/controllers/player_add_item.go      端点（本目录）：错误边界，coded error → 响应里的 Code/Reason
  → game/handler/syncsender/…Sync_AddItem     Sender（从 handler 参数与返回值生成）
  → Nest 锁住 Player
  → game/handler/add_item.go                  handlerAddItem（本目录）：int32 的协议数量在这里转成模块的 int64
  → target.Bag().Add（view.Bag）               bag 模块的共用组件（game/components/bag）：数量为正 → 道具规则 → 单种上限 → 种类数上限 → 只走生成的 mutator
      ↳ items.go 的 ItemRule                   bag 模块留给工程的规则文件（game/components/bag/items.go）；缺省读道具表，demo 没有改它
      ↳ configs/generated.ItemByID             生成的表访问器，读的是钉在本次请求上的配置快照
      ↳ internal/errors.ErrBag*                bag 模块的错误码（internal/errors/bag.go），号在安装时从清单的 errcode 号段分配
  → PlayerDao.Bag 的 SetItemsKey / DelItemsKey 生成的嵌套 map mutator，带 dirty / undo / patch
  → dataengine 落库
```

### 背包来自 bag 模块

背包是 [bag 业务模块](../modules/README.md)，不是 demo 自己的代码。`-template game-demo` 生成时用 `roost module add bag` 把它装进来（见 `codegen/internal/roost/demo.go` 的 `demoModuleSteps`）。别的工程装同一个模块，得到的是同一份实现。

模块带来这些东西：

- 共用组件 `game/components/bag`，提供 `Add` / `Remove` / `Count` / `Has`。它按组件包写法挂在 Player 上：类型号和工厂登记在组件包里，handler 经 view 的窄接口 `view.IBagEntity` 的访问器 `Bag()` 调用。
- 状态 `PlayerDao.Bag`，是嵌套结构体，存储键 `bag`。
- 道具表：`configs/schema/item.go` 和 `configs/table/item.csv`。
- 五个错误码。
- 丢弃协议 `BagDiscard` 和服务端发放 handler `BagGrant`。
- 模块自己的场景测试，用 `roost module verify` 跑。

### demo 在背包之上做的事

demo 只换道具表的数据。模块装好之后，demo 覆盖 `configs/schema/item.go` 和 `configs/table/item.csv`：多了 `attack` / `hp` 两列，给属性系统算穿着装备的加成；表里的行是 demo 的五种道具。

背包规则文件 `game/components/bag/items.go` 用的是模块的缺省实现：表里有这一行，道具号就合法；`max_stack` 是单种上限，0 表示不单独限制，按硬上限 999999 算。加道具、改上限，只改 CSV。

建在背包组件上的事务是 demo 自己的：`AddItem`、赠礼的 debit / refund、公会的扣费和发放。它们都在自己的 Nest handler 里调 `target.Bag().Add / Remove / Count`，同一个实体，同一笔事务。

这些 handler 在生成步骤里没有骨架步骤，文件直接写出。原因是 `roost add handler --component Bag` 要求组件文件已经在盘上，而组件要到最后的模块步骤才落盘；骨架写出来也会被立刻覆盖。模块那一步跑生成器时，全部 handler 都已经在盘上了。

邮件附件进背包不在这些事务里。那是 mailbox 模块和 bag 模块的联动（`game/components/mailbox/mailbox_item.go`），见下文[邮件](#邮件列表与领附件客户端这一半)。

### 付费发货不归背包管

付费发货来自 [purchase 模块](../modules/purchase/README.md)。Redis 按玩家保存待发快照。Player 的 `Purchase.Applied` 是连续游标，和奖励在同一笔事务里提交。

发货 handler 是 `durability=pipelined`，回复时这笔记录已经 fsync。回执之后才清理待发，所以旧序号不能再发一次。demo 因此不保留不断增长的 `PurchaseClaims`。

商品表和模拟渠道是 demo 的规则，真实渠道要工程自己接入。purchase 模块和 enter 联动，在进入游戏时补发离线订单。邮件附件的账本仍由 mailbox 模块维护。

demo 购买响应里的 `BagCount` 来自另一笔只读 Nest 查询，是当前快照，不能当发货的幂等回执用。

### 背包变化怎么同步到客户端

模块的组件不调 `Player.PublishSyncDirty()`，因为模块不认识工程的同步。demo 的 Nest 装着场景的提交观察者。事务准入时，观察者按实体收集生成的 setter 留下的同步标记。结果是：

- 背包的变化照样作为增量发到本人的客户端。
- 被拒绝而回滚的发放什么都不发。
- 别的玩家的视图里没有 `bag`。

`PublishSyncDirty()` 和提交观察者取的是同一份客户端同步掩码（生成的 `TakeEntitySyncChanges`，和 TerrainChunk / Building 一样）。所以观察者已经发过的背包，不会在这名玩家下一次 `PublishSyncDirty()`（走一步、加经验）时再发一遍。

`internal/service/game/bag_sync_test.go` 在和服务相同的接线上检查这几件事。

### 这条链里刻意保留的写法

业务代码只碰生成的 mutator，比如 `bag.SetItemsKey(...)`，不直接写私有字段。dirty 追踪、Nest undo 和持久化 patch 全靠它。

道具数量先校验再写。`bag.Component.Add` 先判数量为正、道具在道具表里，再用减法比较单种上限：`count > 上限 - 持有量`。用加法的话，数量接近 int64 上限时会溢出成负数，绕过上限。全部通过后才调用 mutator。

拒绝时不写任何字段。拒绝原因和错误码：

| 情况 | 错误码 |
| --- | --- |
| 放入后超过单种上限（不做“能放多少放多少”） | `bag_stack_full` |
| 道具不在道具表里 | `bag_item_invalid` |
| 数量不为正 | `bag_count_invalid` |
| 种类数到 200 之后再放新种类 | `bag_kinds_full` |

扣到 0 时删掉这个键，不留数量为 0 的条目。

handler 参数要和协议字段对上。`add endpoint` 会解析两边，拒绝对不上的组合。所以 `game/handler/add_item.go` 的 `(itemID int64, count int32)` 和 `protocol/def/add_item.go` 的 `ItemID` / `Count` 是同一份契约。handler 的第一个返回值（新数量）经 Sender 原样带回端点。

handler 声明 `rollback=undo durability=strict`。handler 返回 error 时，本次调用过的 mutator 全部回滚。

错误在端点换形状。生成的 TCP server 把“端点返回 error”当作坏帧处理，会断开连接。所以业务失败不作为 error 返回，而是用 `errcode.ClientError(err)` 换成 `(code, reason)` 写进响应。没有 code 的错误（基础设施故障、bug）统一变成 `CodeInternal` 加固定文案，内部信息不出网，原因在端点打日志。

配置表走生成器。`configs/schema/item.go` 的 `//roost:table` 是唯一手写的地方。`roost generate` 生成类型化 loader，把 `configs/table/item.csv` 转成 `configs/data/item.json`，并注册进 `framework/configdata`。CSV 前四行依次是列名、标题、类型、规则。`required` / `unique` 在转换时校验，坏数据在 `make generate` 时就报错，不会等到玩家请求。

错误码归号段。`roost add errcode X -id N` 的 N 必须落在清单 `ids.errcode`（100000–199999）里，`roost id check` 负责查重。`docs/generated/errcode.csv` 是给客户端的对照表。

## 用于 SLG 等游戏时的规则归属

demo 演示的是接法，玩法不需要进入公共框架。另一方面，demo 自己违反接入契约的问题是 demo 的问题，不归使用者。

| 需求或疑点 | 处理层与现有接法 |
| --- | --- |
| 公会名字数、敏感词、全服重名 | 业务规则。demo 只做基本名字校验，允许同名。要唯一，可用 `service/directory` 预约与提交，不要求 Entity 内建唯一名称。 |
| 资源产消、行军目标与速度、赛季分组、奖励额度、逾期补偿 | 业务决定状态和数值，用 DAO、Nest、业务钟、Timer、mail 等标准接口实现。缺少某种 SLG 玩法不等于框架有 bug。 |
| 已领奖的局能否再次发奖、示例排行榜能否被正常重放多加分 | 规则与实现分开。窗口由业务定义；demo 说窗口内只发一次，就必须正确持久记账。示例误用短期去重导致多计分，是 demo 的问题。 |
| 玩家身份、Remote 所有权、锁、回滚、WAL 提交门与同步可见性 | 框架已经声明的保证，合法调用下违约要提框架问题。业务仍要选对身份来源、事务边界和结果未知时的处理。 |
| 活动累计分被较旧的 RPC 回复覆盖 | demo 的并发接法问题。公共协调器的权威值可能是对的，而本地结算索引错了，要在示例写索引的位置修。 |
| 每个玩家的建造 / 行军到期都能自动执行 | 通用 Scheduler 可用，持久字段、加载重建和 Tick 接入由业务负责。框架提供按实体接入的骨架；离线准点唤醒归业务。 |

## 档案：名字、等级、经验

名字、等级、经验用的是 [profile 业务模块](../modules/README.md)，生成时由 `roost module add profile` 装进工程。demo 不带自己的档案组件。下面这些都是模块的：

- `profile.Component` 和它的状态。
- 改名协议 `ProfileRename`：名字非空、是合法 UTF-8、至多 16 个字符。
- 发经验的规则：每级 100 经验（配置键 `profile.exp_per_level`），可以连升多级，经验是 int64、等级是 int32，都检查范围。
- 只检查不执行的 `CheckAddExp`。
- 服务端发经验的 handler `ProfileAddExp`。
- 给服务端读的名片 handler `ProfileCard`。
- 这些功能的场景测试 `game/handler/profile_test.go`。

### 状态和同步

模块在 `PlayerDao` 末尾追加两个顶层字段：

| 字段 | 内容 | 谁能看到 | 存储键 |
| --- | --- | --- | --- |
| `Profile` | 名字（`profile.1`）、等级（`profile.2`） | 所有玩家 | `profile` |
| `ProfilePrivate` | 等级内经验（`profile_private.1`） | 只有本人 | `profile_private` |

同步的白名单按顶层字段列。所以“别人看不到经验”就是别人的视图里不列 `ProfilePrivate`。白名单见 [README](README.md) 的“同步视图：谁看见哪些字段”一节。

### demo 在档案之上做的事

demo 只覆盖模块留给工程的一个文件：升级邮件的奖励规则 `game/components/mailbox/mailbox_profile_rules.go`，见下一节。

副本领奖账本是 demo 自己的 Player 组件 `DungeonLedger`（`game/components/dungeonledger`，接口 `view.DungeonLedger`，提供 `ClaimDungeonRun` 和通关计数，组件号 2103）。状态在 demo 的 `PlayerDao.DungeonClaims` / `DungeonClears`。领奖事务 `handlerClaimDungeon` 收 `view.PlayerEntity`，在同一把锁里拿到账本、Profile 和 Wallet。

联盟展示由 alliance 模块独立的 AllianceComponent 提供，状态是 `PlayerDao.Alliance.ID`。

两实体的 `AddExp` 是 demo 的：Player 加经验，World 记全服累计（见[实体锁档与跨实体事务](#实体锁档与跨实体事务)）。它调模块的 `CheckAddExp` 和 `AddExp`。模块的 `ProfileAddExp` 只动 Player，不记 World 的累计，所以 demo 的入口（端点、GM、副本结算）都不走它。

锁 Profile 组件的 handler（`AddExp`、`ClaimDungeon`）和背包的那些一样，生成步骤里没有 `roost add handler` 骨架步骤，直接写文件，因为组件到最后的模块步骤才落盘。

全部模块在同一步里装，协议号等按列表顺序分配。列表以 `enter`、`chat`、`leaderboard`、`bag`、`profile`、`mailbox` 开头，新换用的模块加在末尾，前面模块拿到的号就不会变。

## 事件链：升级奖励邮件

### 发经验之前先校验

经验发放在任何 DAO 写入之前，先做只读校验 `handler.checkExpGrant`：

| 哪一半 | 谁检查 | 拒绝时的错误码 |
| --- | --- | --- |
| Player | profile 模块的 `profile.Component.CheckAddExp` | 数额不是正数：`profile_exp_invalid`；int64 经验加法或 int32 等级放不下：`profile_exp_overflow` |
| World | demo 的 Stats 组件 `stats.Component.CheckRecordExp` | int64 累计放不下：demo 的 `exp_amount`（100004） |

任何一方拒绝时，Player、属性、副本领奖账本、World 和升级效果都不写，也没有新的提交记录。`AddExp` / `RecordExp` 自己再查一次只是兜底，不靠写完再由 `rollback=undo` 撤回。

`ClaimDungeon` 的顺序是：先判“已领取”（重放照旧返回 `Claimed=false`），再校验，最后才写账本。

等级按平坦曲线用除余计算，不逐级循环。所以 `amount` 再大（比如 `MaxInt64`）也不会一直占住业务 worker。

GM `gm.player.add_exp`、`AddExp` 端点、副本结算 `FinishDungeon` 都经这两个 handler，走同一道校验。回归测试在 `game/handler/add_exp_test.go`。

### 升级到发信的流程

```
AddExp → Nest 锁 World、Player → profile.Component.AddExp
  ├─ ProfilePrivate / Profile 状态变更
  ├─ attribute 的 OnProfileLevelUp 钩子更新属性
  └─ mailbox 的 OnProfileLevelUp 钩子读取工程奖励规则，冻结一份 ProfileReward
        ↓ nest.Emit：状态与奖励快照同一条 WAL，回滚则都不发布
        ↓ 提交后 DataEngine 发布到 <subject_prefix>.mailbox.profile_reward
mailbox 模块消费者 → Mongo inbox + SendTo(RequestID = EffectID) → mail 服务
```

这是一个事务性 outbox：状态和要发的奖励在同一条 WAL 里提交。

缺省不发奖。mailbox 和 profile 同时装才有联动，默认奖励是零值。demo 只覆盖 `mailbox_profile_rules.go`，调自己的 `rewards.LevelUpReward`。一次连升多级只生成一封信，demo 的规则是每次送一瓶法力药水。工程也可以按 from+1…to 逐级累加总奖励。

奖励在升级时确定。payload 带玩家号、起止等级和附件，消费者不再查奖励表。热更只影响之后的升级。附件非法时整笔升级回滚。

幂等有两层。`SubscribeEffects` 的 Mongo inbox 记录消费。跨服务发件还用稳定的 EffectID 去重，覆盖“邮件发成功但收据或 ACK 丢了”的窗口。流重放不会再发第二封。mail 服务在同一个键重放时保留第一次的信封，不会用新的奖励覆盖它。

生命周期归模块和 App。mailbox 模块启动消费者，订阅登记为 App 的输入。App 停机时先排空它，再停 Nest 和存储。demo 不自己持有、也不自己 Drain 升级邮件的订阅。

配置只有一个来源。消费者从 `dataengine.database` / `dataengine.effects.*` 取流和回执库。坏载荷标记为 poison 并告警；传输故障保留重试。

## 邮件：列表与领附件（客户端这一半）

邮件用的是 [mailbox 业务模块](../modules/README.md)。生成时由 `roost module add mailbox` 装进工程，连同它依赖的 wallet 模块（见 `codegen/internal/roost/demo.go` 的 `demoModuleSteps`）。

列表和领取两条协议、领取账本、附件的编码和种类、发件入口，以及它们的场景测试，都是模块的。demo 不带自己的 `ListMail` / `ClaimMail` / `ClaimMailReward`，也不覆盖模块的任何文件。demo 自己只写“发什么”：`game/rewards/`（升级送一瓶法力药水，挂在热补丁点后面）和四个发件方。

### 领取流程

```
MailboxList 端点  ─ List(playerID, cursor, limit)   ─▶ mail 服务（按认证玩家作用域，服务端不需要端点再查归属）
MailboxClaim 端点 ─ ReserveClaim(mailID, "")        ─▶ mail 服务：交出附件 + 对 (玩家, 邮件) 恒定的 token
                  ─ Sync_MailboxClaimReward(...)    ─▶ Nest 锁 Player 的一笔事务：奖励 + 邮件 id 记进账本，同一条 WAL 记录；
                                                       durability=pipelined：入队后先放锁，fsync 之后才回复
                  ─ CommitClaim(token)              ─▶ mail 服务：标记已领；重试同 token 幂等
```

确认排在本地持久之后。发放用的是 pipelined，回复时已经 fsync。如果发放用 async、回复后就确认，整机掉电会丢掉发放，而邮件已经标成已领，附件再也领不到。

### 附件格式

附件是（种类，号，数量）。线上格式在 `game/modules/mailbox/mailbox.go`：

| 种类 | 示例 |
| --- | --- |
| 道具 | `{"type":"item","id":1002,"amount":1}` |
| 金币 | `{"type":"coins","amount":100}` |

种类要登记。金币是内置的，经 wallet 模块到账。道具（`item`）由 mailbox 和 bag 的联动登记：`game/modules/mailbox/mailbox_item.go` 登记校验，`game/components/mailbox/mailbox_item.go` 登记发放（调 `Bag().Add`，和领取账本在同一笔事务里）。demo 发的奖励邮件带的都是道具。

回包和列表用同样的字段描述附件：`AttachmentType` / `AttachmentID` / `Amount`。领取回包另有 `Held`：到账后这个道具在背包里的数量；金币则是余额。

### 发件

发件方都走 `gamemailbox.SendTo`（`game/modules/mailbox/mailbox_send.go`），给一名玩家发一封信。附件先按领取端的同一个判断校验，发不出去的信不进邮箱，返回 `ErrLetterInvalid`，重试也没用。幂等键必填。

demo 的四个发件方只差标题、附件和幂等键：

| 发件方 | 来源 | 幂等键 |
| --- | --- | --- |
| 升级奖励 | mailbox / profile 联动 | EffectID |
| GM 补偿 | 模块联动 | 显式 `request_id` |
| 活动结算 | `activity.go`，道具一封、金币一封 | “活动 id + 玩家 id”，金币那封另加前缀 |
| 送礼的送达 | `gift_saga.go` | saga 步骤的幂等键 |

### 领取只发一次

中间那一步把邮件 id 和奖励放进同一条 WAL 记录（`game/components/mailbox` 的 `Component.Claim`，账本是 `PlayerDao.MailboxLedger`）。

三次调用合不成一个事务，因为邮件在另一个进程里，所以这个窗口是真实存在的：发放成功，`CommitClaim` 丢了，预留到期，重试用同一个 token 再预留一次。邮件服务只能把它算作重复的尝试，它不知道游戏发没发。游戏这边知道：第二次发放在账本上撞到自己，什么也不做，回的还是同一组数字。没有账本的话，玩家就会拿到第二份道具。

模块的 `game/handler/mailbox_test.go` 和端点一级的 `game/controllers/mailbox_test.go` 覆盖了这条路径。

### 账本清理和过期判断

账本清理必须配合执行时的准入判断。预留结果里的 `ExpiresAtUnix` 决定何时不再允许新预留。但过期前拿到的预留仍可能晚到，比如在 Nest 排队、Player 冷加载或重试时。

准入按执行时的业务时间判断。`MailboxClaimReward` handler 的 `nowUnixMilli` 是执行时这条消息冻结的业务时间，由生成的 Nest 分发包装从 `fctx.Now` 填入，调用方不传时间。handler 用它判 `gamemailbox.ClaimWindowClosed`，边界和邮件服务相同：`now >= ExpiresAtUnix`。判断在任何 DAO 写入之前：

- 已在账本里的，只确认，不再发奖。
- 不在账本里且已过期的，拒绝。错误码和 `ReserveClaim` 拒绝过期邮件时相同（`mail: mail has expired`）。
- 没有到期时间的发放请求直接拒绝（`mailbox_invalid`）。mail 服务要求每封邮件都有过期时刻，真实的预留不会走到这里，所以账本里不会有清不掉的记录。

账本在邮件过期后再等一个宽限才清理。宽限是 `gamemailbox.LedgerPruneGraceSeconds()`，即配置的 `mailbox.ledger_prune_grace`，缺省 10 分钟，至少 2 分钟，必须是整秒；清理判断是 `gamemailbox.LedgerMayForget`。要等这个宽限，是因为宕机重启后 Player 可能换到业务时钟稍慢的进程上（App 允许启动时比高水位慢 1 分钟），那里在途的旧请求还看得到窗口开着，只能靠账本还记得。

两种做法不可行：用固定保留期去猜别的服务的最长邮件寿命，或者一次 `CommitClaim` 成功就删掉去重记录。理由写在 `game/modules/mailbox` 的代码注释里。过期相关的回归测试也在模块的 `game/handler/mailbox_test.go`。

### 可领状态和失败处理

`Claimable` 回答“现在领会不会成功”：mail 服务说可以预留，并且附件是这一版发得了的奖励（解得出来，种类登记了发放方式）。客户端不用从 `Status` 猜，`Status` 表达不了“被在途投递占着”。

附件这一版发不了（解不出、种类没登记）时，回 `mailbox_attachment`。发放被拒时原样回那个码，比如背包放不下时是 bag 模块的 `bag_stack_full` / `bag_kinds_full`。两种情况都会 `CancelClaim` 归还预留，邮件保持未领，不会卡在 "held" 直到租约到期。

### 登录时拉全服邮件

拉全服邮件是进入钩子。mailbox 和 enter 两个模块的联动（`game/controllers/mailbox_enter.go`）在进入游戏时调 `PullBroadcasts`，demo 的进入流程里不再手写。

画像规则是模块的 `BroadcastProfileOnEnter`。demo 的登录端点把会话的 claims 交给进入钩子（`gamelogin.Entered.Claims`），规则从中读认证器写下的三个键：

| 用途 | 键 |
| --- | --- |
| 注册时间，取 account 的角色创建时间 | `RoleCreatedAtClaim` |
| 范围，即承载服 | `ServerIDClaim` |
| 别名合服后原服不同的角色另带原服 | `OriginServerIDClaim` |

`internal/access/player/tcp/login_claims_test.go` 用登录模块真实的认证器产出 Principal，交给这个函数读，确保两边的键对得上。

### 金币

装 mailbox 时连带装进了 wallet 模块：`PlayerDao.Wallet` 是同步字段，`WalletLedger` 和 `MailboxLedger` 只落库，协议是 `WalletSpend`。

同步视图里 `Wallet` 只给本人。普通场景的 default 视图（全部同步字段）和分区场景的 `self` 视图带它，别的玩家（near / team / far）的字段白名单里没有它（`game/entities/player/sync_packer.go`）。

金币的来源：

- 副本通关：在领奖事务里经 wallet 的 `Add` 发 `dungeon.ClearCoins`（20）。“这一局发过没有”由领奖账本保证，不用 wallet 的业务键，因为账本的期限远长于 wallet 128 次的去重窗口。
- 活动结算：按名次另发一封金币邮件（`activity.Reward.Coins`），第 1 名 300、第 2 名 200、之后 100，键是 `activity-coins:<活动>:<玩家>`。领取时由 mailbox 经 wallet 的 `Add` 到账，离线的玩家也照发。
- GM：可以发金币附件，即 `gm.mail.send` 的 `attachment: {"type":"coins","amount":100}`。

`WalletSpend` 能把金币花掉。

### 机器人脚本

add_exp 之后跑 `retry × 20 { wait 250ms; mailbox_list }`，因为效果链是异步的：WAL → outbox → JetStream → consumer → mail.Send。拿到第一封可领邮件的 id 后 `mailbox_claim`，断言领到的是道具，背包里这个道具的数量 ≥ 领到的数量。`mailbox_claim_replay` 再领同一封，断言数量不再增加。

## 跨服务：game → match 组队

match 服务是通用的。队列由 `Queue{Mode, GroupSize, Partition}` 定义，subject 的 kind 对它不透明。它负责队列本身和 `Commit` 的原子性，但不决定谁和谁一组。`Candidates` 交出等待中的票，`Commit` 一次 CAS 成组。分组是游戏策略，所以放在 game 进程里：

```
JoinQueue 端点 ─ Enqueue(队列, subject, requestID=帧序号) ─▶ match 服务（typed servicerpc，经生成的 Match() 客户端）
internal/service/game/matchmaker.go  每 500ms：Candidates → Grouping.Group → Commit → Sync_RecordMatch(World)
PollMatch 端点 ─ Ticket / Match ─▶ match 服务（带 subject，服务端校验票的归属）
```

`game/modules/matchmaking/queue.go` 定义游戏对 match 用的队列：

| 队列 | 分组策略 | 规则 |
| --- | --- | --- |
| duel | `FirstComeGrouping` | 两人一组，按到达顺序 |
| ranked | `ScoreWindowGrouping` | 按等级配：等级差 5 以内立刻配；窗口随最老候选的等待每秒放宽 5，上限 50 |

ticket 的 Score 在 JoinQueue 时经 profile 模块的读 handler `ProfileCard` 取得（在 Player 锁内，读名字和等级）。PollMatch 带 `mode` 选队列。subject kind 是 `player`。matchmaker 每 500ms 扫两个 pool，各用自己的策略。

所有对 match 的调用都从端点或普通 goroutine 发出，从不在实体锁里。World 只在 `Commit` 成功之后，经自己的 Nest handler 记一笔。

`configs/service/config.match.yaml` 的 `sweep_queues` 列出 duel 和 ranked 两个队列。match 进程只负责扫过期票、移除超过 `match.retention` 的已结束记录，不负责成组。

`Grouping` 是调用方的工具，不是 match 服务的配置。match 的 Wiring Mod 不接受 `Grouping` collaborator。demo 的 matchmaker 直接调 `FirstComeGrouping{}.Group`，这是那个接口唯一的用法。

## 跨服务：game → chat 聊天

聊天是 [chat 业务模块](../modules/README.md)，不是 demo 自己的代码。`-template game-demo` 生成时由 `roost module add chat` 装进来（见 `codegen/internal/roost/demo.go` 的 `demoModuleSteps`），别的工程装同一个模块得到同一份实现。demo 在它之上只做一件事：登录时把玩家加进在线名单，并发一条公告（`game/controllers/player_enter_game.go`）。

chat 服务是通用的：按频道存带序号的消息，执行工程交给它的策略。哪些频道存在、一句话长什么样、谁在线能收到，是游戏的事，放在 `game/modules/chat/`。game 进程和 chat 进程都 import 这个包，两边就是这样对 `text` 这个消息类型名达成一致的。

```
ChatSend 端点 ─ Publish(sender=认证玩家, requestID=帧序号) ─▶ chat 服务（typed servicerpc）
              └─ deliver：world 频道推给本进程在线名单里的每个玩家（含发送者），private 推给双方 ── ChatMessage 推送
EnterGame 端点 ─ 登录公告合并器（game/announce，每秒至多一条“N players entered …”）─ Chat().AnnounceWorld ─▶ chat 服务的特权入口 PublishSystem ── 同样 deliver
ChatHistory 端点 ─ History(viewer, after_seq, limit) ─▶ chat 服务（服务端校验读权限）—— 重连补读路径
```

端点在模块自己的文件 `game/controllers/chat.go` 里。`game/controllers` 是一个包，每个模块一个 `<模块>.go`。协议号在安装时从 `roost.yaml` 的 `ids` 段分配，记在 `modules.chat`。

### 频道策略

`services/chat/collaborators.go` 由模块提供，替换了生成的拒绝桩。策略是：

- world 频道（只有 world 1）和 private 频道对所有认证玩家开放。
- group 频道拒绝，因为没有队伍。公会群聊没接；要接的话，成员来源是 alliance 服务的 Mirror 和成员变化通知。
- system 频道只读。
- `Bodies()` 只注册 `text` 一种类型。校验函数和端点共用，端点先校验，省一次总线往返。
- `System()` 无条件返回 `GrantSystem()`。这基于部署的前提：chat 只经内网 NATS 可达，没有端点转发 PublishSystem。

### 推送和补读

推送只是捷径，序号才是依据。每条投递都带 `Seq`，错过推送的客户端用 `ChatHistory(after_seq)` 补读。机器人脚本就是这么写的：它自己那句的推送可能先于响应到达而被丢掉，所以 `wait_push` 外面套了 selector，再用 history 断言。

`Presence` 是每个进程各自的在线集合。EnterGame 时加入，用过聊天的玩家也算在线。最后一条连接关闭，或者推送失败且没有活动会话时移除。连接关闭的订阅由 chat 的 controller 在第一次取推送面时挂上（`game/controllers/chat.go` 的 `chatPusher`），服务的 `Init` 里没有聊天的接线。

机器人 transport（`loadtest/playertcp/conn.go`）靠帧头的 server-push 标志位识别推送。服务端给推送编的是自己的会话序号，和客户端序号同一个起点；只看序号的话，会把一条世界频道推送当成正在等的响应。

## 跨服务：game → session 副本

session 服务是通用的“有界 run 原语”：每个 owner 同时只有一个活 run，Enter 按 RequestID 幂等，run 有截止时间，附着的资源恰好释放一次。什么算一局、通关了给什么，是游戏的事：

```
EnterDungeon 端点  ─ Enter(playerID, {Kind, RequestID=帧序号}) ─▶ session 服务（typed servicerpc，经生成的 Session() 客户端）
FinishDungeon 端点 ─ Finish(playerID, runID, succeeded|failed, outcome) ─▶ session 服务：状态机 + 释放（调这个工程的 Release()）
                   └─ 清了：MultiSync_AddExp(Player, World, 100) —— 与 AddExp 端点同一笔两实体事务，够升一级，于是又走一遍升级 → 奖励邮件
```

`services/session/collaborators.go` 的 `Release()` 是 session 服务对每个附着资源调用的释放钩子。demo 的副本不占外部资源，所以只打一行日志、返回 nil。真实游戏在这里释放实例或座位。返回 error 时，服务保留待释放状态，在下次 Enter 或 sweep 时重试。回复或持久标记丢失时 `Release()` 可能被再调一次，实现要按 run id 和资源身份做成幂等。

第二局要等第一局结束。一个 owner 一个活 run 是服务的契约，重复 Enter 得到 `ErrAlreadyRunning` 的 coded 响应，不会开出第二个 run。

### 发奖只发一次

`ClaimDungeon` 事务把 run id、经验和 World 计数放进同一条 WAL 记录（`game/handler/claim_dungeon.go`）。重放时在账本里找到已有的 run id，就什么也不做。

判断要不要发奖，依据的是 `session.Finish` 返回的 `run.State`，而不是请求里的 `Success`。Finish 对已经终态的 run 幂等返回，“调用成功”不等于“这次调用结算了它”。

### 账本期限和领取窗口

账本的期限和“还能不能领”是同一条规则。

账本记的是 run 的结算时刻 `run.FinishedAtUnix`，这是 session 服务盖的时间戳，不是 `time.Now()`。准入用 `dungeon.ClaimWindowClosed`。清理用由它推出的 `dungeon.LedgerMayForget`，比窗口关闭再晚一个宽限 `LedgerPruneGraceSeconds`，理由和邮件账本相同。准入时间是事务执行时重新读的业务时钟（和调用方时间取较大值），不是端点排队前读到的那个。

这样，“记录被清掉”就意味着“这个 run 已过窗口，会被拒绝”，不依赖 session 服务保留多久。这一点很重要：succeeded 的 run 在 session 服务里没有存储 TTL，可以一直被 Finish（`run_ttl` 管的是 run 能开多久）。

账本保留期不能因为“反正重放不了”就定得很短。另一笔领取顺手清掉旧记录之后，重放旧 run 就会再拿一份奖励。

过了窗口的领取会得到明确的拒绝 `dungeon_claim_window`，端点打 Warn 日志，而不是静默地返回 0。真有玩家一直没领而窗口过了，运营必须看得见，补发按运营的口径处理。把重复发奖改成静默漏奖，只是换了一个 bug。

## 送礼：跨两个事务域的 saga

送礼把一个道具从 A 的背包挪进 B 的邮箱。背包是 A 的 Player 上的 Nest 事务，邮件是对 mail 服务的调用。这是两个事务域，所以用 saga 串起来，正向是 debit → deliver，失败时补偿。

saga 定义由 `roost add saga GiftItem -service game -steps debit,deliver` 生成，在 `saga/gift_item/definition.go`。

### 发起

客户端发 `SendGift`（10013），端点调用 `StartGift` Nest 事务：

1. 在 A 的锁内检查背包够不够。
2. 调 `saga.EmitStart`。start 意图和这次事务是同一条 WAL 记录，由 Data Engine outbox 送到协调器。协调器是 game 进程里的 saga Mod（`saga.start` 效果）。

这一步不动背包。检查只是建议性的：道具如果在 debit 之前被花掉，debit 会以同一个 coded 错误拒绝，saga 以 failed 结束，没有东西要补偿。

saga id 由发送方、完整会话 ID 的 SHA-256 摘要和帧序号算出。同一请求得到同一个 ID；重连后会话变了，同样的帧序号算新请求。会话不能截前缀：demo 会话以 `demo-玩家ID-时间戳` 命名，前缀里可能完全没有时间戳。

### 四个步骤

步骤在 `game/modules/gift/runtime/gift_saga.go`，登记在框架的步骤运行时 `kitsaga.Steps` 上。四个步骤分两种形状。Mongo 收件箱、durable、结果发布、停止与指标都由框架负责，demo 只写步骤体和属主核对。

| 步骤 | 业务 | 登记方式 |
| --- | --- | --- |
| debit（`GiftDebit`） | `bag.Component.Remove`，不够时拒绝为 `bag_short` | `Steps.Native`，路由到发送方的 sid |
| debit 的补偿（`GiftRefund`） | `bag.Component.Add` | `Steps.Native`，路由到发送方的 sid |
| deliver | 查收件人进过游戏，再 `mail.Send` 带附件 | `Steps.Mongo` |
| deliver 的补偿 | 什么也不做，邮件不撤回 | `Steps.Mongo` |

#### 原生步骤：debit 与退款

debit 和退款本来就是 Nest 事务，所以走**原生路径**。步骤体把框架的 `saga.NativeStep` 交给 Nest handler，handler 在自己的事务里调 `step.Complete(...)`。

于是背包变更和这次操作的回执是同一条 WAL 记录。回执存在发送方的 `PlayerDao.SagaReceipts` 里。重投，或者协调器超时后同一步的下一次尝试，会读到回执并回放已存的结果，不会再扣一次。提交前崩溃，两样都没发生。事务落盘后，消费者把结果发回协调器，PubAck 之后才 ack 命令。

两个 handler 都声明 `durability=pipelined`，这是原生步骤的推荐写法。WAL 记录入队后就放开 Player 锁，结果仍在落盘之后才外发。框架会按这个声明处理 Nest 的 pipelined 白名单，并只为这些原生步骤打开异步完成，等 WAL 时不占 Nest short 池的 worker。配置里不用写 `nest.pipelined.*`，细节见 [Saga 契约](../docs/core/saga-reference.md)的“原生步骤的提交方式”。

#### Mongo 步骤：deliver

deliver 的业务是一次 bus 调用，不是 Nest 事务，没有东西可以绑定，所以登记为 `Steps.Mongo`。Mongo 收件箱按操作保存一份回执：已有结果的尝试直接回放，同一操作的两次尝试并发时在回执上冲突、其中一次回滚。契约见 [Saga 契约](../docs/core/saga-reference.md)的“Mongo 步骤”。

收件箱只管写进 handler 那笔 Mongo 事务的东西。邮件不在事务里，被回滚的尝试可能已经发出了邮件。所以 **mail 服务自己的幂等是必需的**：`Send` 按 RequestID 去重，RequestID 就是命令的 `IdempotencyKey`。

收件人检查读的是 Player DAO 所在的物理库和集合，由 `gift_saga.go` 的 `recipientPlayers` 打开：

1. DAO 标记 `db=main dbscope=sid` 里的 `main` 是逻辑库名，按 `dataengine.databases` 换成物理库。生成配置把 `main` 映射到 `game`，Mongo 里的库名再加上 `mongo.database_prefix` 前缀，例如工程 planet 是 `planet_game`。
2. 按收件人当前绑定的 sid 加上 `_<sid>`。绑定由 rehome 的 `Binding` 回答：先看迁出表，再问 account。
3. 经 `kitdataengine.DAOCollection` 打开集合。

不要用 `dataengine.database`，那是 Data Engine 自己的集合所在的库。也不能把 `db.PlayerDaoDBName` 直接当库名，它是逻辑名，部署改了映射后每笔赠礼都会被当成“收件人从未进过游戏”而补偿。

#### 两种形状怎么选

原生路径只给“业务本来就经 Nest 提交”的步骤用。拿它去包一次跨服务调用，等于把回执绑在一个并不包含那次副作用的事务上。

#### 步骤怎么报告结果

业务拒绝也要**提交**：不动数据，只写回执和一个失败的完成结果。协调器听不到的拒绝会让 saga 空等到 deadline。只有基础设施错误才返回 error，事务回滚，投递退避重试。

### 在哪个进程执行

debit 和退款改的是发送方的 Player，只能在发送方绑定的 sid 上执行。

`StartGift` 把发起进程的 sid 写进 saga 状态的 `from_sid`。能发起赠礼的玩家一定由本服服务，也就一定绑定在这个 sid 上。同一个 sid 也是 saga 的路由地址：`StartRequest.Route = saga.SidRoute(from_sid)`。

debit 和退款是**路由步骤**：定义里写 `Routed: true`，消费者用 `kitsaga.WithSidRoute()`。协调器只把它们投给 `from_sid` 那个进程的 durable（`game-gift-debit-<sid>`），别的进程收不到。

属主收到命令后，准入函数（`kitsaga.WithAdmit`）仍会核对当前绑定：

| 情况 | 处理 |
| --- | --- |
| 发送方绑定在本服 | 执行。发送方离线、内存里没有副本也照常执行 |
| 发送方绑定在本服，副本正在卸载 | 返回错误，在本服稍后重试 |
| 发送方已绑定到别的 sid | `saga.BounceStep` 退回协调器，并指明他当前的 sid。不执行，零写入 |
| 发送方正在换服 | `saga.BounceStep` 退回协调器，不带新地址，等换服结束后再派发 |
| 查不到绑定 | 返回错误，退避后重投 |
| 载荷里没有 `from_sid` | `saga.RejectStep` 拒收并记 Error |

没有 `from_sid` 的载荷不能路由，启动时就会被拒绝，拒收只是兜底。

### 查询状态

`GiftStatus`（10014）经 saga Engine 读记录。刚发完就轮询会得到 `unknown`，因为 start 意图还在 outbox 到协调器的路上。查别人的 saga 也是 `unknown`。

| 终态 | 含义 |
| --- | --- |
| `completed` | 送达 |
| `compensated` | deliver 被拒，debit 已退回 |
| `failed` | debit 被拒，没有东西要补偿 |
| `manual_required` | 补偿自己也被拒绝了，例如退回时叠加已满。运维在 `gm.saga.list` 里看到并决定 |

### 机器人

机器人先送给自己（背包 −1），轮询到终态，`expect_gift completed`，再领邮件（背包 +1）。然后送给玩家 1（从未进过游戏），deliver 拒绝，debit 被补偿，`expect_gift compensated`。两条路都在 `loadtest -count 6` 里跑。

## 公会：调用 alliance 服务

这条链路来自 [alliance 模块](../modules/alliance/README.md)，demo 只保留货币规则、PlayerOwners 启动适配和运维脚本。

公会由独立的 alliance 服务独占。`Alliance`（联盟）和 `AllianceMember`（每个玩家的成员守卫）是 Remote 托管实体，标记 `service=alliance`，只有 alliance 进程能认领、能写。

game 进程也装着 `remote_entity`，但只为它自己拥有的一种 Remote 实体：分区场景的组队 `Team`（`service=game`，属于无缝大世界原型）。联盟的两种 kind 对 game 是“别的服务的”，列在生成的 `ForeignKinds` 里。game 的 Remote 运行时拒绝认领和写它们（`entity.ErrRemoteKindNotOwned`），读经同一个 Mod 提供的 Mirror。

`uses_rpcs: [alliance]` 让 game 拿到生成的 `rpcalliance` ClientMod，路由查找经 `RouteSource`。

协议号由模块安装器分配，以生成的 msgid 为准。

### 只改公会：一次路由 RPC

`join_alliance` 和 `leave_alliance` 各是一次路由 RPC（`Join` / `Leave`），发往联盟的 owner 实例。

- 请求号由玩家、会话和帧序号算出（`alliance.RequestID`）。同一帧重发由服务端回执回放。
- 答复带联盟的新状态、版本和处理实例 `ServedBySID`。
- 成功后，端点在玩家自己的 Nest 事务里改显示字段（`ShowAlliance`）。

### 公会和背包一起改：saga

`found_alliance`、`donate_alliance` 和 `claim_alliance_reward` 跨两个事务域，各用一个 saga：`saga/alliance_found`、`saga/alliance_donate`、`saga/alliance_reward`。

建盟费是 `game/controllers/alliance.go` 里的 `allianceFoundCost`，默认 100。货币道具是 `game/modules/alliance/rules.go` 的 `CoinItemID`，demo 里是金币 9001。

端点 `StartAllianceOp` 在玩家锁内做建议性检查，然后 `saga.EmitStart`，立即答“已受理”和交易号（`SagaKey`）。结果用 `alliance_op_status` 查。

步骤在 `game/modules/alliance/runtime/saga.go`：

- Player 一侧是**原生步骤**（`AllianceDebit` / `AllianceCredit`，`durability=pipelined`）。回执在 `PlayerDao.SagaReceipts`，按 sid 路由到玩家绑定的 sid，属主核对和送礼相同。
- 公会一侧是 **Mongo 步骤**，步骤体调 alliance RPC，请求号就是命令的 `IdempotencyKey`。

| saga | 正向 | 补偿 |
| --- | --- | --- |
| 建盟 | ① 扣建盟费（原生）② `Found`（Mongo → RPC） | ① 退费；② 迟到成功时保留联盟、记日志 |
| 捐献 | ① 扣金币（原生）② `Donate` | ① 退费；② 迟到成功时保留捐献、记日志 |
| 领奖 | ① `ClaimReward` 在守卫上记本周期已领（Mongo → RPC，奖励由服务答出、写进 payload）② 发奖（原生） | ② 背包满被拒 → 补偿 ①：`ReleaseReward` 只撤这一次领取；② 的补偿把奖励扣回 |

公会步骤按 RPC 的四类答复回应：

| RPC 答复 | 步骤的处理 |
| --- | --- |
| 成功 | 进入下一步 |
| 业务拒绝（名字非法、已在联盟、不是成员、本周期已领） | 不可重试的失败，协调器补偿已完成的步骤，例如建盟被拒就退费 |
| 没执行 | 返回错误，步骤回滚重投，用同一个请求号再问一次 |
| 结果未知 | 同上。真执行过的由服务端回执答出，不会出现退了费又建成盟 |

### 读公会

`alliance_info` 分两步读：

1. 从玩家自己的副本 `PlayerDao.Alliance.ID` 得到“我的公会”，由 `PlayerAlliance` 读 handler 在玩家锁内读。
2. 读 `AllianceMirror`。它是 `//roost:mirror` 只读 DTO，形状和 `alliancerule.View` 相同。读用 Monotonic：缓存未命中时会回源加载，Cached 不加载。

客户端把写答复里的 `Version` 作为 `MinVersion` 带上，读到的就不会比自己刚写的旧。镜像还没追上时答 `alliance_busy`，稍后再查。

副本和 Mirror 只用于展示和预检，例如“已在公会”直接提示。写的判断一律在服务里按权威名单做。

### 玩家所在的公会

守卫 `AllianceMember` 不同步给 game 进程。它标记 `snapshots=none`：提交只写守卫文档，没有 Remote 快照、L2 条目和广播。game 只镜像 `Alliance`。

“玩家在哪个公会”记在 `PlayerDao.Alliance.ID`（`persist,sync`，附近玩家头顶也会显示）。写入时机：

- 玩家自己入会、退会成功后，在玩家事务里写（`ShowAlliance`）。
- 建盟在 `alliance_op_status` 看到 saga 完成时写。
- 在线通知也会更新这个副本。

进入和重连时，enter 联动调用 `game/controllers/alliance.go` 的 `Controller.RefreshMembership` 对账：

1. 在 IO 上下文先检查当前绑定。
2. 向联盟服务查询 Membership，守卫会先按权威名单自愈。
3. 只有确定实体不存在时才清掉展示。超时、网络错误保留原值并记日志，不影响登录成功。
4. 从 Mirror 取得同一入盟批次的 HomeSID，调用 `RefreshHome`，比较 JoinRequestID 和旧 SID 后修正通知地址。

整个对账共用一秒预算，改展示仍经 Player Nest。模块不依赖 Profile 组件。

联盟成员因此可以换服。HomeSID 只是尽力而为的通知地址，不是权限来源。

### 成员变化通知

alliance 写答复成功之后，**服务层直接**按成员的原服 sid 经 Bus 发 `alliance.member_notice`，不经 effect，代码在 `game/modules/alliance/runtime/notices.go`。

玩家在本进程在线才处理：

- 改副本。离开只清“正显示这个公会”的副本，晚到的旧退盟不会盖掉新公会。
- 推 `AllianceNoticePush`。

通知至多一次，丢了不重发，只记日志和 `alliance.member_notice_lost_total`。

### 守卫自愈与跨实例宣战

alliance 服务不产生、也不消费任何 effect。守卫是名单的缓存，只允许“过时地占着”，绝不允许“过时地空着”。

跨实例的两步写成功后，服务直接调 `ResolveGuard` / `ClearGuard` 收尾，尽力而为。收尾丢了，下一个碰到守卫被占的请求会先自愈，这类请求包括 Join / Found 的预约、`ClaimReward` 和登录查询：

1. 向持有守卫的联盟问权威结论（`Settle`）。预约过了期限才定论为过期，否则只问不写。
2. 用条件守卫事务落下结论，再照常判断。

预约的期限由持有守卫的进程在内存里排一个到期回调：预约成功时排，收尾时撤，到点做同样的自愈。进程重启会丢掉它，这时退回“下一个碰到守卫的请求自愈”。

跨实例宣战：

1. 宣战方在自己的事务里记下“等对方确认”。
2. 答复后，服务直接调对方的 `AcknowledgeWar`，按请求号幂等。
3. 拿到最终答复才条件清掉标记。没拿到就按退避重试。

进程重启时，启动扫描会补发未确认的宣战。扫描在后台跑，不挡起服，每页并发读 8 个联盟。每个读都要向所有权记录取一次写许可，逐个读时 1 万个联盟约 3 分钟才扫完。耗时随联盟数的变化见[宣战扫描基准](../docs/performance/README.md)。

扫描之后每分钟再跑一次，只读本进程还没接手的联盟，也就是运行中迁入的和新建的。这样，在迁移检查和 fencing 之间提交的宣战随联盟迁走后，由新 owner 接着问。

### 机器人场景

`alliance_offline_join` 在 `loadtest/scenarios/demo.yaml` 里，是 `make dev-smoke` 的第二轮：

1. 机器人建一个开放公会。
2. 第二个身份登录一次后断开。
3. 运维命令 `gm.player.join_alliance {player_id, alliance_id, request_id}` 把它拉进公会。命令在 game 进程上，按玩家代发 `Join`。本进程仍有该玩家会话时不入会、答 `joined=false`，机器人会重试，所以“已离线”是确认过的事实，不是等出来的。
4. 再登录后，“我的公会”必须就是这个公会。

`alliance_cross_join` 测两个 game 进程上的玩家互相入会。用 `-identities member=1001@<game 1001 的地址>,founder2=1001@<同上>` 让这两个身份在 1001 上建角、连 1001；机器人自己的身份和 member2 在 `-server-id` / `-endpoint` 上：

1. 机器人自己建 A，member 从 1001 入 A。
2. founder2 在 1001 建 B，member2 从 1000 入 B。
3. 入会者和盟主各在自己的 game 上读回，版本至少是另一个进程上那次入会答复的版本，成员是两名。

在真实进程上跑这个场景，用仓库的 `scripts/test-alliance-e2e.sh`（`TestAllianceE2ERobotCrossGameJoin`）。

### 多实例与缩容

`sh deploy/dev/second-alliance.sh start` 在同一台机器上起第二个 alliance（sid 1001、ops 9210）。建盟经队列组分到两个实例，每个联盟归接到它的实例。其余调用经路由登记找到 owner。

缩容一台，在它的 ops 上依次执行：

1. `alliance.stop_founding`：退出 `Found` 的队列组，新联盟只落到别的实例。
2. 反复调 `alliance.transfer {"count": N, "to_sid": <另一个 sid>}`，直到它什么都不拥有。命令按 owner 枚举本实例持有的联盟。一次调用在 `ops.admin_timeout` 前停下时答 `"more": true`，接着再调。
3. 停进程。

公会的 GM 读写由 alliance 进程自己的 `alliance.info` / `alliance.guard` 提供，按权威读。

## 地图：Scene 实体

`game/entities/scene` 是地图实体：有 id，有框架驱动的生命周期，GM 能寻址，将来能跨进程。它标记 `noPersist=true lifetime=runtime_rebuild`，因为一张地图每次启动都从配置重建。

它唯一的 DAO 是 `SceneDao`（`//roost:dao nocoll`，全部字段 `nopersist,sync`），放场景时间域的三个参数，见下文“场景时间”。

```
Scene 实体 ─ OnInitFinish ─▶ sceneruntime.Runtime{ terrain, path_find, refresh }   按序 Start，逆序 Stop
   │                       ─▶ timedomain.Domain（SceneDao 的锚点与倍率）
   │                       ─▶ 心跳 "scene.spawn"（1Hz，场景自己的锁里决定刷怪）
   └─ Terrain() / PathFind() / Space() / TimeDomain()  →  接口，不是实现
```

### system 自带锁

地形查询来自端点、成员的心跳和 AOI tick。如果它们都去拿 Scene 的实体锁，地图就成了这个场景里所有事情的瓶颈。实体锁排的是**实体状态**的事务顺序，“这里能不能站”不是那个问题，所以每个 system 自带锁。

### 位置只有一个权威

位置的权威在 DAO，别处不缓存：

- 读位置：Map 组件（`game/components/mapview`）的 `Pos()`，读的是 DAO。
- 写位置：只经 Map 组件持有的 `movement.MapBasic` 写 DAO。同一次写在事务里把新位置排进 AOI（`Space.QueueMove`），走提交门，回滚的一步不进 AOI。

AOI 的 id→坐标索引只是索引，永远不被当作“X 在哪”的答案读出来。有两个可写的真相，就会出现重连之后玩家出现在别处的 bug。

### 位置怎么落库

位置不是每拍落库。`PosX/PosY/SceneID/Facing` 是 `nopersist,sync`，落库的是 `SavedSceneID/SavedPosX/SavedPosY/SavedFacing`。

- `MapBasic` 在离开场景时写一次，在场景里每 10 秒写一次（`actor.SavePeriod`，心跳 `"map.save"`）。场景、位置、朝向都没变时不写。
- 朝向和位置是同一份 MapBasic 数据：只转向也算变过，回滚随 DAO。
- 进场景时，以保存的位置为首选点，恢复保存的朝向。

“离开场景”包括离开本进程。闲置卸载和换服交出（`playerEvictor`）在丢副本或交出之前，先跑一次 `LeaveScene` 事务（`game/handler/leave_scene.go`），SaveOnLeave 把最后的位置写进落库字段。只有仍在内存里的玩家才跑，不会为此装载玩家。

断线不离开地图：玩家留在内存里，周期落库照常，重连回到原处。

### 落点与占位

玩家不占地：用的是 `Walkable`，不是 `Occupy`。两个玩家可以站在同一点，断线也就没有残留占位要回收。占位留给真正会挡路的东西，例如地图里的墙、将来判定为实心的怪。

落点用 `Place` 一圈圈向外找。地图每次重建，玩家记住的位置可能不再可用，`Place` 返回最近的可站点，而不是随便一个。登录不会因为地面变了而失败。

位置被拒只有一个码 `scene_position`，越界、被占、不在地图上、到不了都用它。如果客户端能精确知道哪些点被占，就等于拿到了所有人的位置。

## 移动：服务端在心跳里走路

客户端只发目标，服务端在实体自己的心跳里一格格走。

```
move_target(x, y | follow) ─▶ handlerMoveTarget（Scene + Player 两实体事务）
        PathFind.Path 找路（只此一次）─▶ Behavior.CreateAction(MoveTo{path, 60 格/秒})   ← 最后一步
                                                │  BeatRunner 给移动组挂心跳 "actionflow/1"（200ms）
每一拍（玩家自己的 Nest worker、实体锁与事务内）：
        Move.Advance(Beat.Elapsed) ─▶ MapBasic.SetPos ─▶ DAO PosX/PosY/Facing + Space.QueueMove ─▶ 提交 ─▶ AOI ─▶ 帧
到达 / 被新目标取代 / 被瞬移结束 / 被挡 ─▶ 动作结束，移动组的心跳停
```

### 客户端发什么

客户端只发意图：`MoveTargetRequest{X, Y, Follow}`，msg 10026。回复只说动作开始了、从哪里开始。路上的每一格都作为复制的 `pos_x / pos_y / facing` 到达客户端，客户端渲染复制下来的位置即可。

`Follow` 填另一个玩家的 id，表示跟随他，走到 3 格以内结束。

### 每拍怎么走

- 不追帧。每拍走“速度 × 本拍经过的时间”，掉了拍，下一拍一次走完。
- 空闲的玩家没有任何心跳登记，走路的玩家有一个。
- 一个进程里成千上万人走路时，心跳按实体 ID 的哈希打散在周期里，没有“全服每 200ms 一起走一步”的尖峰。
- 移动频率取 `movement.DefaultMovePeriod`（200ms，5Hz；MMO / SLG 一般 2～5Hz）。走完一段的时间只由速度决定。

### 寻路

寻路只做一次。`PathFind.Path` 有 4096 节点的预算，开阔地上远处的斜向目标会用完它。

预算用完时改走直线：`Move` 每进一格问一次地形（`actor.Ground`），被挡就停在最后一个可走的格，动作以 `Blocked` 失败结束。能证明到不了的目标直接拒绝。

### 瞬移

按点移动保留为瞬移：`move`，msg 10017。它是一次校验过的写位置，会结束正在走的路。这是服务端驱动之前的写法，留作对照，也给闪现和 GM 用。

AOI 同样由 `MapBasic.SetPos` 的 `QueueMove` 跟上，端点不再调 `Scene.Moved`。

### handler 的写法

runner 不随事务回滚。handler 要先做完全部可能失败的校验，最后一步才调 `CreateAction` / `EndCurAction`。

### 心跳驱动的接线

`internal/service/<game>/heartbeat.go` 在 `Service.Init` 开头 `Bind`（Nest 客户端加只读实体查找），再 `Start` `actor.Heartbeat`，和 World 定时器驱动是同一种写法。生成工程用 `wiring/heartbeat` Mod。`Shutdown` 一开始就停驱动，这时 Nest 还在。

共用的东西在 `game/actor`：

- 驱动、动作种类与注册表、状态目录。
- `InterestMoves`：成员进场景用的 `movement.Space`，只报告移动。进出场景仍由复制桥的 `Join` / `ShowSubject` 负责。
- `Ground`、`WorldTime`。

### 测试写法

`internal/service/<game>/scene_movement_test.go` 在真实 Nest、运行中的心跳驱动和复制桥上测移动。业务时钟手动推进（`clock.SetSource`），逐步核对“走了几格”。

- 断言提交后的状态之前先 `settle`，即给同一实体发一条空消息。
- 组件状态在实体锁里读（`locked`）。
- 不用 sleep。

用例覆盖发目标到到达、观察者看到每一步、新目标取代旧的、瞬移结束走路、超出寻路预算走直线、被墙挡住、怪物巡逻、定身、刷怪补齐和 2 倍速。

## 怪物：巡逻与定身

MonsterActor 组件在 `game/components/monsteractor`，挂在 Monster 上（`comp:"monsteractor.CompTypeMonsterActor"`）。实体包里只剩 `game/entities/monster/actor.go` 中框架要的 `MapBasic` / `MoveComponent`。

这个组件把框架的组件按游戏会用的方式接起来，全部跑在怪物自己的锁和心跳上：

| 组件 | 做什么 |
| --- | --- |
| `ai.Controller`（`ai.NewBeatController`，心跳 `"ai"`，500ms） | `actor.Patrol`：移动组空闲且没被冻结时，走向下一个角（出生点为一角、边长 12 的正方形，按地形裁掉不可走的角） |
| `actionflow.Behavior`（心跳 `"actionflow/1"`） | 执行 MoveTo，每拍推进 |
| `movement.Move` / `MapBasic` | 走路，位置写 `MonsterDao`、排进 AOI；怪物不落库 |
| `state.Set` + `state.Gate` | `Rooted` 生效时冻结移动组（`FreezePause`：正在走的路停在原地，心跳停；解除后接着走） |
| `combatcomponent.CombatComponent` + `BindStates` + `AttachBeat`（心跳 `"combat"`） | 定身 buff（标签 `root`）是唯一的持有者，`Rooted` 从标签派生，不复制；限时 buff 由这个心跳到期 |

门控是“被定身不能走”这条规则唯一的位置。巡逻策略不问“我是不是被定身了”，只看移动组是否空闲。

客户端看得见定身：`Rooted` 经状态观察者镜像进 `MonsterDao.Rooted`（`nopersist,sync`）。观察者在改 buff 的同一个事务里写，随它回滚。

### GM 定身

`gm.scene.root {"monster_id", "rooted"}` 加上或驱散定身 buff。handler `handlerRootMonster` 只写 buff，其余状态跟着变。

给了 `"seconds"` 就是限时定身。buff 时长按技能 tick 计（`actor.SkillClock`，100ms），由怪物自己的 buff 心跳到点移除（`combatcomponent.AttachBeat`，`"combat"`，1Hz、场景时间，有限时 buff 时才挂）。快池上的周期逻辑一律走心跳，没有扫全部怪物的循环。

## 场景时间：调整倍速

场景实体持有 `timedomain.Domain`，参数在 `SceneDao`。它是 `nopersist,sync`：随进程结束的副本不落库，但会下发给客户端。副本可以借它跑 2 倍速。

### 成员跟着域时间走

玩家的 `Behavior`、怪物的 `Behavior` 和 AI 都用 `BeatConfig.TimeDomain: actor.WorldTime()` 构造。动作每拍的 `Elapsed`、AI 的决策周期判断用的都是域时间：2 倍速时走路、巡逻快一倍，倍率为 0 时全场停住。

### 改倍率

只在场景自己的锁里改：GM `gm.scene.time_rate {"rate": 0..4}` → `handlerSetSceneTimeRate` → `Domain.SetRate`。

- 新锚点是生效时刻的域时间，连续不跳。
- 写 `SceneDao`，随事务回滚，提交后发布给成员。
- 越界的倍率被拒绝，什么都不改。

### 下发给每个成员

场景自己是一个复制主体（`sync=true`）。复制桥把它放进一个关系视野（`sceneView`），每个 `Join` 把玩家挂上去，玩家站在哪里都收得到。

C# 客户端的 `Roost.Client.SceneTimeDomain` 用同一个公式，按估计的服务端业务时间外推。

## 状态同步：把 Player 复制给客户端

`sync=true` 的实体有一个 **sync 主体**（`Player.Sync()`），持有版本、脏掩码和 packer。

`entitysync.Manager` 每个进程一个，拥有全部主体与会话，每 tick 给每个会话一帧。谁订阅谁由 roost-core 的 `sync/entitysync/policy.Interest` 决定：主视野按距离，加上队伍的关系视野。

scene 只剩应用层的三件事：

- 把 TCP 推送接成 `entitysync.Transport`。
- 会话生命周期：`enter_game` 以 held 状态开会话，客户端发 `scene_ready` 后开始出帧，离场时关会话。
- 地图尺寸与半径。

设计与契约见 [Sync 设计与使用](../docs/core/sync.md) 和 [Entity Sync](../docs/core/entity-sync.md)。

```
Player 的 DAO setter ─ MarkSync(mask) ─▶ Player.PublishSyncDirty() ─▶ 主体标脏 ─▶ Manager 记 pending
                                                                             │  每 50ms 一 tick
主体 ─ PrepareViews(packer：delta 给在线者、快照给新订阅者) ─▶ 按会话聚合成一帧 ─▶ sceneLane.Push ─▶ TCP 推送 10103
客户端：scene_watch 装解码器 → scene_ready（服务端此前 held，不出帧）→ entitysync.Decoder（每连接一个，增量从基线继承身份）→ 合并进本地视图
```

### 写入侧要自己标脏

把 DAO 标脏和把**主体**标脏是两件事。`PublishSyncDirty()` 在一次变更的末尾调一次，于是一次事务只产出**一条** delta，而不是每个 setter 一条。复制是“一次已提交的变更”的副作用，不是“有人调了 setter”的副作用。

Nest 事务里还有第二条路：场景的提交观察者在事务准入时，按实体收集 setter 留下的同步标记（`TakeEntitySyncChanges`），和 `PublishSyncDirty()` 的标记并入同一事务条目，不会发两次。业务模块的组件（例如背包）不认识工程的同步，不调 `PublishSyncDirty()`，靠的就是这条路。

不在 Nest 事务里的写入没有准入这一步，例如心跳里的移动，仍然要自己调 `PublishSyncDirty()`。

### payload

payload 是 DAO 自己的同步文档：`MarshalSync(mask)`，和 `ApplySync` 成对。掩码从生成的 setter 来，原样回到生成的 marshaller，两端都不需要知道哪个 bit 是哪个字段。

要用自己客户端协议的项目，在这里换成自己的消息。

### 持久化水位

`wiring/dataengine` 的 `DurableLSN` 装进 `entitysync.ManagerConfig.DurableWatermark`。

流水线提交的部署会在 WAL 落盘前就确认事务。把这种内容外发，客户端就会看到服务端还可能丢掉的状态。所以 Manager 会压住整个主体，直到水位追上。

### 谁订阅谁

订阅关系由 `policy.Interest` 决定，并直接告诉 Manager。空间视野按距离，关系视野按成员。scene 只在 `NewInterest` 里给出地图尺寸与半径。

加一种关系（好友、同盟）分三步：

1. 定义一个关系视野（`DefineRelationView`），视野 ID 由业务分配，例如联盟号。
2. 维护成员（`SetViewMembers` / `AddViewMembers`）。
3. 挂给该看的玩家（`AttachView`）。

### 跟不上就断开

lane 用框架的 `selfsync.PushPlayerFrame`，和自身视图是同一条规则。

| 情况 | 处理 |
| --- | --- |
| 活着的连接收不下一帧 | 先关闭该玩家的全部连接，Manager 再关会话并回调 `SessionLost` |
| 接入层整体不可用，或进程出站驻留预算耗尽（`ErrRetryLater`） | tick 重来，不踢人 |
| 玩家没有连接 | 只关会话 |

### 编不出帧也断开

Manager 因编码失败关掉会话时（例如单个实体超过帧上限），没有连接拒收任何东西。这时 `sessionLost` 调框架的 `selfsync.DisconnectLostPlayer` 断开该玩家：

- 计 `player.sync.session_lost_disconnect.total{reason}`，打限频 Warn，带玩家 ID 和原因。
- 原因是推送拒收时什么都不做，因为 lane 已经断过。
- 客户端重连后，`Join` 从全量开始。

持有对象超过 `MaxObjects` 不算编码失败：会话不关，多出来的对象暂缓，主视野从最远处收紧。

会话关闭事件（`OnSessionClosed`）是主路径，入场时按 `ActiveSessions` 做的 sweep 是兜底。

### 断线按 Join 代际判定

每次 Join（首次登录或重连）都有新的代际。`SessionLost` 和会话关闭事件只登记“当时的代际”，在 `transitions` 锁内复查“代际仍是当前的，并且确实没有活跃连接”才离场，否则丢弃。

嵌入的 TCP 推送会发给玩家的所有连接。重连窗口里，如果**旧**连接写失败而新连接收下了，接入层只关旧连接，推送算成功，玩家留在场景，会话不动。

复制会话被丢掉之后，推送拒收由 lane 断开、其他原因由 `sessionLost` 断开当时的全部连接。scene 不在原连接上重开会话。之后还连着的只会是新登录，由它的 Join 重新打开。

Join 打开会话时，如果上一次的会话还在关闭（`SessionOpenRetryable`），会有界退避重试。重试用尽或被拒绝时，玩家留在场景，自己的视图等下次登录。除了 Warn，还计 `scene_session_open_failed_total{reason=exhausted|refused}`。

### 仅内存卸载后重载

运维 `entity.unload`（DataEngine 排空投影后卸载），或 Remote 事务被持久拒绝时，Player 会被仅内存卸载（`ManagerAccess.Unload`）。

scene 的 Manager 是自建的，wiring 的 Nest Mod 不替它接线，所以 `Scene.Start` 自己调 `ConfigureUnloadResync`：

- 仍有人看着这个玩家时，框架在 Nest 业务池（short / long）之外从 Mongo 重载并 `Rebind`。观察者收到权威全量，之后照常收增量。重载不了，观察者收到 remove。
- 卸载时没人看着（自己的复制会话已丢、附近也没人），框架不重载。之后业务再访问它、DataEngine 从 Mongo 把它加载出来时，`Scene.Start` 挂在 DataEngine `OnEntityLoaded` 上的钩子把场景的 subject `Rebind` 到新实例，稍后进入视野的观察者照常收到它。

`Scene.Close` 先停重载、解钩，再关 Manager。服务先于 Nest Mod 停止。

一个实体运行时只能接一处。scene 的提交观察者通过 `Service.NestSyncObserver` 在 Nest 构造前绑定。工程如果另用 `NewModWithEntitySync` 或 self_sync，Nest Provide 阶段会明确报告观察者冲突。

### 机器人怎么看场景

机器人的 `scene_watch` / `scene_expect` 是真客户端：解码、合并、断言。

场景帧走 `PushSyncPlayer`：带 RS v2 Sync 标志，包体是原始帧字节，不包 `EntitySyncPush` PB。robot session 对 Sync 包不做 PB 解码，`scene_watch` 直接读包体。没有 Sync 标志的 `MsgEntitySync` 推送会让 watch 失败。回归测试见生成的 `cmd/loadtest/scene_watch_test.go`。

场景最后一步 `scene_alive` 自己 `add_exp 1`，等这次改动作为帧落到自己的 subject 上。服务端因编码失败关掉的复制会话会断开连接（见上文“编不出帧也断开”），所以 `scene_alive` 是“帧还在来”的端到端判据。

**PB 推送消息必须在 loadtest 里注册解码器**，否则推送到了也解不出来，会被静默丢弃。

## 怪物刷新

`configs/table/spawn.csv` 一行是一组怪：模板、数量、血量、中心点、半径、重生秒数。

### 谁决定缺几只

场景自己的 1Hz 心跳 `"scene.spawn"` 决定缺额。它在场景的锁里问 `Refresh.Due(beat.Now)`，事务提交之后（`nest.AfterCommit`）把这一批交给 spawner。服务 goroutine 里没有单独的刷新 ticker。

system 是纯状态机。`Due(now)` 的时间由调用方传入，也就是心跳的 `Beat.Now`，所以它可测、可重放。

### 建一只怪的四步

建实体在服务 goroutine 里做，代码在 `internal/service/game/spawner.go`。四步必须按这个顺序：

1. 取 id，调 `monster.Lifecycle` 的 `Create`。组件建好了，但 AI 还没有策略，什么都不跑。
2. 放身体：模板、血量、位置。这是任何人看见它之前唯一的一次写，所以它不会在 (0,0) 被复制出去。
3. `ShowSubject`：先登记复制主体，再进 AOI。顺序反过来，观察者会订到 Manager 里还没有的主体。
4. 跑 Nest 事务 `handlerSpawnMonster`，它作用于场景和怪物两个实体：做进场景的移动（`MapBasic.Enter`），并开始巡逻。事务提交后它的心跳才开始，所以它走的第一步一定在它可见之后。

四步全部成功才调 `Spawned`。任何一步失败都按逆序撤销（Hide、Destroy），这只怪会在下一拍的 `Due` 里重新出现。

### 一次只建一批

上一批还在建的时候交来的新批次直接丢弃。`Refresh` 数的是“被告知存在的”怪，还没 `Spawned` 的请求下一拍会再要一次。如果不丢弃，同一个缺额会建两只。

计数按“被告知存在的”而不按“被请求过的”，是为了让失败可以自愈。一次失败的创建会在下一次 `Due` 里重新出现。如果按请求扣减，这个进程余下的时间里都会少一只，而且没有任何报错。

### 怪物的 DAO

`MonsterDao` 的每个字段都是 `nopersist`：怪不落库，每次启动由 spawner 重建。客户端要画的字段（模板、位置、血量、朝向、所在场景、定身）是 `sync`，照样复制。分区场景用的内部账本字段是 `nosync`。

给怪一个 DAO，是为了让“位置住在 DAO 里、经组件读写”这条规则对所有实体都成立。否则 demo 里会有两种位置权威，第一段同时处理玩家和怪的代码就会用错其中一种。

它用 `//roost:dao nocoll` 声明没有集合。生成器不会编造 Mongo 集合名，生成物里也没有集合常量、`PrepareMutation`、`RestorePersisted` 这条永远不会写东西的持久化路径。生成的只有读写方法、回滚快照和 `MarshalSync`。它在 DaoManager 里以 `db.MonsterDaoRegistryKey` 登记。生成器会检查它的字段全部是 `nopersist`，并且只被 `noPersist=true` 的实体使用。

### 怪物 id

怪物 id 由 `game/runtimeid` 按 sid 编码，两个进程不会撞。序号只用第 0～32 位。第 33 位留给分区场景的出生号（`cellworldhost.SpawnID`），所以同一个 sid 下两种号不会重叠。

### 用 GM 观察刷新

| 命令 | 作用 |
| --- | --- |
| `gm.scene.population` | 看当前有几只怪 |
| `gm.scene.kill` | 杀一只。表里写 20 秒，那么 20 秒（业务时间）后的那一拍场景回到满员，补上的是一个新 id |
| `gm.scene.root` | 定身 |

## 装备栏

装备使用 [equipment 模块](../modules/equipment/README.md)。demo 只提供 `configs/table/equipment_item.csv` 里的武器槽位与加成规则。客户端走 `EquipmentEquip` / `EquipmentUnequip`，Robot 的 `equip` 动作调的也是这两条协议。

`PlayerDao.Equipment` 的 Slots 持有 GearPiece，字段有两层嵌套。组件在同一笔 Nest 事务里扣新物品、替换槽位、退旧物品。逐键 setter 负责绑定与解绑。替换装备、事务回滚、旧引用失效这几种情况照常成立。

装了 attribute 模块后，同一事务里的钩子会重算属性。handler 不需要再扣一次背包，也不需要再刷新一次属性。

## 持久 schema 与离线迁移

### 当前 schema

Player 的 DAO 声明是 `//roost:dao coll=player db=main dbscope=sid schema=6`，生成后对应常量 `db.PlayerDaoSchemaVersion`。

加载只接受相同的版本。旧版本和未来版本都返回 `dataengine.ErrSchemaMismatch`，运行时不自动转换，也不写回。生成的 `db/restore_test.go` 检查两件事：拒绝时数据和 tracker 都不变；当前版本能正常恢复。

所以旧 schema 的示例数据会被明确拒绝，没有格式兼容或自动转换。重新生成示例时请用新的数据目录和数据库，不要复用已有的 WAL。

### 改形状时做离线迁移

demo 带了一个教学用的迁移：v1 把武器存成 Player 上扁平的 `weapon_id`，当前版本存成 equipment 模块的 `equipment.1`（模块的稳定存储键）。

| 位置 | 作用 |
| --- | --- |
| `db/migrations` | 登记 Player 从 schema 1 到当前版本的步骤，以及写入前的校验。校验用生成 DAO 的 `RestorePersisted` 按当前 schema 解码 |
| `db/migrations/offline.go` | 执行器 |
| `cmd/schemamigrate plan\|apply\|verify\|rollback` | 运维入口 |

迁移只能在停写之后运行。步骤登记是业务代码里的显式调用。

- `apply` 先完整 dry-run 一遍，全部通过才“写备份，再带 `_version` 与 `_schema` 条件改写”。
- 改写时 `_version` 加 1。没停干净的旧进程会因此写冲突，而不会把旧 schema 写回去。
- `rollback` 只恢复仍是迁移写入的那一版。

完整流程和边界见[业务 schema 变更](../docs/operations/schema-migration.md)。

## 把一个 sid 搬到另一台机器

搬机搬的是 sid，玩家与 sid 的绑定不变。单个玩家换到另一个 sid 见下一节。

过程是：旧进程正常停机，断开玩家、把 WAL 全部投影、释放单实例锁；新机器上同一 sid 的进程用空的 WAL 目录接管。

`cmd/sidmove` 只做步骤之间的检查：

| 检查 | 作用 |
| --- | --- |
| `wal-drained` | 旧 WAL 是否已全部确认。进程还在跑就拒绝 |
| `singleton` | 单实例锁现在被谁持有 |
| `players` | 停旧进程后与新进程写入前，玩家文档是否一致 |

步骤、所用的框架能力和本机演练见[静态 Player 迁移](../docs/operations/player-migration.md)。

### 把一个服并入另一个服

别名合服用 `cmd/sidmerge` 与 `cmd/accountctl merge-server`。

角色身份不变。account 记下“A 并入 B”之后，会话的承载服是 B。认证器按承载服写 `server_id`，原服写进 `origin_server_id`。

`sidmerge` 做合服前的检查：两侧 WAL、共享库是否在同一处、outbox、saga 是否都到终态、持久总线清单。它还搬按 sid 分库的数据：

- game-demo 的 Player、World 和地形格编辑器是 `dbscope=sid`，随 `<库>_<A>` 拷进 B 的库。
- 地形块、建筑和玩家编辑账本按地图归属（`dbscope=boot`）。普通场景的这三类数据也在 `<库>_<A>` 里，同样被拷进 B 的库。分区场景的在共享库，不用搬。

装配了 account 的 game 进程启动时会自检，本服已经被并入别的服就拒绝启动。

步骤与回退见[静态 Player 迁移](../docs/operations/player-migration.md)的“合服：把服 A 并入服 B”一节。

## 把一名玩家换到另一个服

单个玩家换服用 `rehome` 模块（`roost module add rehome`），它是 demo 模块列表里的最后一个。

有两个入口，走同一个驱动器：

| 入口 | 谁发起 | 约束 |
| --- | --- | --- |
| 协议 `RehomeApply` | 玩家自己申请 | 受规则文件 `game/modules/rehome/rehome_rules.go` 的可去列表与 7 天冷却约束 |
| GM 命令 `gm.player.rehome {player_id, to, note}` | 服务端 | 不受规则约束 |

### 换服的顺序

1. 源服打上“离开中”标记。从此他新的请求在写闸门被拒。
2. 跑换服前检查。
3. 在 Player 上记下意图。
4. 调 account 的 `BeginRoleTransfer`，然后答复客户端“已受理”。
5. 断开会话，等标记之前已准入的请求执行完。
6. 在事务里把检查再跑一遍。
7. 跑离开钩子。
8. 离开场景，DataEngine 交出实体，屏障保持。
9. 调 account 的 `CommitRoleTransfer`。
10. 玩家第一次进入目标服时到达：清掉意图，冷却开始计时。

提交还是中止，按 account 带回的当前绑定判定，不按错误码判定。应答丢失后重发得到的 stale 错误，并不说明没有提交。

Player 的 DAO 是 `dbscope=sid`，档在 `<库>_<sid>` 里。交出实体之后，先把他的文档复制到目标服的库，再提交；提交后删掉源服库里的那几份。搬档和整个流程见 [rehome 模块说明](../modules/rehome/README.md)的“一次换服的流程”一节。account 一侧的契约见[静态 Player 迁移](../docs/operations/player-migration.md)的“单个玩家换服（account 一侧）”一节。每一步失败之后去哪，写在 `game/modules/rehome/rehome_driver.go` 的注释里。

客户端在被受理之后只认一个信号：连接断开。然后重新选角，角色所在的服变了，就是换成了。

### 地形留在原服，交出只交 Player

代码在 `playerEvictor.DepartPlayer`。

地形块、建筑和玩家编辑账本 `TerrainEditor` 的库范围按地图归属（`dbscope=boot`），由 `terrainmap.Open` 按 `Region.Shared` 选择。普通场景是本服的图，三者都在 `<库>_<sid>` 里，换服时留在原服：

- 建筑仍然是他的，站在原来的地图上。
- 原服的账本记的是他在这张图上的编辑和建筑数。
- 到了新服，用的是新服库里他自己的那份账本，第一次编辑时建出来。
- 换回原服时，原服的账本和建筑都原样在。

两个服各开一张坐标相同的图，也互不相干。如果三者放在共享库，两个服会写同一份块文档，投影的版本冲突是致命的。

### 全服邮件在离开前合并一次

这是 mailbox 与 rehome 的联动，代码在 `game/controllers/mailbox_rehome.go`。

离开钩子让 mail 服务按他在本服进入时给的画像合并一次（`Summary`）。在本服期间发给本服的全服邮件都进邮箱，水位推进到此刻。到了新服，由进入钩子按会话里新的承载服拉取。

离开之后才发给旧服的邮件，以及离开之前就发给新服的邮件，都不会再合并。mail 服务不可用时，换服中止。

### 驻留表

驻留表就是模块的 Residency，代码在 `internal/service/game/playerowner.go`。

`PlayerOwners` 带一张迁出表，记录玩家去了哪个服、是否还在换服中，并以 `gamerehome.ResidencyCapability` 再发布一次。迁出表与驻留表共用一把锁：

- 迁出表里有他时，`Serve` 和 `AdmitBound` 都不给他建驻留记录。
- 交出实体成功时，驻留记录被删除，写闸门（`Admit`）从此拒绝他。

迁出表不持久化。进程重启后，他归哪个服要问 account。

### 登录时的检查

代码在 `game/controllers/player_enter_game.go`。在把玩家接入服务、装载实体之前，先跑 enter 模块的进入前检查（`gamelogin.RunEntering`）。rehome 通过它与 enter 的联动，把下面这些检查登记在这一步：

| 情况 | 应答 |
| --- | --- |
| 正在换服 | `rehome_moving` |
| 已经绑定到别的服 | `rehome_elsewhere`，应答的 `OwnerSID` 是他现在所在的服 |
| 握手发生在换服之前的旧会话（`server_id` 仍是本服） | 拒绝 |

到达处理和意图对账在进入钩子里做（`gamelogin.RunEntered`，在首次初始化之后）。

认证器（`auth.go`）写两个 claim：`bind_epoch`，以及在途换服的 `transfer`。

源服在受理之后重启的，这名玩家再来登录时，源服会把那一次换服接着做完。

### saga 步骤按当前绑定准入

涉及 `gift_saga.go` 与 `game/modules/alliance/runtime`。载荷里的 sid 只是发起时的服，只用于最初的路由。准入时问 `PlayerOwners.AdmitBound`：

| 状态 | 处理 |
| --- | --- |
| 本服有驻留记录 | 在本服执行 |
| 迁出表里显示换服中 | 退回协调器，不带路由。不消耗尝试次数，稍后重投 |
| 迁出表里显示已去别的服 | 退回，并给出他当前的 sid |
| 两处都没有 | 问 account（`gamerehome.Binding`）。换服中、绑定在别处，分别按上面两行处理；问不到 account 时在本服重投 |

### demo 自己的换服检查

代码在 `internal/service/game/rehome_checks.go`。

- 开着分区场景的服拒绝换服，因为 CellPlayer 还不能交接。分区配置非法时也拒绝。
- 坐在本进程某一局对战里的玩家，申请时和离开时各拒一次。lockstep 房间在本进程内存里（`battleManager.Seated`）。
- 队伍互斥由 team 与 rehome 的联动在同一笔 Player 事务里执行。
- 联盟成员可以换服，按上面的绑定准入和进入对账处理。
- 匹配票据不拦。离开中的玩家不再是本进程撮合的候选（`PlayerOwners.Resident` 不认迁出表里的玩家）。票据在全服共用的 match 服务里，换走之后由所在的服处理，或者到期。
- 副本不拦。session 服务的 run 与领奖账本都跟着玩家走。
- 地形编辑账本和名下建筑留在原服的地图上，全服邮件在离开前按旧范围合并一次，见上面两小节。

### 联盟消费者的启动顺序

代码在 `internal/service/game/alliance.go`。`Service.Init` 先创建 `PlayerOwners`，再发布模块的 PlayerBinding 适配，然后启动联盟 runtime。demo 在 manifest 里关掉了这个 runtime 的自动接线，业务逻辑仍然全部来自模块。

停机时，App 先排空 Saga ingress，再关闭业务服务。

### 用例

- `internal/service/game/gift_route_test.go` 用真实的 `account.Service`（内存存储）和两张 `PlayerOwners`（1000、1001）检查：Begin 之后，步骤在 1000 被退回，不带地址，不建驻留记录；Commit 之后，1000 退回并给出 1001，同一条命令在 1001 被接入。公会步骤按同样的规则。换服前的旧 claims 在换服后登录会被拒。
- `internal/service/game/terrain_test.go` 的 `TestTerrainDocumentsFollowTheMapOwnership` 离线检查提交记录里的地形文档键；`TestTerrainMapOwnershipRealMongo` 在真实 Mongo 上走 sid 1 → 2 → 1，要设 `ROOST_TERRAIN_IT_MONGO_URI`。
- 模块自带的场景在 `game/modules/rehome`、`game/handler/rehome_test.go`、`game/controllers/rehome_test.go`。

## 兴趣与视野

“谁该收到谁的状态”由 `framework/sync/entitysync/policy.Interest` 回答。scene（`internal/service/game/scene.go`）只给配置：地图尺寸、AOI 格边长、进圈和出圈半径。队伍在 `SetTeam` 里建成一个关系视野。设计与契约见 [Sync 设计与使用](../docs/core/sync.md) 和 [Block AOI](../docs/core/interest-block-aoi.md)。

### 距离视野和关系视野

玩家的主视野跟随玩家实体，按距离看。队伍是一个关系视野，成员是队员的实体，挂给每个队员。

同一对（玩家，主体）可能同时被多个视野持有，比如队友正好站在旁边。解除一个视野时，另一个视野仍需要的订阅不会被退掉。

### 两种 id

被看的一方用 entity id，看的人用 player id。

entity id 把 unique id、kind、category 打包进一个 int64，跨 kind 唯一。unique id 只在 kind 内唯一，拿它索引目标会让 Player 42 和 Monster 42 撞在一起。

观察者是玩家，用的是 player id，它也是 Manager 的会话 id。`Enter(playerID, entityID, …)` 两个 id 都要给。玩家实体到 player id 的换算只在 `playerOf` 一处做。

### 视野参数

| 参数 | demo 原尺度 | 说明 |
| --- | --- | --- |
| 进圈半径 `EnterRadius` | 120 | 进到这个距离以内才进入视野 |
| 出圈半径 `LeaveRadius` | 150 | 在边界上来回微动不会产生 Enter/Leave 抖动。每次抖动都会重发一次快照 |
| 主视野上限 `gamescene.View.MaxVisible` | 64 | 范围内多于 64 个时只留最近的 64 个，近的进来挤掉最远的。开地形的普通场景用游戏尺度 128 |
| 会话对象上限（Manager 的 `Limits.MaxObjects`） | 100 | 由 `sceneSessionObjects` = 名额 + 3 + 33 推出。游戏尺度下是 164 |
| `sceneReservedObjects` | 3 | 会话在主视野之外还持有的对象：自己、场景实体、对局队友（GroupSize 2，同时只在一个队里） |
| `sceneRelationHeadroom` | 33 | 留给以后加的关系视野，比如公会、多人队伍 |

### 视野上限与会话上限

所有玩家从同一个出生点进场。不设上限时，挤在出生点的人加上旁边的怪，会让每个玩家的复制会话持有的对象超过 Manager 的 `Limits.MaxObjects`（缺省 100，也就是一个会话能持有的对象数）。

超额时会话不会被关闭，而是降级：放不下的对象被暂缓，主视野从最远处开始收紧。即使去掉上限挤进 101 个玩家，也没有会话被关、没有人被断开，每人收敛到恰好 100 个对象（自己加最近的 99 人），去掉的都不比留下的近。

上限仍然要设。会话对象数在上限以内时从不暂缓，视野也不会在边界上反复试探。名额和会话上限都由同一个公式推出，所以两者总能放得下。100 个玩家加 3 只怪挤在出生点时，会话都不会关，每人恰好看到 64 个。

`internal/service/game/scene_test.go` 里有这两种情况的用例：`TestACrowdedSpawnPointKeepsEveryReplicationSessionOpen`（设上限）和 `TestACrowdOverflowingASessionShrinksTheViewInsteadOfDisconnecting`（去掉上限，101 个玩家）。

### 格边长

格边长应该约等于视野半径。一个观察者订阅的格数是 `(⌈2·出圈半径/格边长⌉+1)²`。

格子远小于视野不会让 AOI 更准，半径判定本来就是精确的。它只会让观察者每走一步的簿记成倍增加。框架不强制这个比值，所以它写在 `scene.go` 的注释里。

### 客户端请求视野

客户端发 `scene_view`（层级 + 视野大小），请求直接进政策，不走提交门。handler 里只登记，短锁，不做 AOI 计算。下一个 tick 的政策阶段按调用顺序应用。

- 层级只有 0。
- 视野大小夹到 60～270，再按 30 取整。
- 每秒至多改一次。
- 应答里带生效的视野。

大视野会让观察者订阅更多格子。启动时会按最大出圈半径核对一遍预算。

### 档位

demo 没有配档位。档位要能裁剪字段才有意义，而 demo 的 packer 不按字段掩码裁剪：生成的字段掩码常量是 DAO 包私有的。

## 属性的分层与存储

属性使用 [attribute 模块](../modules/attribute/README.md)。`game/modules/gameplay/attribute` 声明属性与派生公式，组件按 DAO 内容构造只读副本。升级由 profile 的登记点在同一事务里触发，demo 的升级钩子只发奖励邮件事件。

### 三层

| 层 | 内容 |
| --- | --- |
| `Base` | 玩家自己的值 |
| `Gear` | 穿戴集的投影，按 equipment_item 表的 `attack` / `hp` 求和 |
| `Final` | 合成视图 |

### 合成规则

`Final = Base + Gear`，逐属性相加，然后才调 `Update()` 重算派生属性。

派生属性只算一次，而且算在合成后的输入上。把各层各自的战力相加，等于把两个各用一半输入算出来的评分加起来，那不是战力的意思。

### 两种存储意图

| 字段 | tag | 原因 |
| --- | --- | --- |
| `AttributeBase` | `persist,sync` | 要存，也要给客户端 |
| `AttributeFinal` | `nopersist,sync` | 能从已存的值推出来，存了就是第二份真相，会和第一份打架。但客户端要画它，所以照样复制 |

Mongo 里只有 `attribute_base`，线上同步两者都有。

容器在 `OnInitFinish` 里填充。生成的 builder 先挂 DAO、再初始化组件，所以那时存储值已经在手上了。

demo 没做会过期的层。真正的 buff 层需要一个时钟和一次扫描，这应该放在被 tick 调用的组件方法里，而不是某个 getter 里的惰性检查。

## 排行榜

排行榜用 [leaderboard 业务模块](../modules/leaderboard/README.md)，生成时由 `roost module add leaderboard` 装进工程。读榜的两条协议、提交入口 `gameleaderboard.SubmitSeason` 以及它们的场景测试都属于模块，demo 没有自己的 `game/ranking` 和 `RankTop`。

通关计数本身是副本玩法，留在 demo 里：`PlayerDao.DungeonClears` 和领奖账本。

### 配置这张榜

榜的参数是模块声明的配置。demo 在 game 服务配置的 `leaderboard:` 段写自己的榜，`--check-config` 按模块的声明检查：

| 键 | demo 的值 | 含义 |
| --- | --- | --- |
| `board_id` | `clears` | 副本通关次数榜，全服一张 |
| `season` | `1` | 计数和读榜所在的赛季 |
| `min_score` / `max_score` | `1` / `1000000000` | 通关数的合法范围，两端都包含 |
| `default_top` / `max_top` | `10` / `10` | 一页最多十行 |

demo 还覆盖了模块留给工程的业务文件 `game/modules/leaderboard/leaderboard_board.go`，以及按 demo 开发配置固定这些数的 `leaderboard_board_test.go`。一分代表什么、什么让提交可以重试，都写在这个文件头上。

### 一分是通关数快照

一分不是“+1”，而是通关数的快照。

领奖事务 `handlerClaimDungeon` 在记账本、发经验的同一笔事务里，给 `PlayerDao.DungeonClears[赛季]` 加一。首次领取和重放都返回当前通关数（`ClaimResult.Clears`）。端点调模块的 `SubmitSeason`（`UpdateMax`，不带 requestID），把榜抬到这个数。重放、重复、乱序的快照都不会多加，也不会降分。

不用 `UpdateAdd` + `clear:<run id>` 的原因：rank 只记每个玩家最近 8 个请求 ID，这是去重环，不是账本。端点在重放时也要提交。一局在领奖窗口内被后来的 8 局挤出去重环之后再重放，会再加一分，9 局记 10 分。通关数和奖励一起准入，用执行时间判断窗口，窗口外的一局在计数前就被拒绝，所以不需要第三本有期限的账本。

提交不以“这次是否真的发了奖”为条件。重放时发现奖励已经发过，恰恰可能是“分还没记上”的情况。下一局的快照也会把它带上。

### 提交和领奖不是原子的

提交在事务外做，因为榜在另一个服务里。两者不原子。崩在中间会留下“已发奖但没记分”，这是可恢复的方向：重试这个端点只会把榜抬到同一个数。

提交失败只打 Warn 日志，不会让结算失败。通关数为 0 时不提交，比如在别的赛季领过奖的一局重放到本赛季。没有通关的玩家不上榜。

### 按赛季计数

通关数按赛季分开存。改了配置的 `leaderboard.season`（或 `leaderboard_board.go` 的 `CurrentSeason()`）之后，新榜从 0 开始，不会把上一季的数带过去。没有终身累计。

端点只取一次赛季号，领奖事务按它计数，`SubmitSeason` 按它提交，所以第 N 季的通关数只会进第 N 季的榜。

### 活动贡献只在首次付款时记

活动贡献和排行相反，只在首次付款时贡献（`result.Claimed`）。

排行提交的是事务里通关数的快照，重放重交无害。活动贡献则是往“调用时刻所在的窗口”里加分，每个窗口 300 秒，协调器只按（窗口，玩家，`clear:<run id>`）去重。同一局在 4 小时领奖窗口内跨过窗口边界后重放，会落进新窗口，键不同，于是再记一分。一局最多可能进 48 个窗口，这会影响按名次发的活动邮件。

所以驱动贡献的是“这次真的付了款”这一事实，与通关数同源。重放不贡献，响应里也不带 `ActivityID`。

### 读榜

读榜用模块的 `LeaderboardTop`，消息号在安装时分配，见 `roost.yaml` 的 `modules.leaderboard`。它返回榜头和自己的名次（`MyOnBoard` / `MyRank` / `MyScore`）。

一页只是榜头，说不了不在这一页上的人。自己在这一页上时取那一行，不在时再读一次。只要自己的名次时用 `LeaderboardMe`。

榜 id 由服务端决定。如果从线上收一个 board id，就等于让任何人读任何榜。

### 运行这些用例

用例在 `game/controllers/player_finish_dungeon_test.go`：

| 用例 | 依赖 | 检查什么 |
| --- | --- | --- |
| `TestDungeonClearSubmitsTheSeasonCountAsASnapshot` | 无 | 端点交给 rank 的每一次提交：快照、`UpdateMax`、不带 requestID、重放照交、失败不影响结算、0 不交 |
| `TestDungeonClearsBoardCountsEachRunOnceRealRedis` | 真实 Redis，设 `ROOST_REVIEW_REDIS` | 榜上的数 |
| `TestAReplayContributesNothingToTheActivity` | 无 | 重放不给活动贡献 |

前两条都先按进程启动时的读法装载 game 服务开发配置的 `leaderboard:` 段。单测不经 bootstrap，不装载的话用的是模块声明的缺省 `total` 榜。所以断言里的 `clears` 证明的是 demo 写进配置的榜真的到了端点。

## 技能目录

技能目录来自 [skillbook 模块](../modules/skillbook/README.md)。demo 只覆盖规则数据 `game/modules/skills/fireball.json`。

模块的 `game/modules/skills/catalog.go` 把目录下的 JSON 嵌进二进制，并用 `gameplay/skill` 严格地 `Parse` + `Compile`。生成的服务适配层在业务 `Init` 之前编译整份目录，**编不过进程就起不来**。warning 数写进日志。编译环境在 `game/modules/skillbook/skillbook_rules.go`。

`game/controllers/skillbook.go` 的 `SkillCatalog` 端点读取启动时发布的同一份目录，返回排序后的 id 和 warning 数。消息号在安装时分配，见 `roost.yaml` 的 `modules.skillbook.ids`。机器人断言至少有一个技能，且 0 warning。

技能的执行（Host 读已锁的 Entity、确定性 tick、checkpoint / replay）没有放进 demo，见 `roost help skill`。

## lockstep 实时战斗

Nest 管的是“服务器说了算”的状态：客户端请求，服务器改实体，结果落库。lockstep 是另一种做法，叫**确定性模拟**：服务器只把所有人的输入排成编号的帧广播出去，每个客户端用同一份输入跑同一套模拟，得到同一份状态，服务器一个字节的状态都不发。

demo 两种都有。匹配成功后，形成这场比赛的 game 进程开一个 `lockstep.Match`，两名玩家打满 45 帧。

### 框架与工程的分工

框架（`framework/sync/lockstep`）提供：

- 把输入按提交窗口排进帧。
- 每个座位的重放保护。
- 每个广播包携带最近几帧。丢一个包由后续包自愈，不重传。
- 给掉线重连的会话分页补发历史。
- 把关键帧的哈希报告按法定人数判成 desync 裁决。

工程（`internal/service/game/battle.go`）负责房间的生命周期、驱动它的那条串行 goroutine，以及线路。`lockstep.Match` 是单所有者状态，内部没有锁，所以所有调用都在一条 goroutine 上。端点把消息投进 channel，不直接碰房间。

### 参数

| 名字 | 值 | 作用 |
| --- | --- | --- |
| `battle.Frames` | 45 | 一场的帧预算。在 `game/battle` 里，客户端和服务端都读它 |
| `battle.TickRate` | 30ms | 房间切一帧的间隔，约 30 Hz |
| `battleDrainWindow` | 2 秒 | 切完最后一帧后房间继续应答的收尾窗口 |
| `battleStartGrace` | 2 秒 | 开房后等座位发来第一条输入的时间，过了就照常切帧 |
| `battleMaxLifetime` | `battleStartGrace` + 4 秒 + `Frames` × `TickRate` | 一个房间的绝对寿命上限 |

### 线路与消息

线路就是 demo 已有的 player TCP 连接：

| 消息 | 号 | 方向 | 内容 |
| --- | --- | --- | --- |
| `BattleFrame` | 10102 | 服务器推送 | 载荷就是 Lockstep 包本身（RS v2 Lockstep 标志），不带 PB 包装和 battle id |
| `BattleInput` | 10015 | 客户端请求 | 同时带本帧输入、关键帧的模拟哈希，以及“从第 N 帧开始补发”的请求 |

`BattleInput` 把三样东西放在一条消息里，因为它们都是每帧节奏的。

lockstep 不要求数据报通道，它要求帧能到。包里的冗余是让有损通道也能用。换成 UDP / KCP 部署时，把 `lockstep.TCPSender` 换成对应的 nettransport 发送器就行，房间代码一行不用改。

### 两条发送通道

两条通道都经过 `lockstep.TCPSender`：

- 实时帧只进出站队列，Tick 不等任何连接。
- 追帧页在嵌入 TCP（生成默认）下经 `TCPRuntime.PushLockstepSessionWritten` 等待写出。追帧随链路放慢，慢连接不会因为追帧积压超过出站上限而被断开。

等待写出只发生在 Match 为追帧页起的 goroutine 上，不在房间的 Tick 协程里，也不在业务 worker 里。

### 帧按连接发

座位在它第一条 `BattleInput` 到达的那条连接（接入层 SessionID）上加入。重连后，下一条消息会把座位带到新连接。

还没说过话的座位收不到帧。晚加入的座位第一个包就会看到缺口，客户端请求追帧补齐。帧不带 battle id，所以一条连接同时只能打一场战斗。

### 收尾窗口

房间切完最后一帧不会立刻关闭。客户端只有应用了关键帧才能报出那一帧的哈希，所以最后一个关键帧的报告一定晚于模拟结束。切完就关的房间会正好拒掉 desync 裁决需要的那批报告。战绩结算、反作弊校验也在这个窗口里做。

两端共享帧预算 `Frames`，所以客户端到最后一帧就停，不会给刚关闭的房间发输入再被拒。房间的最后一帧不自带“我是最后一帧”，按条件结束的战斗要显式下发结果。

### 机器人客户端

机器人是真客户端。`cmd/loadtest` 的 `battle` 动作用 `robot` 包的 `LockstepBot` 跑完整条链：推送喂给 bot，bot 按序把帧应用到 `battle.State`，再把本座位下一帧的输入和关键帧哈希发回去。

推送处理器只负责转交包。它跑在会话的读循环上，而应用一帧要在同一条会话上发请求。如果在读循环里应用，读循环会堵死在等自己的响应上。

输入不等应答，哈希要等。房间按自己的时钟切帧，不等输入；客户端如果每帧等一个往返，就每帧落后一个往返。所以机器人每帧的输入直接发出（`Session.Notify`），迟到或被拒的输入只会让本座位那一帧没有动作。只有开房的第一条输入、关键帧哈希和追帧请求要等应答：第一条要能看到“不在座位上”这类拒绝，哈希是 desync 裁决的依据。

### 座位与 desync

`poll_match` 返回的 members 顺序就是座位顺序。服务端开房间、客户端算自己的座位，用的是同一份顺序。

两个客户端的模拟不一致时，房间会在关键帧判出 outlier，game 日志里是一条 `battle: desync verdict` 的 ERROR。真实游戏在这里会踢人或强制重新同步，demo 只记录。所有客户端都诚实时，它不该出现。

### 房间的生命周期

房间是进程内状态，只有形成比赛的那个 game 进程持有它。

ranked 匹配也会开房间，但 demo 的机器人只打 duel 那一场。没人进的房间在 `battleStartGrace` 之后照常切帧：没有座位加入，帧不发给任何人。切完帧预算、过完收尾窗口后退出，最迟到 `battleMaxLifetime`。

## GM 命令

GM 命令是 game 进程的运维入口。它们没有单独的 HTTP 服务，而是登记在 app 的 admin 命令表（`app.ModAdmin`）里，由 ops Mod 经 HTTP 提供。

命令有两个来源。`gm` 模块按装上的功能联动登记通用命令。`internal/service/game/gm.go` 登记 demo 专属的命令，以及加经验时同时计入 World 的双实体执行回调。

| 端点 | 作用 |
| --- | --- |
| `GET /admin/commands` | 列出本进程的 admin 命令 |
| `POST /admin/execute` | 执行一条命令 |

鉴权用请求头 `X-Admin-Token`，或者 Bearer token。`ops.admin_enabled=false` 时两个端点都答 404。

demo 的**开发配置**打开了 admin，token 是 `dev-gm-token`，并写了 `allow_dev_token: true`。生产示例配置里 admin 是关的。`config check --production` 会拒绝以 `dev-` 开头的 token，所以生产部署要自己生成一个。

### 发几条命令

```bash
curl -s -H 'X-Admin-Token: dev-gm-token' http://127.0.0.1:9100/admin/commands
curl -s -H 'X-Admin-Token: dev-gm-token' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"gm.player.add_item","operator":"ops","trace_id":"t1","payload":{"player_id":100866,"item_id":2001,"count":1,"note":"客服补偿"}}'
curl -s -H 'X-Admin-Token: dev-gm-token' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"gm.mail.send","operator":"ops","trace_id":"t2","payload":{"player_id":100866,"subject":"补偿","body":"抱歉","attachment":{"type":"item","id":1002,"amount":5},"request_id":"incident-item-1","note":"故障补偿"}}'
curl -s -H 'X-Admin-Token: dev-gm-token' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"gm.mail.send","operator":"ops","trace_id":"t3","payload":{"player_id":100866,"subject":"补偿","body":"抱歉","attachment":{"type":"coins","amount":100},"request_id":"incident-coins-1","note":"故障补偿"}}'
curl -s -H 'X-Admin-Token: dev-gm-token' -X POST http://127.0.0.1:9100/admin/execute -d '{"name":"gm.world.stats"}'
curl -s -H 'X-Admin-Token: dev-gm-token' -X POST http://127.0.0.1:9100/admin/execute -d '{"name":"gm.saga.list","payload":{"status":"manual_required","limit":20}}'
curl -s -H 'X-Admin-Token: dev-gm-token' -X POST http://127.0.0.1:9100/admin/execute -d '{"name":"gm.saga.get","payload":{"id":"<上一步列表中记录的 id>"}}'
```

示例里的 `player_id` 要换成你自己环境里的玩家号，取法见下面的“填写 player_id”。

### 命令的规则

- wallet / bag / profile / mailbox / rehome 的命令由 `gm` 模块联动提供，必须带 `operator` 和 `payload.note`。命令名和完整参数见 [GM 模块](../modules/gm/README.md)。demo 自己只加场景、联盟、活动等命令。
- 命令做的事和游戏做的一样。加道具、加经验走端点用的同一个 Nest Sender。GM 加的经验让玩家升级时，同样会发奖励邮件。
- 加道具受 Player 的背包规则约束：道具必须在道具表里，数量不能超过这种道具的叠加上限。超出上限答 `bag_stack_full`，道具表里没有答 `bag_item_invalid`。GM 不会越过这些规则。
- `gm.mail.send` 走 mailbox 模块的 `gamemailbox.SendTo`，和游戏用同一个 mail 客户端、同一种 `attachment` 编码。一封邮件只带一种附件，玩家经 `MailboxClaim` 领取。发不出去的附件（比如数量不为正）在命令这一步就按参数错误拒绝。
- `gm.mail.send` 的 `request_id` 必填，是这次补偿的稳定键。用同一个 `request_id` 重试不会多发一封。`trace_id` 只用来在日志里对齐这次调用，和邮件去重无关。
- `gm.player.rehome {player_id, to, note}` 把一名玩家换到另一个服，是 rehome 模块的服务端入口（见“把一名玩家换到另一个服”一节）。它必须在玩家当前绑定的服的进程上执行，别的服答 `rehome_elsewhere`。它不受玩家的冷却和可去列表约束，但登记的换服前检查（公会 / 队伍成员、分区场景）和 account 的条件照常生效。回答 `accepted=true` 和换服 ID 表示已经受理、后台还在继续，结果用 `cmd/accountctl show-role` 查。
- `gm.saga.get` 要填**协调器记录 ID**：取 `gm.saga.list` 应答里的 `id`，或者机器人失败行里的 `saga_record`。`SendGift` 回给客户端的 `SagaID` 是业务键，用在该发送者的 `GiftStatus` 请求里，不能当 `gm.saga.get` 的 `id` 用。
- `gm.saga.list` 按 `manual_required` 筛选时，只列需要人工介入的记录。`gm.saga.list` 和 `gm.saga.get` 都是只读查询，不会重发赠礼。

### 填写 player_id

`player_id` 收两种写法：

- 客户端看到的唯一 id，也就是 `EnterGameResponse.PlayerID`，同时是邮件的收件人 id。
- Mongo 里 Player 文档的 `_id`。它是完整实体 id，比唯一 id 多了 kind / category 位。

两者不能混用。把 `_id` 当唯一 id 再包一层，得到的是一个不存在的实体，命令报 `entity aggregate not found`。响应里会同时给出 `player_id`（唯一 id）和 `entity_id`。

唯一 id 由 account 服务 Redis 里的计数器 `<account.key_prefix>:player_id` 分配。生成配置下这个键是 `roost:<项目名>:account:player_id`。在同一份 Redis 上反复起 demo，id 不会从 100001 重新开始。所以不要猜，从 `EnterGame` 的响应或 Mongo 里取。

计数器和账号、角色、服务器记录放在同一个前缀下。同一个 Redis db 上前缀不同的两份部署各数各的。

### 重载配置表

配置表重载不走 GM 命令。configdata Mod 自带 `configdata.reload`、`configdata.rollback`、`configdata.status` 三条命令，由框架登记，和 `hotcode.*` 用同一套 token 与审计。

```bash
curl -s -H 'X-Admin-Token: dev-gm-token' -X POST http://127.0.0.1:9100/admin/execute \
  -d '{"name":"configdata.reload","payload":{"reason":"改价"}}'
```

应答里有新版本号和哪些表变了。重载只读 `configs/data` 下的 JSON。如果你只改了 `configs/table` 的 CSV、没跑 `roost generate`，应答是 `changed=false`，message 里写着 `no table changed`。

开关表（`feature_flag.json`）也经这条命令生效，并且会覆盖 `gm.flag.set` 在进程内做的改动。

### admin 命令表与 webroute 的分工

admin 命令表就是框架留给运维面的位置。Wiring 的 nats / bus 也把 DLQ 命令登记在这里。放在这里可以共用鉴权、开关和 `/admin/commands` 的自描述。`webroute` 留给面向玩家和第三方的 HTTP 接口。

## World 的职责

### 计数

World 有自己的 DAO（`PlayersEntered` / `MatchesFormed`）和 `Stats` 组件。

- `RecordEnter` 在 EnterGame 之后调用，`RecordMatch` 在 Commit 之后调用。每次都是一次独立的 Nest 调用，因为 Player 与 World 是不同实体、不同锁档。
- `WorldStats` 是一个带返回值的读 handler。值在锁内读出、出锁后返回，端点从不直接碰 World。
- `RecordEnter` 是投递（`Send_RecordEnter`），登录不等它。

登录不等这笔计数，是因为 World 只有一个，每次登录都经过它，而 Nest 让同一实体的下一条消息等上一条做完。`RecordEnter` 声明了 `durability=pipelined completion=async`：下一条在本条入队后就开始，回复仍在持久之后。登录只投递这笔计数，登录潮里计数在 World 上排队补记，不占登录的请求预算。登录潮的测量见[登录潮性能基准](../docs/performance/README.md)。

### 活动关窗定时器

World 还有一组持久定时器：`Timer` 组件，类型号 2006。目前只有一种用途，就是活动窗口的关窗阶段。

这组定时器是**手写**的，没有用 `roost add timer`。demo 是手写的参考实现，生成器只生成框架内容。手写的只是适配层，期限、触发与驱动都用框架的 `framework/nest/entitytimer`。所以这一节也是“不用生成器时怎么接这套驱动”的写法。

| 文件 | 内容 |
| --- | --- |
| `game/entities/world/timer_component.go` | `TimerComponent`（持有 `entitytimer.Host`）；`worldTimerStore`（`WorldDao.Timers` / `TimerSeed` ↔ `entitytimer.Store`）；`TimerDriver`（`entitytimer.NewDriver`，投给 `TimerTickHandler`）；回调入口 `onActivityPhase`（只交给组件）；World 上的节点适配 `ArmActivityPhase`（只建节点） |
| `game/components/activityphase/` | `ActivityPhase` 组件（类型号 2102，`view.ActivityPhase`）：`Schedule` / `Pending` / `OnDue`，关窗的业务 |
| `game/handler/tick_world_timers.go` | `handlerTickWorldTimers`：在 World 锁内调 `TimerComp().Tick(业务时间)`，`rollback=undo durability=strict` |
| `internal/service/game/activity.go` | `startWorldTimers`：`Bind(Nest 客户端, 只读实体查找)` → `Start`；`Shutdown` 里 `Stop` |

这套驱动的行为：

- 期限只存在 DAO 里。每次调用从 `WorldDao.Timers` 现建调度器，钩子写回，用完丢弃。武装和触发与所在的事务是同一条 WAL 记录，回滚就是 DAO 的回滚。重启后从存储重建；停机期间到期的关窗节点，在 World 加载后补触发一次，框架不追帧。
- 不轮询。驱动只记“已加载 World 的最早期限”，到了才经 Nest 准入通道投一次 Tick。索引在事务提交后才更新。服务里不需要每秒发 `Sync_TickWorldTimers` 的循环。
- 定时器是实体的基础设施，回调是组件的业务。这和 `roost add timer` 以及 turn、activity 模块的分法相同：定时器组件只登记、Tick、把到期节点交给组件，关窗的规则在 `ActivityPhase` 组件里。
- 回调不做 I/O。`ActivityPhase.OnDue` 只记一条 `activity.phase_due` effect，提交后由服务里的消费者去调协调器。记不上就返回 30s 后重试，节点保留。
- 每个进程都武装同一个窗口。`ActivityPhase.Schedule` 按活动 id 幂等，第二次调用返回已有节点，重启不会多出节点。

驱动在 `Service.Init` 的开头、`EnsureWorld` 之前接上。驱动按业务时钟记录加载时刻、判断停机期间有没有错过期限，所以必须在 World 第一次加载之前就位。业务时钟不用单独设置：驱动读 `fctx.Now`，进程业务时钟由 App 启动时按 `time.logic_offset` 设定。生成工程由 `wiring/entitytimer` Mod 在 Provide 阶段做这件事。demo 是手写的，能放在 Init 开头，是因为 World 只在 `EnsureWorld` 加载，而玩家请求在写闸门发布之前全被拒绝。

停止放在 `Shutdown`。App 先停 Service、再停 Mod，所以投递中的 Tick 仍然有 Nest 可用。

相关测试：

| 测试 | 覆盖 |
| --- | --- |
| `timer_component_test.go` | 重启后照样触发、回滚、过期立即补、同期限按优先级再按登记顺序、未知类型告警计数、非法节点只在正常事务里清理 |
| `tick_world_timers_test.go` | handler 名与驱动一致 |
| game 服务的 `TestTheWorldTimersRunOnTheBusinessClock` | 驱动投递带业务时间 |

## 机器人压测

机器人压测同时也是回归测试。

### 跑起来

```bash
go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server -sid 1000   # 环境准备时一次：account 得知道这台服（make dev-run 已代做）
make loadtest LOADTEST_COUNT=20                                                                 # 等价于下面这行
go run ./cmd/loadtest -endpoint 127.0.0.1:7000 -count 20 -metrics-addr 127.0.0.1:9300 -account-nats nats://127.0.0.1:4222
```

**`-count` 要给偶数**，因为 duel 是两人一组。

**`-count` 不要超过 `player_access.tcp.max_connections_per_ip`（默认 128）。** 机器人全从一个 IP 来，超出的连接在握手前就被 server 关掉。机器人这边报 `connect: auth send: robot session: closed`，server 侧计入 `player_tcp_connection_rejected_total{reason}`。这是上限在起作用。要压更多机器人，就在 game 配置里调高它。

常用参数：

| 参数 | 缺省 | 作用 |
| --- | --- | --- |
| `-endpoint` | `127.0.0.1:7000` | player TCP 地址 |
| `-count` | `10` | 机器人数量（`make loadtest` 的 `LOADTEST_COUNT` 缺省也是 10） |
| `-login` | `bus` | 登录方式：`bus` 或 `portal` |
| `-account-nats` | `nats://127.0.0.1:4222` | `-login bus` 时 account 服务所在总线的 NATS 地址 |
| `-portal` | `http://127.0.0.1:8081` | `-login portal` 时登录入口的地址（`config.account.yaml` 的 `web.addr`） |
| `-server-id` | `1000` | 角色建在哪个服 |
| `-metrics-addr` | 空 | 在 `http://<addr>/metrics` 上提供本进程的指标 |
| `-max-p95` | `16` | 场景耗时 p95 的上限，单位秒 |
| `-p95-exclude-group` | `saga` | p95 门槛除去这个组的步骤；给空字符串就按整场景判 |

### 两种登录方式

机器人用真实凭据登录，`-login` 选登录方式。

**`bus`** 是缺省方式，上面三行命令用的就是它。压测进程里起一条 bus，用 account 的 typed 客户端依次调用：

1. `Login`：demo 渠道，凭据 `demo:<open_id>`。
2. `CreateRole`：建在 `-server-id` 上。
3. `SelectRole`。

然后以 `session:<player_id>:<token>` 握手。每次运行都用新的 open id，因为一个账号在一个服务器上只能有一个角色。这是登录服务器走的路，不经登录入口。这样的会话发 `EnterGame` 就是“加载或创建”。`make dev-smoke`、`make loadtest`、`scripts/` 下的演练与性能基线都用这种方式。

**`portal`** 是客户端走的路，只用 HTTP，不需要 bus：

```bash
go run ./cmd/loadtest -login portal -portal http://127.0.0.1:8081 -count 20
```

每个机器人这样登录：

1. 对登录入口发三次请求：demo 渠道登录，确认清单里有 `-server-id`，拿进服票据。
2. 以 `enter:<进服票据>` 握手。
3. 等服务器推来的 `EnterStatus`，最多等 1 秒。它只是告知，没等到就当作要新建。
4. 需要新建时发 `EnterCreate`。名字是 `r<本次运行的随机串>_<机器人序号>`，不超过档案的 16 个字符。已经建成的会答 `enter_created`，同样算通过。
5. 发 `EnterGame`，玩家号取自它的应答。

两种方式用同一份场景文件：`enter_game` 这个动作由所用的登录方式登记。整条链路见[登录](#登录入口--握手--先新建--进入)一节。

### 场景步骤

每个机器人按这个顺序走：

1. `connect`：握手凭据是 account 签发的票据。
2. `enter_game`：GetOrCreate Player。
3. `add_item`。
4. `add_exp`：升级，触发奖励邮件。
5. `join_queue`。
6. `wait_push`：等服务端推送的 `MatchFound`（msg 10100）。10s 超时后退回每 250ms 一次的 `poll_match`，这是一个 `selector` 节点。
7. `world_stats`：两个计数都必须大于零。

`scene_expect` 之后是改名三步，用的是 profile 模块的 `ProfileRename`：

- `profile_rename` 请求名字 `" rn<玩家号> "`，应答里存下的名字必须是去掉首尾空白的那个。
- `profile_rename_refused` 请求 17 个字符的名字，必须答 `profile_name_long`。
- `profile_name_expect` 等本人同步视图里的名字变成第一次存下的那个。被拒的那次什么都没写。

最后一步 `scene_alive` 检查服务端还在给这个客户端复制：机器人给自己 `add_exp 1`，这次改动 10 秒内没有作为帧回到自己的 subject 上就失败，报 `scene_alive: … the server stopped replicating to it`。原因在 game 日志的 `scene: push to player failed, its replication session was closed` 里。

### 判定与报告

任何一步返回非零 code，或者 `error_rate` / `p95` 超过阈值，进程以非零码退出，并打印 JSON 报告。退出前最后一行点名违反的阈值、实际值、上限和样本数，例如：

```
threshold violated: p95 = 17.2s > max 16s (10 samples)
```

`p95` 由翻倍桶估计，结果收在最快与最慢的机器人之间。10 个机器人及以下时，它就是最慢的那个。缺省的 `-max-p95 16` 约为健康运行的两倍：单 sid 7～8s，两个 game 同机约 10s。

这条门槛判的是**除去 saga 组之后**的场景时间（`-p95-exclude-group saga`），阈值在报告里写作 `p95_excluding:saga`。场景里的 saga 状态轮询都标了 `group: saga`。saga 只看成败，没到期望终态照样算失败。等它完成花的时间列在报告的 `groups.saga` 里，不参与门槛。给 `-p95-exclude-group ''` 就回到整场景的 `p95`。没有 saga 组的场景，两者相同。

### 登记服务器

`CreateRole` 会拒绝未知或未开放的服务器，所以环境准备时要先登记 1000 服：

```bash
go run ./cmd/accountctl -config configs/service/config.account.yaml upsert-server -sid 1000
```

**`UpsertServer` 故意不在 account 的 RPC 接口上。** 登记和开关服务器改变的是所有玩家能登录什么，game 进程无权做。如果把它放在 Login 同一条总线上，任何能到达 account 的进程都能关服。所以 demo 给了操作员工具 `cmd/accountctl`：它直接打开 account 服务自己的存储，把区服记录持久写进 etcd。账号、角色和人数仍在 Redis，所以它两样都要连。

`-config` 读 account 进程用的同一份配置：etcd 与 Redis 的地址和凭据（含 `_env` 写法）、Redis Cluster、`account.key_prefix`、`time.business_timezone` 和 `account.services`。口令不用出现在命令行上。不带 `-config` 时可以改用手工连接旗标（`-etcd-endpoints`、`-etcd-username`、`-etcd-password`、`-redis`、`-redis-cluster`、`-redis-username`、`-redis-password`、`-redis-db`、`-prefix`），两种写法不能混用；什么都不带时用本机开发的缺省值。etcd 地址或前缀填错不一定报错，只是写进了另一套部署的键里，登记之后用 `show-server` 确认。

### loadtest 的代码结构

- runner、场景树、动作注册和阈值门都是框架的 `robot` 包。`cmd/loadtest/main.go` 只做三件事：注册本工程的消息（`action.MustRegisterCall`，加一个把泛型 Marshal 路由到生成的 pb 函数的 codec），加载 `loadtest/scenarios/*.yaml`，把 flag 变成一个 `loadtest.Profile`。
- `loadtest/playertcp` 只登记 robot 公共传输层的 player TCP 拨号器（`transport.DialPlayerTCP`）。线协议和序号关联都由框架的 `robot/transport` 维护，工程里只留业务鉴权入口 `AuthPacket`。
- 生成的 pb 类型没有 `GetCode()`，`RegisterCall` 的自动 code 检查不会生效。每个 call 要在 `OnResp` 里自己查 `Code`。

### 服务端的 EnterGame 与匹配推送

- `enter_game` 不是 Nest handler。Nest 处理的是已存在的实体，而第一次登录时 Player 还不存在。创建 Player 是生命周期操作，端点直接走 `PlayerLifecycle.GetOrCreate`。所以这条协议只用 `roost add protocol` 生成，控制器方法是手写的。
- `EnterGame` 的协议与 controller 域来自 enter 业务模块。`-template game-demo` 生成时会装 [enter 模块](../modules/enter/README.md)（见 `demo.go` 的 `demoModuleSteps`），协议绑在 `enter` 域上。demo 的进入流程比“加载或创建 Player”多得多：绑定的服、登录预算、场景、已付订单、公会、公告。所以 demo 覆盖了模块的两个文件：`protocol/def/enter_game.go` 和 `game/controllers/enter.go`。后者的 `HandleEnterGame` 只把请求交给 demo 的适配层，适配层调用 `gamelogin.EnterSessionWithPlacement`，检查与钩子都由它统一调用。
- 首次初始化仍由模块执行。`GetOrCreate` 之后发一次 `EnterInit`，响应里的 `First` 表示这一次是不是首次。demo 的新玩家初始化写在 `game/modules/login/enter_first.go`，覆盖模块的缺省版本：新玩家落库的位置写成世界场景的出生点，和“建成了”的标记在同一笔事务里。加载或创建、新建两条路都经过它，只执行一次。demo 不发初始道具或金币。
- 进入钩子照常执行。之后调用 `gamelogin.RunEntered`，带着会话的 claims。聊天上线、拉全服邮件分别是 chat、mailbox 与 enter 的联动登记的，不写在 demo 的进入流程里。
- 登录有预算。传输层给每个请求 `player_access.tcp.dispatch_timeout`，与 `nest.request_timeout` 对齐。EnterGame 的归属 Claim 加 GetOrCreate 另用 `player_access.tcp.login_timeout`，默认 2s，不大于 dispatch。冷加载要等该玩家已准入的事务投影到库，库不可用时这个等待不会自己结束。超出预算回 `login_timeout`（100021），连接不会被挂住，客户端重试即可。超时只停止等待，不撤销任何已准入的事务，共享的加载 flight 也不会因为一个等待方离开而取消。
- 成组后推送。matchmaker 在 Commit 成功后经传输层 `Runtime.PushPlayer` 给每个成员推 `MatchFound`。它在协议里是一个没有请求的 notify 方法，生成的 bind 注册它的编码器。推送会到达该玩家**所有**已认证的会话。玩家已下线时，推送失败只记 debug 日志。票据里仍然有 match_id，`PollMatch` 是兜底：推送是捷径，事实以票据为准。

## 实体锁档与跨实体事务

`entity.EntityCategory` 的值就是锁的获取顺序，低的先锁：

Remote(1) → World(2) → PlayerScoped(3) → Player(4) → Other(5)

生成器默认把新实体放在 Other。持有 Other 之后什么都锁不了，所以对还没决定顺序的实体来说这是安全的默认值。

demo 把 Player 放到 `EntityCategoryPlayer`，World 放到 `EntityCategoryWorld`，因为 `AddExp` 是一个**两实体事务**：

```go
handlerAddExp(target view.IProfileEntity, stats view.IStatsEntity, amount int64)
```

Player 加经验升级，World 累计 `ExpGranted`。两处变更进同一条 WAL 记录，要么都落库，要么都不落。Nest 按档位加锁：World 先、Player 后。生成的 Sender 变成 `MultiSync_AddExp(ctx, target, stats, amount)`，一个实体传一个 id。`roost add endpoint` 只接单实体 handler，所以这个端点是手写的。

**档位编进了实体 id。** 改一个 kind 的 category 会改变它所有实体的 id，已落库的文档全部对不上。所以档位要在第一条文档落库之前决定一次，之后再改就等于一次数据迁移。

### 公会名字

公会名字的规则只写在 `alliancerule.ValidateName` 一处。空、全空白、超过 48 字节、含控制字符、非法 UTF-8 都拒绝为 `alliance_name`。`found_alliance` 端点第一步就调用它，在扣建盟费、启动 saga 之前拒绝。alliance 服务的 `Found` 再按同一规则判一次。

敏感词和全服唯一是业务规则，框架不处理，demo 也没有实现。两个公会可以同名，靠联盟号区分。

- 敏感词检查加在 `ValidateName` 同一处。
- 需要全服唯一的名字时，用框架已有的占名原语 `service/directory`，由 `wiring/directory` 装配，用法见 [Service 篇](../docs/services/domain-services.md)的“关键业务边界”一节。建盟前先 `Reserve` 占名，成功后 `Commit`，失败 `Cancel`。预约带过期时间，进程中途崩溃时名字到期自动释放，不会被永久占住。

## 登录：入口 → 握手 → 先新建 → 进入

登录由三个业务模块提供，它们排在 `demoModuleSteps` 的末尾：

- [login](../modules/login/README.md)：握手的认证器、account 的协作者和 `cmd/accountctl`。
- [portal](../modules/portal/README.md)：客户端够得着的登录入口。
- [servertime](../modules/servertime/README.md)：服务器时间。

demo 不带自己的认证器和 account 协作者。四个角色的分工是：account 签发与校验全部票据，只映射账号 ↔ 玩家号；入口给清单与进服票据；握手只问 account；角色名与玩家数据由游戏服建。细节见 portal 的 README。本节只写 demo 在这些模块之上做了什么。

### 用 curl 走一遍

先 `make dev-run`。它在服务都起来之后会用 `cmd/accountctl` 登记 1000 服。

登录入口挂在 account 进程的 `web.addr` 上，开发配置里是 `127.0.0.1:8081`。`configs/service/config.account.yaml` 末尾带着两段开箱可用的配置：

- `login.dev_token: dev-local`
- `portal.servers`：`"1000": 127.0.0.1:7000`，指向本机这台 game。

**这两段只在开发配置里。** 生产示例和 k8s Secret 示例里都没有。生产配置里写了开发令牌，account 进程不会启动。

```bash
curl -s -X POST http://127.0.0.1:8081/portal/login -H 'Content-Type: application/json' \
  -d '{"channel":"demo","open_id":"alice","credential":"demo:alice"}'
# {"ok":true,"account_ticket":"at2.…","account_ticket_expires_at":…}

curl -s -X POST http://127.0.0.1:8081/portal/servers -H 'Content-Type: application/json' \
  -d '{"account_ticket":"at2.…"}'
# {"ok":true,"recommended_server_id":1000,"servers":[{"server_id":1000,…,"status":"open","addr":"127.0.0.1:7000","addr_source":"directory","role":null}]}

curl -s -X POST http://127.0.0.1:8081/portal/enter -H 'Content-Type: application/json' \
  -d '{"account_ticket":"at2.…","server_id":1000}'
# {"ok":true,"ticket":"enter:et1.…","server_id":1000,"serving_server_id":1000,"expires_at":…,"addr":"127.0.0.1:7000","addr_source":"directory"}
```

第一步也可以用登录模块的开发渠道：`{"channel":"dev","open_id":"bob","credential":"dev-local"}`。

拿到的 `ticket` 就是握手帧里出示的票据。之后的 `EnterStatus` / `EnterCreate` / `EnterGame` 需要一条真的连接，用 `go run ./cmd/loadtest -login portal -count 2`。

### 跑完整演练

仓库里的 `scripts/test-demo-login.sh` 把整段演练做成了可重复的脚本。它依赖 `scripts/mirror-local.sh up` 生成的 env.sh 提供私有依赖，然后依次：

1. 生成本工程，开发配置改指私有依赖，端口整体平移。
2. `make dev-run`。
3. 跑上面的 curl 三步，外加开发渠道和错误凭据。
4. 跑机器人 `-login portal`（新号与老号）和总线登录，各两轮。
5. 最后经独立 Gate 再跑一遍，见下面的“放到独立 Gate 后面”。

离线测试：

| 测试 | 覆盖 |
| --- | --- |
| `services/account/portal/dev_walkthrough_test.go` | 在工程自带的开发配置上走 curl 三步：入口的 `Start` 读那份配置文件，两个渠道各走一遍，拿到的票据能握手成功 |
| `cmd/loadtest/portal_login_test.go` | 机器人 `-login portal` 的凭据段（三次 HTTP 与握手票据），以及握手之后的几种情况：告知要新建 → `EnterCreate` → `EnterGame`、告知不用新建、告知带码、告知没来、`EnterGame` 带码。后者对着按脚本应答的游戏服 |
| `cmd/loadtest/profile_rename_test.go` | 机器人的改名三步 |
| `game/controllers/player_enter_login_scenario_test.go` | 整条链路落在 demo 登录流程上：真实的 account（内存存储）、登录模块的认证器与告知、demo 的 `EnterGame` / `EnterCreate`、真实的 Nest；持久层、驻留表与传输使用内存模拟实现 |

### 握手：两种票据

`internal/access/player/tcp/auth.go` 是登录模块写下的接线，票据规则在 `game/modules/login/login.go`。

| 票据 | 用途 | 怎么校验 |
| --- | --- | --- |
| `enter:<进服票据>` | 登录入口那条路 | 认证器把票据交给 account 的 `EnterServer`，按“账号 + 服”解析玩家号，没有映射就新建 |
| `session:<player_id>:<token>` | 机器人的缺省方式和演练脚本 | token 由 account 签发（`Login` → `CreateRole` → `SelectRole`），经 `ValidateSession` 校验 |

两种票据下，会话里的身份都取自 account 返回的角色，而不是票据本身。没有“直接报玩家号”的调试旁路。

握手成功与否只看 account。承载服不是本服的角色、正在换服的角色，认证器只记录、不拒绝，因为握手失败时客户端拿不到原因。码由进入的那一步给出。

认证器还有这些规则：

- account 给不出结论（不可达、超时）和票据被拒绝，分开记日志。
- 票据首尾带空白、玩家号不是规范的十进制写法、account 返回的角色没有区服，都拒绝。
- 会话号用 `gateway.NewBroadcastID()` 生成。

认证器写进会话的 claims 有一部分由 demo 自己读取，即登录端点用到的 `BoundServerID`。`internal/access/player/tcp/login_claims_test.go` 钉住两边对得上。

脚手架把 `player_access.tcp.enabled` 设成 true，所以 `roost project doctor -workflow player-tcp` 在刚生成的工程上全绿。

### 进入：EnterGame 与 EnterCreate

协议、“先新建”的规则和会话激活后的告知都属于 enter 模块。demo 覆盖了模块的 `game/controllers/enter.go`，把两个端点（`HandleEnterGame`、`HandleEnterCreate`）里要装载 Player 的事交给 demo 的玩家端点：`game/controllers/player_enter_game.go` 和 `player_enter_create.go`。`EnterGame` 的顺序由 `EnterSessionWithPlacement` 统一管理，新建仍用 `Create`。

demo 提供两个加载适配和一个进场步骤，整个顺序是：

1. 归属（`boundHere`）。会话记的承载服不是本进程的 sid，答 `player_elsewhere` 并带上 `owner_sid`。会话没有记承载服，答 `player_elsewhere`，`owner_sid=0`。这一步在任何别的检查之前，不问驻留表，也不装载。两个端点相同。
2. 进入前检查（`gamelogin.RunEntering`）。包括 rehome 模块的“正在换服 / 已经换走”，以及登录模块与 enter 的联动（和第 1 步是同一个比较）。
3. 接入服务。驻留表 `Serve`，在登录预算内（`player_access.tcp.login_timeout`）等上一份副本卸载，并复核迁出表。
4. 装载。由 enter 模块按会话选一条路，demo 里不再判断 `CreateFirst`。这条规则是登录模块与 enter 的联动登记的，针对的是进服票据握手的会话。
   - 会话令牌握手的会话：`EnterGame` 加载或创建，并做首次初始化。机器人的缺省方式和演练脚本走这条路。
   - 进服票据握手的会话：`EnterGame` 只装载、不创建。没有档、或者有档但没建成，答 `enter_need_create`，什么都不写。客户端接着发 `EnterCreate{name}`：名字先过档案模块的规则（enter 与 profile 的联动，不合规的在建档之前就被拒），然后建档，名字、首次初始化与“建成了”的标记在同一笔事务里。再发 `EnterGame`，这一次 `first=true`。已经建成的再发新建，答 `enter_created`，名字不变。
5. 初始化之后。World 计数只投递。请求已过期就答 `login_timeout`，不发通知。否则：
   - 普通地图先落位再 `Join`，保留原有的拒绝码，普通视野失败时只告警。
   - 分区场景直接按已认证的连接进场。Base 未准入、连接已经旧了、或者视野没接好，都不答登录成功，也不发进入后通知。
   - 只有放置成功（或者普通地图允许的告警情况），才执行进入后钩子并投递登录公告。

写闸门（`PlayerOwners.AdmitMessage`）豁免 `EnterGame` 和 `EnterCreate`：新号在建成之前，`EnterCreate` 是第一条要装载 Player 的消息。豁免不建立驻留记录，记录仍然只由端点里的 `Serve` 在核对归属之后建立。

握手成功、会话激活之后，服务器推 `EnterStatus{code, reason, need_create}`，告诉客户端要不要先新建。协议在模块的 `protocol/def/enter_status.go`，推送逻辑是 `game/controllers/enter.go` 里的 `Announce`，demo 覆盖这个文件时原样保留了它。

- 本服不该服务这条会话时，推送带上那个码，300 毫秒后断开该玩家在本进程的连接。
- **会话令牌握手的会话也会收到这条推送**（`need_create=false`）。不认识它的客户端应当忽略。
- 它只是告知，结论以 `EnterGame` / `EnterCreate` 的应答为准。

### account 这一侧与 accountctl

account 的协作者来自登录模块：

- 开发登录：渠道 `dev`，凭据是 `login.dev_token`。
- 玩家号：account 的 Redis 里 `<account.key_prefix>:player_id` 的 `INCR` 计数器，从 100001 起。
- 名字规则和指标。

demo 只覆盖模块留给工程的渠道入口 `services/account/login_channels.go`：加了 `demo` 渠道，凭据必须是 `demo:<open_id>`，其它渠道一律拒绝。返回的是它确认过的身份，而不是提交上来的那份。

> **警告**：`demo` 渠道不是身份校验，任何人都能以任何账号登录。上线前要换成对平台的真实调用。它不看配置，哪份配置下都开着。装了 portal 之后，够得着入口的人都能用它；入口缺省只听 `127.0.0.1`。

`cmd/accountctl` 的 `main.go` 是模块的，demo 没有覆盖。demo 多出来的命令经模块的 `registerCommand` 登记在 `cmd/accountctl/operator.go`。连接参数写在子命令之前：通常只写 `-config configs/service/config.account.yaml`，读 account 进程的 etcd、Redis 与 `account.key_prefix`；也可以改用手工连接旗标（见上文“登记服务器”），但不能和 `-config` 混用。命令时限用 `-timeout`：一般命令缺省 10s，`refresh-population` 缺省 10m，`rebuild-population` 缺省 1h。

| 子命令 | 来源 | 作用 |
| --- | --- | --- |
| `upsert-server -sid N [-name NAME] [-status open\|maintenance\|full\|closed] [-region R] [-service GAME_SERVICE] [-tags a,b] [-first-opened-at RFC3339]` | 模块 | 登记或修改一个服。`-sid` 必填，`-region` 缺省为空；`-first-opened-at` 是实际首次开放的时刻（带时区、精确到秒） |
| `show-server -sid N` | 模块 | 查看一个服 |
| `list-servers` | 模块 | 列出全部服 |
| `revoke-game-tokens -account ACCOUNT_ID` | 模块 | 吊销一个账号的游戏 token |
| `ban -account ACCOUNT_ID -note TEXT` / `unban -account ACCOUNT_ID -note TEXT` | 模块 | 封禁 / 解封账号 |
| `population -game GAME [-mode periodic\|live] [-sids 1000,1001]` | 模块 | 注册数、各服角色数与在线数。`-mode live` 现问各服进程，要用 `-config` 且其中写了 `nats.url` 或 `nats.url_env`；NATS 连不上时在线数输出为未知，其余照常 |
| `refresh-population -game GAME` / `rebuild-population -writers-stopped` | 模块 | 立即重算人数快照 / 停写维护窗口里重建人数索引 |
| `merge-server -from A -into B -note TEXT [-dry-run]` | demo | 记录一次合服 |
| `unmerge-server -from A -note TEXT` | demo | 撤销合服记录 |
| `show-role -player P` | demo | 查看一个角色的绑定，也用来查换服结果 |
| `transfer-role begin -player P -to B -note TEXT [-id ID] [-ttl SECONDS]` / `transfer-role commit\|abort -player P -id ID -note TEXT` / `transfer-role list [-from SID]` | demo | 把一个角色换到另一个服的手工兜底 |

平时由源服的 game 进程经总线发起并提交换服，源进程没了或卡住时操作员才用 `transfer-role`。`transfer-role commit` 只能在源服不再写这名玩家之后执行：源进程已经卸载了他，或者进程已经退出并且对它的 WAL 目录跑 `sidmove wal-drained` 通过。提前提交会让两个进程同时写一名玩家。

### 服务器时间

servertime 模块提供两条协议：客户端用 `ServertimeSync` 拉取，进入游戏时服务器推 `ServertimeNow`。内容是业务时间、当前业务日、下一次每日重置的时刻。

### 放到独立 Gate 后面

demo 缺省用嵌入 TCP。独立 Gate 部署下 Gate 与 Game Ingress 各认证一次，差别见 login 模块 README 的“边界”一节。

生成器不生成 Gate 进程。仓库的演练工具给了两个小程序：

- `scripts/testdata/demo-drill/ingress.go.txt`：与本工程的 `main.go` 相同，只是 `bootstrap.NewWithOptions` 带上 `GameIngress`，配置里 `player_access.tcp.enabled: false`。
- `scripts/testdata/demo-drill/gate.go.txt`：NATS、etcd、account 的客户端，加 `gatewiring.NewGateMod`，用缺省认证器。

`scripts/test-demo-login.sh` 的最后一段用它们把 game 1000 换到 Gate 后面，再跑机器人。合服演练 `scripts/test-demo-merge.sh` 经 Gate 登录原服已并入的角色。

## 社交队伍模块

社交队伍来自 `team` 模块，普通场景也能用。先 `TeamCreate`，再 `TeamInvite` / `TeamAccept`。回复的成员信息在 `TeamResponse.Info` 里。

| 规则 | 缺省 |
| --- | --- |
| 每队人数上限 | 8 |
| 同时有效的邀请 | 64 |
| 邀请期限 | 60 秒 |

这些规则归生成工程的 Team 业务文件。分区场景配置里原来的 `team.max_members` / `team.invite_ttl` 已经不再使用。

分区场景保留了队伍面板：

- team 组件在同一笔 Player 事务里发布实体事件 `event.TeamChanged`。
- demo 的 Player 监听它（`game/entities/player/cell_team.go` 的 `OnTeamChanged`），更新 Player 投影，再由 cellworld 的提交后通知发出去。
- TeamSync 周期重读仍然兜底。

`cellworld.team` 只控制 `snapshot_every` / `resync_every`。Player 的持久队伍引用统一为 `PlayerDao.Team.TeamID`。无缝场景的 drill 也用这套新协议。

普通场景里旧的 duel/ranked → lockstep battle 匹配仍然保留。它和新的 `matchmaking` → `matchroom` → `turn` 是两条不同的玩法链路，后者用在 turn-pvp 配方里。

## 限制

### 示例范围

- demo 在本机跑通只说明这些示例路径能组合运行；部署模式、远端故障和完整 SLG 玩法要在你自己的环境里验收。
- 升级邮件链的模块场景使用 Nest 运行时、生成 DAO 与内存模拟提交器，消费重放用 mail 服务的内存存储；真实 JetStream / Mongo / Redis 的联合路径要你自己跑。
- purchase 的商品表和模拟渠道只是 demo 规则；上线前要接入真实支付渠道。

### 邮件、聊天与副本

- 邮件预留成功但发放前进程崩溃时，邮件被占到租约到期，玩家要等，但什么都不会丢。
- `CommitClaim` 丢失时，账本挡住的是重复发放，挡不住重复尝试；mail 服务会看到同一封邮件再次被预留。
- 邮件账本在过期后再过 `mailbox.ledger_prune_grace` 就忘掉这封邮件；game 进程之间的业务时钟差要保持在这个宽限以内，不要把宽限调得比时钟差小。
- chat 的 `System()` 无条件授予系统权限；如果总线对不可信的一方可达，要改成检查调用者身份。
- chat 的在线名单 `Presence` 是每个进程各自的；部署多个 game 进程时，改为订阅 chat 的流或走同步总线（syncbus），不要从内存扇出。
- 公会群聊（group 频道）没有接，当前一律拒绝。
- `session.Finish` 和发奖不是一个事务：进程死在两步之间时 run 已终态、经验没发；重试 FinishDungeon 会补上，但生产要自己保证重试不依赖客户端。
- session 进程默认不在后台扫已准入的过期 run，过期 run 由同一 owner 的下一次 Enter 惰性处理；要及时释放资源，用 `WithSweepOwners` 提供 owner 列表。

### saga、送礼与公会

- 送礼的 deliver 步骤和邮件不在同一笔事务里，被回滚的尝试可能已经发出邮件，所以 mail 服务必须按 RequestID 去重。
- 载荷解不出来的 saga 命令没有事务可以承载拒绝，只能靠重投与 deadline 收场。
- saga 步骤超时（`saga.step_defaults.timeout`、`saga.steps.<类型>.<步骤>.timeout`）必须短于步骤消费者的 AckWait（30 秒），否则配置检查和启动都会报错；超时更长的尝试会在还没跑完时被重投给另一个消费者。
- 退款被拒（例如退回时叠加已满）时赠礼停在 `manual_required`，需要运维在 `gm.saga.list` 里查看并处理。
- 公会成员变化通知至多一次，丢了不重发，只能从日志和 `alliance.member_notice_lost_total` 发现；玩家下次进入时由对账修正展示。
- 联盟登录对账遇到超时或网络错误时保留旧的公会展示，要等下一次对账才修正。
- HomeSID 只是尽力而为的通知地址；快速往返换服后可能短暂指向旧服，由下一次对账修正。
- alliance 进程重启会丢掉内存里的预约到期回调，过期预约要等下一个碰到该守卫的请求才自愈。
- demo 没有实现公会名的敏感词和全服唯一，两个公会可以同名；需要时在 `ValidateName` 里加敏感词，用 `service/directory` 占名做全服唯一。

### 地图、移动与同步

- 位置每 10 秒落库一次，进程崩溃可能丢掉最后不到 10 秒的走动。
- `actor.WorldTime` 和 `actor.Ground` 是进程级的，一个进程只能有一张地图；多场景的游戏要在进入场景时为成员构造行为组件。
- 怪物没有追击与回巢、不占地，也没有战斗伤害，只有 GM 的“杀掉”。
- 生成的字段掩码常量是 DAO 包私有的，别的包里的 packer 不能按字段裁剪同步内容，所以 demo 没有配同步档位；需要档位时得先解决字段掩码的可见性。
- 原因一直存在的编码失败（例如某个实体始终超过帧上限）会让玩家反复被踢、重连，要靠 `player.sync.session_lost_disconnect.total` 和 Warn 日志发现。
- Join 打开复制会话的重试用尽或被拒绝时，玩家留在场景但看不到自己的视图，要等下次登录；用 `scene_session_open_failed_total` 监控。
- 一个实体运行时只能接一处同步：工程另用 `NewModWithEntitySync` 或 self_sync 时，Nest 启动会报观察者冲突。
- loadtest 里没注册解码器的 PB 推送消息会被静默丢弃。

### 数据、合服与换服

- 实体的 category 编进了实体 id，第一条文档落库后再改 category 等于一次数据迁移，要在落库前定好。
- 合服时，如果两个服的普通场景是同一张图（块坐标与锚点相同），`sidmerge migrate` 把 A 的 `<库>_<A>` 拷进 B 时块与建筑的 `_id` 相同、内容不同，会整体停止并逐条报告冲突；先决定 A 的图怎么处理（丢弃、换图号或另开一张图）再重跑，terrain 模块按服分库的块与建筑也一样。
- 换服的 demo 用例都是离线的（使用内存模拟提交器与模拟的实体交接），两个真实 game 进程加 account 的端到端换服没有用例覆盖，上线前请自己演练。
- 开着分区场景的服拒绝所有换服申请，因为 CellPlayer 还不能交接；这类服上的玩家目前无法换服。
- 迁出表不持久化，进程重启后玩家归属要问 account；account 不可用时 saga 步骤会在本服重投。

### 排行榜、活动与属性

- 排行榜提交在领奖事务之外，崩在中间会“已发奖但没记分”；重试同一个端点即可补上。
- 活动贡献在付款之后、贡献之前崩溃或协调器调用失败时，这一分永久丢失，重放不补，端点只打一条 Warn 日志；活动按尽力而为处理。
- 停机期间到期的活动关窗节点在 World 加载后只补触发一次，框架不追帧。
- 属性没有会过期的层；要做 buff 层，在被 tick 调用的组件方法里加时钟和扫描。

### 匹配与战斗

- 玩家已下线时 `MatchFound` 推送失败只记 debug 日志，客户端要用 `PollMatch` 兜底。
- 独立 Gate 部署下拿不到 `TCPRuntime`，战斗的追帧页只做准入，Gate 写出后不回执，追帧不会随慢链路放慢；慢链路可能被 Gate 断开，要随链路放慢需要 Gate 回执，这是协议改动。
- 链路低到约 1 KB/s 时战斗打不完：帧流本身超过链路，最后一个关键帧的哈希晚于 2 秒的收尾窗口（`battleDrainWindow`）到达。
- lockstep 房间是进程内状态，多 game 进程部署时要把战斗做成独立服务、按 match id 寻址；进程重启会结束它托管的战斗，框架只在房间还活着时给重连会话补发历史。
- 普通场景的锁步战斗还在旧的 duel/ranked 匹配链路上，没有迁到 `matchmaking` → `matchroom` → `turn`。

### 登录与压测

- `demo` 登录渠道不做身份校验，任何人都能以任何账号登录，上线前必须换成对平台的真实调用。
- 连错服有两个码：`EnterGame` / `EnterCreate` 答 demo 的 `player_elsewhere`（带 `owner_sid`，客户端按它重连），会话激活后的告知推的是登录模块的 `login_elsewhere`；客户端两个码都要处理。
- 会话令牌握手的会话也会收到 `EnterStatus` 推送（`need_create=false`），老客户端要忽略不认识的推送。
- 对进服票据握手、已经有档的玩家，`EnterStatus` 要读“建成了没有”，会经 lifecycle 装载他的档而不经驻留表的 `Serve`；握手后不进入就断开的玩家，这份内存副本没有驻留记录，闲置卸载扫不到，要到进程重启才释放。
- 计数器 `<account.key_prefix>:player_id` 和账号数据在同一个前缀下：按前缀清理一份部署会连计数器一起清掉，改 `account.key_prefix` 又要保留数据时，要把旧前缀下的全部键（包括计数器）一起迁过去，否则新前缀下的计数器从 100001 重新数，会发出已经用过的玩家号。
- 机器人全从一个 IP 来，`-count` 超过 `player_access.tcp.max_connections_per_ip`（默认 128）时多出的连接在握手前被关掉，报 `robot session: closed`；要压更多就调高这个上限。
- 机器人的 duel 是两人一组，`-count` 要给偶数。
