# itemuse

让玩家使用背包里的道具。每种道具用了之后发生什么，由服务端的一张用法表决定。扣道具、执行效果、记下结果在同一笔 Player 事务里完成。开宝箱、吃经验书这类“消耗道具换一个效果”的功能用它。

```sh
roost module add itemuse
```

依赖 [bag](../bag/README.md)，安装时会一并装上。没有别的模块依赖它。它和 [reward](../reward/README.md)、[profile](../profile/README.md) 有联动，见[安装](#安装)。

工程需要 `nest` Mod 和 `config` 特性。模块装在名为 `Player` 的实体上。安装时会打开玩家 TCP 接入和自身视图，认证和持久化用工程里已有的。

## 安装

模块本身只提供“按用法表使用道具”这条链路，具体效果要另外注册。两个联动各带一个现成的效果：

| 命令 | 装上之后能用的效果 |
| --- | --- |
| `roost module add itemuse` | 只有工程自己注册的效果，见[增加自己的效果](#增加自己的效果) |
| `roost module add itemuse reward` | 多一个 `reward.group`：开箱。每个箱子抽一次奖励组，抽到的道具进背包 |
| `roost module add itemuse profile` | 多一个 `profile.exp`：给当前玩家加经验。会连带装上 profile 依赖的 enter |

两个联动可以一起装，也可以以后再装。

用法表里写了一个没有注册的效果时，使用请求会被拒绝，道具不会被扣。

## 配置道具用法

输入道具和奖励道具都定义在 `configs/table/item.csv`。能使用的道具，在 `configs/table/item_use.csv` 里各加一行，然后运行 `roost generate`：

```csv
id,effect,arg,max_batch
1003,reward.group,1,4
1001,profile.exp,25,32
```

| 列 | 含义 | 取值 |
| --- | --- | --- |
| `id` | 可以使用的道具号，要在 `item.csv` 里存在 | 必填，唯一，至少 1 |
| `effect` | 效果名，对应服务端注册的一个效果 | 必填 |
| `arg` | 传给效果的参数，含义由效果决定 | 至少 1 |
| `max_batch` | 一次请求最多用几个 | 1 到 32 |

上面两行是模块自带的示例，道具号可以换成你自己的。

第一行让 `1003` 打开奖励组 `1`。`arg` 是 `reward_group.csv` 的组号，条目定义在 `reward_entry.csv`。例如组行是 `1,0,false`，条目行是 `1,1,1002,2,0,0,fixed`，每箱固定给 2 个 `1002`。开两箱会扣 2 个 `1003`，进背包 4 个 `1002`，结果清单只有一项。组号不存在或条目无效时请求失败，不会当成“没抽到”。

第二行让每本 `1001` 给 25 经验。用两本加 50 经验，应答里的 `Applied` 是 50。

两个联动都没装时，这两行对应的效果没有注册，使用会被拒绝。

没有用法行的道具不能使用，背包里有也不行，比如装备和金币。删掉用法行，或者把道具从 `item.csv` 下架之后，新的使用请求会被拒绝。最后一笔成功的结果还在，重发那个序号仍然返回当时的结果。

一次请求从头到尾读同一份配置快照。

## 用法

### 让客户端使用道具

模块自带协议 `ItemUse`。请求只带序号、道具号和数量。玩家身份取自登录会话，效果、奖励组、概率、经验和产物都由服务端配置决定，客户端指定不了。消息号是安装时分配的，发送时用工程生成的协议定义，不要写死数字。

| 消息 | 字段 |
| --- | --- |
| `ItemUseRequest` | `Sequence`、`ItemID`、`Count` |
| `ItemUseResponse` | `Code`、`Reason`、`Sequence`、`ItemID`、`Count`、`Left`、`Effect`、`Applied`、`Items` |
| `ItemUseGrant` | `ItemID`、`Count` |

例如 `pb.ItemUseRequest{Sequence: 1, ItemID: 1003, Count: 2}`。应答各字段的含义：

| 字段 | 含义 |
| --- | --- |
| `Code`、`Reason` | 成功时 `Code` 为 0。失败时是错误码和原因 |
| `Sequence`、`ItemID`、`Count` | 这一笔的序号、输入道具号和消耗数量 |
| `Left` | 成交时这种道具还剩几个 |
| `Effect` | 成交时的效果名 |
| `Applied` | 效果数值。开箱是 0，经验书是加的经验 |
| `Items` | 实际进背包的道具清单，按道具号升序，每项是一个 `ItemUseGrant`。经验书为空 |

应答是成交那一刻的记录。背包数量和档案的当前值，以自身视图同步过来的为准。

服务端的端点是 `game/controllers` 里的 `HandleItemUse(ctx, req)`，它经生成的 Sender 把请求交给 Nest handler `handlerItemUse`。

### 序号和重发

每个玩家有一个**序号**，所有道具共用。它是一个 `int64`，初值 0，只增不减。服务端只保留最后一笔成功请求的**回执**，也就是那一笔的参数和实际结果。

- 新请求的 `Sequence` 必须等于 `Itemuse.Sequence + 1`。`Itemuse.Sequence` 会同步给玩家本人，第一笔发 1。服务端代码里用 `p.Dao().GetItemuse().GetSequence()` 读它。
- 一次只发一笔新请求。超时、断线或者不知道结果时，先用原序号、原道具号、原数量重发。
- 重发的序号等于最后成功的序号时，服务端直接返回回执。这时不查配置，不查库存，不重新抽取，不触发监听，也不再发货。
- 同一个序号换了道具号或数量，返回 `itemuse_conflict`。
- 序号小于最后成功的序号、跳号、不是正数，或者序号已经用尽，返回 `itemuse_sequence`。这样的请求不会被当成新请求执行。
- 多端同时操作撞了序号时，重新读自己的 `Itemuse.Sequence` 再决定下一步。不要给旧操作直接换一个新序号重发。
- 服务端代替玩家使用道具时也用这一个序号，不要另起计数器。

### 请求失败之后

请求被拒绝，或者持久提交被拒绝时，扣掉的道具、效果、回执和序号一起回滚。

失败的请求没有留下任何奖励结果。改好配置或腾出背包之后，可以用同一个序号重试。随机奖励会重新抽，结果可能和上次不同。

随机奖励组一个都没抽中算成功：箱子照扣，回执里记一份空清单，序号前移。重发只会拿到这份空清单，不会再抽一次。

### 从服务端别处使用道具

不在该玩家事务里的地方，用生成的 Sender：

```go
// import sender "<工程 module>/game/handler/syncsender"
// import pb "<工程 module>/protocol/pb"
r, err := sender.NewItemUseSender(engine).Sync_ItemUse(ctx, playerEntityID,
	&pb.ItemUseRequest{Sequence: seq, ItemID: itemID, Count: count})
```

`playerEntityID` 是完整实体号。`err` 为 `nil` 时，`r` 才是成交结果。

### 在玩家自己的 handler 里使用道具

已经在该 Player 的 `rollback=undo` 持久 Nest handler 里时，直接调组件，不要再同步发一条消息：

```go
r, err := p.ItemUse().Use(seq, itemID, count)
if err != nil {
	return err // 错误要原样返回，让整笔事务回滚
}
```

`Use` 返回 `view.ItemUseResult`，字段是 `Sequence`、`ItemID`、`Count`、`Left`、`Effect`、`Applied`、`Items`，含义和协议应答相同。`Items` 的元素是 `view.ItemUseGrant{ItemID, Count}`。

**不要吞掉 `Use` 返回的错误。** 这时道具可能已经在事务里扣过，吞掉错误等于提交一笔不完整的事务。

`Use` 自己不取锁。调用时要在 `rollback=undo` 的 Nest 事务里，并且持有这个 Player 实例的锁。没有事务、拿的是另一个实例的锁、在效果或监听里又调了一次 `Use`，都返回 `itemuse_guard`。

模块自带的 `handlerItemUse` 把目标参数声明成 `view.IItemUseEntity`。

### 增加自己的效果

在会被工程链接的服务端包里注册一次。最简单的做法是在 `game/components/itemuse/` 下加一个文件：

```go
package itemuse

import "<工程 module>/game/view"

func init() {
	RegisterEffect("craft.token", func(_ view.PlayerEntity, outputID, count int64, out *Output) (int64, error) {
		// 每消耗一件输入道具，提出入包一件 outputID
		return 0, out.Grant(outputID, count)
	})
}
```

再在 `item_use.csv` 里加一行 `8200,craft.token,8300,8`。这样每消耗一件 `8200`，进背包一件 `8300`。`8300` 要列在 `item.csv` 里，并且不要让它能再换回 `8200`。

这个例子要你自己接入，装基础模块不会带上它。

| 接口 | 说明 |
| --- | --- |
| `RegisterEffect(name string, apply Effect)` | 在 `init` 里注册一个效果。名字以小写字母开头，后面只能是小写字母、数字、`_` 和 `.`，最长 48 个字符。名字不合规、`apply` 为 `nil` 或者重复注册都会 panic，已注册的效果不能覆盖 |
| `Effect` | `func(player view.PlayerEntity, arg, count int64, out *Output) (applied int64, err error)`。`arg` 来自用法表，`count` 是这次使用的数量，两者传进来时都已经是正数。返回的 `applied` 是实际生效的数值 |
| `(*Output).Grant(itemID, count int64) error` | 提出要进背包的道具。同一种道具多次提出会合并。道具号或数量不是正数、超出种类或件数上限时返回 `itemuse_limit` |

效果和扣道具在同一个 Player 上同步执行，写的时候按下面的规则来：

- 只通过传入的这个玩家的 DAO 和组件改状态，这些修改可以回滚。
- 要发的道具用 `out.Grant` 提出，由 `Use` 统一放进背包。
- 业务错误要返回，不要吞掉。
- 不要保存传入的指针，不要操作其他玩家，不要另开事务，不要直接向外发通知。
- 不要用监听器给同一笔使用补发东西。
- 参数的含义、乘法会不会溢出、谁能用、产物能不能换回输入道具，由你的效果自己把关。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Itemuse`（`ItemUseState{Sequence}`） | 最后一笔成功请求的序号 | 是 | 是，只有玩家本人可见 |
| `PlayerDao.ItemuseReceipt`（`ItemUseReceipt{ItemID, Count, Left, Effect, Applied, Grants}`） | 最后一笔成功请求的参数和实际结果 | 是 | 否 |

如果你的工程另有给旁观者或其他玩家看的视图，不要把 `Itemuse` 加进它的字段白名单。

## 错误码

| 码 | 含义 |
| --- | --- |
| `itemuse_guard` | 不在 `rollback=undo` 的 Nest 事务里，没有持有这个 Player 实例的锁，或者在效果、监听里递归使用 |
| `itemuse_sequence` | 序号小于最后成功的序号、跳号、不是正数，或者序号已经用尽 |
| `itemuse_conflict` | 重发最后成功的序号，但道具号或数量和当时不同 |
| `itemuse_request` | 请求为空，道具号或数量不合法，数量超过 32 或超过这一行的 `max_batch` |
| `itemuse_rule` | 道具没有用法行或用法行不合法，道具不在 `item.csv` 里，效果没有注册，奖励组出错，或者产物不被允许 |
| `itemuse_limit` | 超出效果的上限，见[限制](#限制)里的数量上限 |

背包的 `bag_short`、`bag_stack_full`、`bag_kinds_full`、`bag_item_invalid`，以及 profile 和监听器返回的错误，会原样向外传。

端点按工程的 `errcode` 约定把错误填进应答的 `Code` 和 `Reason`。没有编码的内部错误不会把原因透给客户端。

错误码的数值是安装时分配的。服务端用 `errors.Is` 判断，比如 `errors.Is(err, apperrors.ErrItemUseSequence)`，客户端用生成的业务码，都不要写死数字。

## 和其他模块配合

- 装了 reward：多一个效果 `reward.group`。每个箱子单独调一次 `reward.Roll`，结果合并成一份清单，和扣箱子在同一笔事务里进背包。背包放不下时整笔回滚。
- 装了 profile：多一个效果 `profile.exp`。在同一笔事务里调当前玩家的 `Profile().AddExp`，加的经验是 `arg × 数量`。`AddExp` 照常检查经验和等级溢出，照常触发升级监听。它或监听拒绝时，扣掉的书一起回滚。
- 丢弃道具仍然用 bag 的 `BagDiscard` 协议。

## 限制

数量上限：

| 项目 | 上限 | 超出时 |
| --- | --- | --- |
| 一次请求的数量 | 这一行的 `max_batch`，最大 32（`itemuse.MaxBatch`） | `itemuse_request` |
| 一次开箱的箱数 | 4（reward 联动里的 `itemuse.MaxBoxBatch`）。`max_batch` 配得更大，一次也只能开 4 箱 | `itemuse_limit` |
| 每箱的抽取 | 每箱调一次 `reward.Roll`，按 reward 自己的规则，每组最多 256 行条目、64 次加权抽取 | 奖励组不合法时返回 `itemuse_rule` |
| 一次使用产出的道具种类 | 32 种（`itemuse.MaxGrantKinds`） | `itemuse_limit` |
| 一次使用产出的道具件数 | 所有种类合计 999,999 件（`itemuse.MaxGrantCount`） | `itemuse_limit` |
| 效果数值 `Applied` | 0 到 1,000,000（`itemuse.MaxEffectUnits`）。经验书的 `arg × 数量` 也按这个上限算 | `itemuse_limit` |

其他限制：

- 只保留最后一笔成功请求的回执。更早的序号重发会返回 `itemuse_sequence`，查不到当时的结果。模块没有使用历史，要对账请自己记流水。
- 失败的请求不保留抽取结果。背包满导致开箱失败后再重试，抽到的东西可能不同。要先锁定结果再领取的玩法，比如开奖预览或待领取，请先建自己的持久订单。
- 产物里不能有这次使用的输入道具，否则返回 `itemuse_rule`。
- 开箱的奖励组不能产出另一个用法是 `reward.group` 的道具，否则返回 `itemuse_rule`。这是为了防止箱子开出箱子形成循环。
- 没有每日次数、限时配额、概率保底和跨服交易，失败的请求也不会自动重试。需要的话在你自己的效果或 handler 里做。
- 一次使用只能改使用者自己这一个 Player。效果里有外部副作用时，要单独设计事务型的投递。
- 自己写的效果是受信代码，不在沙箱里运行。上面的写法规则靠你自己遵守，模块拦不住。
- 请求用框架默认的 `async` 持久级别，和 bag 一样。回复成功表示提交器已经接受，整机突然掉电时这一笔可能还没落盘。连接中断或者不知道提交结果时，重连后用原序号和原参数重发来对账。

## 测试

```sh
roost module verify itemuse
```

只重跑道具使用的用例并检查竞态：

```sh
go test -race -count=1 ./game/handler -run '^(TestItemUse|TestWithItemuse)'
```

用例使用临时配置、真实的 Player、Bag 和 Sender，以及进程内的 Nest。提交器是替身，不需要外部数据库。用例不经过真实的 WAL、网络客户端和多进程恢复。
