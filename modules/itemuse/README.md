# itemuse

让玩家使用背包里的道具，按服务端配置表触发对应效果（如开宝箱、吃经验书）。扣道具、执行效果、入包产物和更新单调序号回执在同一笔 Player 事务里完成，任一步失败则整笔回滚。

```sh
roost module add itemuse
```

依赖 [bag](../bag/README.md)，安装时会一并装上。工程需要 `nest` Mod、`config` 特性，且实体名为 `Player`。安装时会打开玩家 TCP 接入和自身视图。

基础模块只提供使用框架，具体效果通过注册或安装联动获得：

| 命令 | 新增的内置效果 |
| --- | --- |
| `roost module add itemuse` | 无内置效果，仅使用工程自己注册的效果 |
| `roost module add itemuse reward` | `reward.group`：开箱，每箱独立抽取一次奖励组，产物进背包 |
| `roost module add itemuse profile` | `profile.exp`：给当前玩家加经验（连带安装 profile 及其依赖 enter） |

联动可同时安装或稍后补充。未注册的效果被调用时会直接拒绝，不扣道具。

## 配置道具用法

道具本身定义在 `configs/table/item.csv`，可用道具的用法写在 `configs/table/item_use.csv`（schema：`configs/schema/item_use.go`），改完后运行 `roost generate`：

```csv
id,effect,arg,max_batch
1003,reward.group,1,4
1001,profile.exp,25,32
```

| 列 | 含义 | 约束 |
| --- | --- | --- |
| `id` | 可使用道具号，须存在于 `item.csv` | 必填，唯一，至少 1 |
| `effect` | 已注册的效果名 | 必填 |
| `arg` | 传给效果的正整数参数（如奖励组号或单本经验） | 至少 1 |
| `max_batch` | 单次请求允许使用的最大数量 | 1 到 32 |

上面两行是模块自带样例（分别对应 `reward.group` 和 `profile.exp`）。未在 `item_use.csv` 中配置的道具不可使用；删除用法行或从 `item.csv` 下架道具后，新请求会被拒绝，但最后一笔成功请求的回执重放仍返回原结果。单次请求全程使用同一份配置快照。

## 用法

### 让客户端使用道具

客户端发 `ItemUse` 协议（`protocol/def/item_use.go`），身份取自登录会话，用法与参数全由服务端决定：

| 消息 | 字段 | 含义 |
| --- | --- | --- |
| `ItemUseRequest` | `Sequence`、`ItemID`、`Count` | 单调递增序号、输入道具号、使用数量 |
| `ItemUseResponse` | `Code`、`Reason`、`Sequence`、`ItemID`、`Count`、`Left`、`Effect`、`Applied`、`Items` | 成交快照：`Left` 为成交时剩余库存；`Applied` 为效果数值（开箱为 0，经验书为增加的经验）；`Items` 为按道具号升序合并的入包清单（`ItemUseGrant{ItemID, Count}`） |

最新库存和档案以自身视图同步为准。

### 序号与重发

每个玩家维护一个全道具共用的单调递增 `int64` 序号（初值 0），服务端只保留最后一笔成功请求的回执：

- 新请求的 `Sequence` 必须等于 `Itemuse.Sequence + 1`（服务端用 `p.Dao().GetItemuse().GetSequence()` 读取，客户端从自身视图获取）。
- 超时或断线后用原序号、原 `ItemID` 和原 `Count` 重发：若序号等于最后成功序号，服务端直接返回原回执，不查配置、不扣道具、不重新抽取。
- 同序号换了 `ItemID` 或 `Count` 返回 `itemuse_conflict`；过期序号、跳号、非正数或序号用尽返回 `itemuse_sequence`。
- 被拒绝或提交失败的请求整笔回滚，不留结果，可用原序号重试（随机效果会重新抽取）。
- 随机奖励组未抽中任何道具仍算成功：照常扣箱子并推进序号，重放返回空清单。

多端并发撞号时，重新读取同步的 `Itemuse.Sequence` 再决定后续操作，不要给旧请求换新序号直接重发。服务端代玩家使用时共用同一个序号。

### 在服务端使用道具

在已锁住该 Player 的 `rollback=undo` Nest handler 中直接调用组件（`handlerItemUse` 目标参数为 `view.IItemUseEntity`）：

```go
r, err := p.ItemUse().Use(seq, itemID, count)
if err != nil {
	return err // 原样返回，让 Nest 回滚整笔事务
}
```

`Use` 返回 `view.ItemUseResult`（字段同应答）。**不要吞掉 `Use` 返回的错误**，此时道具可能已经扣减。若不在 `rollback=undo` 事务内、未持有该 Player 锁，或在效果/监听中递归调用 `Use`，会返回 `itemuse_guard`。

不在该玩家事务里时，使用生成的同步 Sender：

```go
r, err := sender.NewItemUseSender(engine).Sync_ItemUse(ctx, playerEntityID,
	&pb.ItemUseRequest{Sequence: seq, ItemID: itemID, Count: count})
```

### 注册自定义效果

在会被链接进服务的包（如 `game/components/itemuse/` 下的新文件）的 `init` 中调用 `RegisterEffect`：

