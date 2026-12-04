# bag

给玩家加一个堆叠背包：只记“每种道具有几个”。模块自带一张道具表，决定哪些道具存在、每种最多放多少。别的功能要发道具或扣道具，都经过它。

```sh
roost module add bag
```

没有模块依赖，不连带安装别的模块。alliance、equipment、gacha、gift、itemuse、shop 都要用它，装这些模块时会把它一起装上。

工程需要 `nest` Mod 和 `config` 特性，`-template game` 建的工程缺省已开。模块装在名为 `Player` 的实体上。

## 用法

背包是挂在 Player 上的一个组件，代码在 `game/components/bag`。在已经锁住 Player 的 handler 里，通过 `Bag()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `Add(itemID, count int64) (int64, error)` | 放入 `count` 个，返回放入后的数量 |
| `Remove(itemID, count int64) (int64, error)` | 扣除 `count` 个，返回剩余数量。扣到 0 时删掉这个键 |
| `Count(itemID int64) int64` | 读持有数量，没有时为 0 |
| `Has(itemID, count int64) bool` | 是否至少有 `count` 个。`count` 不为正时返回 `false` |

`Add` 和 `Remove` 被拒绝时不写任何字段。`Add` 不会“能放多少放多少”，`Remove` 不会“有多少扣多少”。

### 在玩家自己的 handler 里发道具、扣道具

把 handler 的目标参数声明成 `view.IBagEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
//roost:nest rollback=undo
func handlerConsumeItem(target view.IBagEntity, itemID int64, count int64) (int64, error) {
	left, err := target.Bag().Remove(itemID, count)
	if err != nil {
		return 0, err // 持有不足时什么都不会改。错误要原样返回，让整笔事务回滚
	}
	return left, nil
}
```

这和模块自带的 `game/handler/bag_grant.go` 是同一种写法，`handlerConsumeItem` 只是示例名。

背包的修改和这个 handler 的其他写入在同一笔 Nest 事务里提交或回滚。

`Has` 返回 `true` 时，紧接着的 `Remove(itemID, count)` 一定成功。一次扣多种道具时，先逐个 `Has`，全部满足再逐个 `Remove`。

`Add` 不判重，调一次发一次。奖励只能发一次时，把“这一次发过没有”记在你自己的状态里，并在同一笔事务里调 `Add`。

### 从别处给玩家发道具

controller、后台任务这些没有锁住该玩家的地方，用生成的 Sender：

```go
held, err := syncsender.NewBagGrantSender(client).Sync_BagGrant(ctx, playerEntityID, itemID, count)
```

`playerEntityID` 是完整实体号，返回值是发放后的数量。背后是 Nest handler `handlerBagGrant`，它只给服务端用，没有协议和端点，客户端调不到。

这个入口同样不判重。有“只发一次”要求时不要用它，改为写自己的 handler：先判自己的状态，再调 `Bag().Add`。

### 让客户端丢弃道具

模块自带协议 `BagDiscard`，玩家用它丢弃自己的道具。目标玩家取自认证会话，请求里不用带玩家号。丢掉的道具不去任何地方。

| 消息 | 字段 |
| --- | --- |
| `BagDiscardRequest` | `ItemID`、`Count` |
| `BagDiscardResponse` | `Code`、`Reason`、`ItemID`、`Left`（丢弃后的剩余数量） |

没有“查询背包”的协议。背包随玩家的自身视图同步给本人。

### 加道具、改上限

道具表的数据在 `configs/table/item.csv`。加一种道具就加一行，改上限就改 `max_stack`，然后运行 `roost generate`。不用改代码。

给道具加属性（品质、售价等）时，在 `configs/schema/item.go` 的 `Item` 里加列，CSV 加同名列，`roost generate` 之后用 `generated.ItemByID(id)` 读。

道具号发布后不要挪给别的道具用，玩家背包里记的是道具号。

### 换准入规则

`Add` 在写入前会调用 `game/components/bag/items.go` 里的 `ItemRule`：

```go
func ItemRule(itemID int64) (maxStack int64, ok bool)
```

返回 `ok=false` 的道具不能放入。`maxStack` 是这种道具的单种上限，不为正表示不单独限制。缺省实现读道具表：表里有这一行就合法，上限取 `max_stack`。

想让某类道具不进背包，或者给一类道具统一一个上限，就改这个函数。这个文件归工程所有。`Remove` 不调用它，所以已经在背包里的道具总能扣、能丢。

种类上限和单种硬上限是 `game/components/bag/bag.go` 里的两个常量：

| 常量 | 值 | 含义 |
| --- | --- | --- |
| `bag.MaxKinds` | 200 | 背包里最多有多少种道具 |
| `bag.MaxStack` | 999999 | 单种道具数量的硬上限。`ItemRule` 返回得更大，或者不单独限制，都按它算 |

### 给别的实体也挂一个背包

公会仓库、队伍共享箱都可以用同一个组件，不用新写模块：

1. 在那个实体的 DAO（`db/def/<实体>.go`）里加一个字段。store 键自己起，发布后不要再改。要不要 `sync`，看这个实体给谁看。

   ```go
   Bag BagState `store:"bag" dao:"persist,sync"`
   ```

2. 在实体结构体里加组件字段，然后运行 `roost generate`。

   ```go
   bag *bag.Component `comp:"bag.CompTypeBag"`
   ```

生成器会写出 `Bag()` 访问器和宿主方法 `BagState() *db.BagState`。DAO 里有多个 `BagState` 字段时，生成器不写 `BagState()`，你要在实体包里手写它，返回组件该用的那一份。

之后 `view.IBagEntity` 的 handler 对这个实体同样适用。挂了背包的实体分属不同服务时，handler 要写明 `target=<实体>`。

`ItemRule` 对所有宿主一样生效。种类上限和单种上限每个宿主各算各的。

`game/handler/bag_test.go` 里的 `TestBagSecondHost*` 用例就是这样把组件挂到第二个实体上的，可以照着看。

### 在自己的测试里放道具

进程里没有装载道具表时，任何放入都会返回 `bag_item_invalid`。测试里往背包放道具之前，先装一张道具表，写法见 `game/handler/bag_test.go` 的 `bagTestLoadItems`。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Bag`（`BagState{Items}`） | `Items` 是“道具号 → 数量”的 map，只存数量为正的道具 | 是 | 是，只有玩家本人可见 |

背包变化通过玩家的自身视图同步，没有单独的推送协议。

## 道具表

表名是 `item`，主键是 `ID`。列定义在 `configs/schema/item.go`，数据在 `configs/table/item.csv`。`roost generate` 把 CSV 转成 `configs/data/item.json`，并生成访问器 `generated.ItemByID`。

| 列 | 类型 | 规则 | 含义 |
| --- | --- | --- | --- |
| `id` | int64 | 必填，唯一，最小 1 | 道具号 |
| `name` | string | 必填 | 给策划和运营看的名字，服务端不用它做判断 |
| `max_stack` | int64 | 最小 0 | 单种上限。0 表示不单独限制，按 `bag.MaxStack` 算 |

自带三行数据：

| id | name | max_stack |
| --- | --- | --- |
| 1001 | 药水 | 99 |
| 1002 | 体力券 | 999 |
| 1003 | 新手礼包 | 0 |

一个 handler 里读到的是同一份配置快照。配置热更落在 handler 中间时，前后两次读不会不一致。

## 错误码

| 码 | 含义 |
| --- | --- |
| `bag_item_invalid` | 道具号不被规则允许。缺省规则下，就是道具表里没有这一行 |
| `bag_count_invalid` | 数量不为正 |
| `bag_short` | 持有不足 |
| `bag_stack_full` | 放入后会超过这种道具的单种上限 |
| `bag_kinds_full` | 背包里没有这种道具，而且种类数已到上限 |

错误码定义在 `internal/errors/bag.go`。码值在安装时分配，发布后不要改。错误里附带的道具号、数量、持有量只进服务端日志，不进给客户端的回包。

## 和其他模块配合