```go
package itemuse

import "<工程 module>/game/view"

func init() {
	RegisterEffect("craft.token", func(_ view.PlayerEntity, outputID, count int64, out *Output) (int64, error) {
		return 0, out.Grant(outputID, count)
	})
}
```

| 接口 | 说明 |
| --- | --- |
| `RegisterEffect(name string, apply Effect)` | `name` 须匹配 `^[a-z][a-z0-9_.]{0,47}$`；不合规、`apply` 为 nil 或重复注册会 panic，不支持覆盖 |
| `Effect` | `func(player view.PlayerEntity, arg, count int64, out *Output) (applied int64, err error)`，同步运行在原 Player 事务内 |
| `(*Output).Grant(itemID, count int64) error` | 登记要进背包的产物（同道具自动合并），由 `Use` 统一入包；参数非法或超限返回 `itemuse_limit` |

编写效果时只通过传入的 `player` 修改同实体可回滚状态、错误原样返回；不要保存指针、跨实体操作、另开事务、做外部 I/O 或递归调用 `Use`。

## 数据

定义在 `db/def/item_use.go`：

| 字段 | 内容 | store 键 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `PlayerDao.Itemuse`（`ItemUseState{Sequence}`） | 最后一笔成功请求的序号 | `itemuse` | 是 | 是，仅本人可见（勿加入旁观者视图） |
| `PlayerDao.ItemuseReceipt`（`ItemUseReceipt`） | 最后一笔成功请求的参数与结果 | `itemuse_receipt` | 是 | 否 |

## 错误码

定义在 `internal/errors/itemuse.go`，服务端用 `errors.Is` 判断，客户端用生成的业务码，不要硬编码数值：

| 码 | 含义 |
| --- | --- |
| `itemuse_guard` | 不在 `rollback=undo` 事务中、未持有该 Player 锁，或发生递归调用 |
| `itemuse_sequence` | 序号过期、跳号、非正数或已用尽 |
| `itemuse_conflict` | 重发最后成功序号时道具号或数量不一致 |
| `itemuse_request` | 请求为空、参数非法或数量超过 `max_batch` / 32 |
| `itemuse_rule` | 无用法行、道具不在 `item.csv`、效果未注册、奖励组非法或产物违规 |
| `itemuse_limit` | 超过批量、产出种类/件数或效果数值上限 |

背包错误（`bag_short`、`bag_stack_full`、`bag_kinds_full`、`bag_item_invalid`）以及 profile 或监听返回的错误会原样透出。未编码的内部错误不会把内部原因透给客户端。

## 和其他模块配合

- reward（`itemuse/with/reward`）：注册 `reward.group`，每箱独立调用 `reward.Roll`，合并产物并在同一笔事务内入包。
- profile（`itemuse/with/profile`）：注册 `profile.exp`，同事务调用 `Profile().AddExp(arg * count)`，沿用经验溢出检查与升级监听。
- 丢弃道具仍使用 bag 的 `BagDiscard`。

## 测试

```sh
roost module verify itemuse
go test -race -count=1 ./game/handler -run '^(TestItemUse|TestWithItemuse)'
```

自带用例使用临时配置、真实 Player/Bag/Sender 与进程内 Nest，存储为内存提交器，不经过真实的 WAL、网络客户端和多进程恢复。

## 限制

数量上限：

| 项目 | 上限 | 超出错误码 |
| --- | --- | --- |
| 单次使用数量 | 对应行 `max_batch`，最大 32（`itemuse.MaxBatch`） | `itemuse_request` |
| 单次开箱数（`reward.group`） | 4（`itemuse.MaxBoxBatch`），即使 `max_batch` 配更大也受此限 | `itemuse_limit` |
| 单箱奖励抽取 | 沿用 reward 规则（每组最多 256 行条目、64 次加权抽取） | `itemuse_rule` |
| 单次产出道具种类 | 32 种（`itemuse.MaxGrantKinds`） | `itemuse_limit` |
| 单次产出道具总件数 | 合计 999,999 件（`itemuse.MaxGrantCount`） | `itemuse_limit` |
| 效果数值 `Applied` | 0 到 1,000,000（`itemuse.MaxEffectUnits`），经验书 `arg × count` 同受此限 | `itemuse_limit` |

其他限制：

- 仅保留最近 1 笔成功回执，更早序号重发返回 `itemuse_sequence`；模块不记录使用历史，需对账请自行记流水。
- 失败不锁定随机结果；若需要开奖预览或先抽后领，应另建持久订单。
- 产物不能包含本次消耗的输入道具；`reward.group` 也不能产出另一个用法为 `reward.group` 的道具（防开箱循环），否则返回 `itemuse_rule`。
- 不内置每日限次、限时配额、概率保底或跨服交易，需要时在自定义效果或 handler 中实现。
- 单次使用仅能修改当前 Player；涉及外部副作用需另行设计事务型投递。
- 自定义效果是受信任的服务端代码，不在沙箱中运行，约束须由开发者自行遵守。
- 默认使用 `async` 持久级别；整机掉电时最后提交可能未落盘，重连后按原序号与原参数重发对账。