| 组合 | 效果 |
| --- | --- |
| 装了 [gm](../gm/README.md) | 多一条 GM 命令 `gm.player.add_item`，参数 `{player_id, item_id, count, note}`，经 `Sync_BagGrant` 发放，不会自动重试 |
| 装了 [mailbox](../mailbox/README.md) | 邮件多一种 `item` 附件。领取邮件时道具进背包，和领取账本在同一笔事务里 |
| 装了 [purchase](../purchase/README.md) | 付费道具在发货游标的同一笔事务里进背包 |
| 装了 [task](../task/README.md) | 任务的道具奖励和领奖在同一笔事务里提交 |

## 日志

组件自己不打日志，事务里的 `Add` 和 `Remove` 由发起的业务记录。模块在两处记成功日志，都是提交返回之后才写：

| 日志 | 位置 | 字段 |
| --- | --- | --- |
| `bag: discard completed` | `game/controllers/bag.go` | `player_id`、`item_id`、`count`、`left` |
| `bag: GM grant confirmed` | `game/modules/gm/bag.go`（装了 gm 才有） | `player_id`、`trace_id`、`item_id`、`granted`、`held` |

## 装进工程的文件

| 文件 | 内容 |
| --- | --- |
| `game/components/bag/bag.go` | 组件 `bag.Component`、宿主接口 `bag.Owner`、类型号 `bag.CompTypeBag`、两个上限常量 |
| `game/components/bag/items.go` | 规则入口 `ItemRule` |
| `game/view/component_bag.go` | 对外接口 `view.Bag` 和 `view.BagHolder` |
| `game/handler/bag_grant.go` | 发放 handler `handlerBagGrant` |
| `game/handler/bag_discard.go` | 丢弃 handler `handlerBagDiscard` |
| `game/controllers/bag.go` | 丢弃协议的端点 `HandleBagDiscard` |
| `protocol/def/bag_discard.go` | 协议 `BagDiscard` 的定义 |
| `db/def/bag.go` | 状态类型 `BagState` |
| `configs/schema/item.go`、`configs/table/item.csv` | 道具表的列定义和数据 |
| `internal/errors/bag.go` | 错误码 |
| `game/handler/bag_test.go` | 模块自带的用例 |

装进去之后这些都是工程自己的代码，可以直接改。

## 测试

```sh
roost module verify bag
```

模块自带的用例使用真实的 Nest 引擎、生成的 DAO 和 Sender，以及真实装载的测试道具表；提交器是内存桩，不落盘，不经过真实的数据库、WAL 和 TCP 客户端链路。

改了道具表不影响这条命令：大部分用例装载自带的道具行，只有 `TestBagAcceptsTheItemsOfTheProjectItemTable` 读工程的表，检查表内道具可放入、表外被拒。

## 限制

- 只有堆叠数量，没有格子位置、道具实例（强化等级、词条、绑定状态）、过期、整理、交易、使用或穿戴。使用道具装 [itemuse](../itemuse/README.md)，穿戴装备装 [equipment](../equipment/README.md)；实例型背包请另写组件。
- 最多 200 种道具（`bag.MaxKinds`），单种硬上限 999999（`bag.MaxStack`）。达到种类上限只拒绝新种类，扣到 0 后腾出位置；从道具表删行或调小上限后，已持有的照常可数、可扣、可丢，只是不能再放入。
- 表名 `item` 固定，工程里已有 `configs/schema/item.go` 或 `configs/table/item.csv` 时装不上，需先挪开再合并列。进程未装载配置时任何放入都会返回 `bag_item_invalid`，自定义测试包需自行装表。
- 每次变化同步整份背包，不是只发变更的键。单独装 bag 不会打开玩家 TCP 接入和自身视图，装 [enter](../enter/README.md) 会一并打开，否则需在 `roost.yaml` 开启 `access.player.self_sync: true` 并 `roost project sync`（见[能力清单](../../docs/reference/capabilities.md)）。
- `Add`、`Sync_BagGrant` 和 `BagDiscard` 都不判重，`BagDiscard` 不带业务键，客户端不要对丢弃自动重发。模块没有道具流水，成功日志不能当流水用。
- 所有入口只在持有该实体的进程内有效，且自带协议、发放 handler 与模块联动只接在 Player 上。跨宿主移动用多实体 handler、Remote 实体或 Saga。
- 丢弃使用缺省的 async 持久级别，整机掉电时最后一个组提交间隔内已回复的丢弃可能丢失，道具会回到背包。
