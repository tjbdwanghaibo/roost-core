# gacha

给玩家加抽卡：用金币在一个卡池里单抽或十连，每一抽得到一个背包道具。价格、概率和保底写在两张配置表里，随机数在服务器上产生。扣金币、发道具、更新保底和请求去重在同一笔事务里完成。任何一步被拒或提交失败，整笔回滚，十连不会只留下前几抽。

```sh
roost module add gacha
```

依赖 [wallet](../wallet/README.md)（金币）和 [bag](../bag/README.md)（道具），安装时会把它们一起装上。没有别的模块依赖它。

工程需要 `nest` Mod 和 `config` 特性，`-template game` 建的工程缺省已开。模块装在名为 `Player` 的实体上。安装时会一并打开玩家 TCP 接入和自身视图，客户端靠自身视图收到保底进度、余额和背包。

装好就有一个能抽的样例池：池号 1，单抽 10 金币，10 抽保底，掉落 bag 自带的道具 1001、1002、1003。

## 用法

### 让客户端抽卡

模块自带协议 `GachaDraw`，一问一答。玩家身份取自登录会话，请求里不用带玩家号，也没有随机种子、权重和价格。

| 消息 | 字段 |
| --- | --- |
| `GachaDrawRequest` | `Key`、`PoolID`、`Count` |
| `GachaDrawResponse` | `Code`、`Reason`、`Cost`、`Balance`、`Items`、`Misses` |

| 字段 | 含义 |
| --- | --- |
| `Key` | 客户端生成的请求键。长度 1 到 64 字节，只能用 ASCII 字母、数字和 `-`、`_`、`:` |
| `PoolID` | 池号 |
| `Count` | 抽数，只能是 1 或 10 |
| `Cost` | 这次花了多少金币 |
| `Balance` | 成交时的余额 |
| `Items` | 按抽取顺序排列的道具号，每一项代表一个道具 |
| `Misses` | 这个池距离上次出保底道具已经抽了多少次 |

`Balance` 和 `Misses` 是成交时的快照。最新的余额和保底进度看自身视图。

协议的端点是 `HandleGachaDraw`，它把请求交给 Nest handler `handlerGachaDraw`，handler 再调组件的 `Draw`。

### 处理重试

每次成功的抽卡会留下一条**回执**，记着这次的池号、抽数、花费和结果。组件保留最近 64 次成功抽卡的回执，满了淘汰最旧的一条。

- 客户端超时后重试，要带同一个 `Key`、池号和抽数。服务端返回原来的结果，什么都不写。这个池之后被下架或改了配置，重放的结果也不变。
- 同一个 `Key` 换了池号或抽数，返回 `gacha_key_conflict`。
- 被拒绝的请求不留回执。余额不足、背包放不下之后用同一个键再试，是一次新的抽卡，会重新抽样。

### 配卡池

卡池在 `configs/table/gacha_pool.csv`，掉落在 `configs/table/gacha_drop.csv`。加池、改价格、改概率都只改这两张表，然后运行 `roost generate`。列的含义见[配置表](#配置表)。

下面加一个池号 2 的池：单抽 50 金币，90 抽保底出道具 1003。

在 `gacha_pool.csv` 末尾加一行，列依次是 `id,price,pity_after,pity_item_id,off`：

```csv
2,50,90,1003,false
```

在 `gacha_drop.csv` 末尾加两行，列依次是 `id,pool_id,item_id,weight`：

```csv
4,2,1001,95
5,2,1003,5
```

- 一个道具的概率是它的权重除以本池的总权重。同一个池里同一个道具可以有多行，概率相加。
- 保底道具必须出现在这个池的掉落表里。权重可以填 0，这样它只从保底产出。
- 掉落的道具号必须在 bag 的 `item` 表里。
- 配置不合法的池整体不可用，对它的抽卡一律返回 `gacha_pool_invalid`。
- 池号发布后不要挪给别的池用。玩家的保底进度按池号记，删掉表行不会清掉它。

配置热更后，新配置对下一次新的抽卡生效。一次十连从头到尾用同一份配置，旧回执不会重算。

### 保底怎么算

每个池只有一种保底：连续 `pity_after - 1` 抽没有出保底道具，下一抽必出。

- 随机抽到保底道具也会把计数清零。
- 十连是一抽一抽判断的，中途触发保底后接着从 0 计数。
- 每个池各记各的。免费单抽和付费抽卡共用同一个池的计数。

### 配一个没有保底的池

转盘、普通奖池这类不要保底的池，`pity_after` 填上限 `1000000`，`pity_item_id` 填这个池里的一个普通道具，例如权重最大的那一项。保底计数走不到上限。万一走到，给出的也只是那件普通道具。

`game/handler/gacha_test.go` 里的 `TestGachaPityAtTheUpperBoundIsNeverForced` 用的就是这种配法。

### 在自己的 handler 里抽卡

抽卡是挂在 Player 上的一个组件。在已经锁住 Player 的 Nest handler 里，通过 `Gacha()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `Draw(key string, poolID, count int64) (GachaResult, error)` | 扣金币的单抽或十连。`GachaDraw` 协议用的就是它 |
| `DrawFree(key string, poolID int64) (GachaResult, error)` | 不扣金币的单抽 |

返回的 `GachaResult` 有五个字段：

| 字段 | 含义 |
| --- | --- |
| `Cost` | 这次的花费。`DrawFree` 为 0 |
| `Balance` | 成交时的余额 |
| `Items` | 按抽取顺序排列的道具号 |
| `Misses` | 这个池当前的保底计数 |
| `Replayed` | 为真表示这是同一个请求键的重放。结果取自原回执，这一次什么都没写 |

把 handler 的目标参数声明成 `view.IGachaEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
r, err := target.Gacha().Draw(key, poolID, count)
if err != nil {
	return nil, err // 错误原样返回，Nest 回滚整笔事务，什么都不会留下
}
```

活动送十连这类“别的功能替玩家抽卡”就这样写。请求键用这件事自己的身份。成功日志由你的调用方在提交返回之后写，端点 `HandleGachaDraw` 的日志只覆盖客户端协议。

`DrawFree` 和 `Draw` 走同一段代码：掉落、保底、背包检查、回执和请求键窗口都一样，只是不碰钱包。池的 `price` 对它不起作用，但表里仍然要填正数，否则这个池不合法。它没有对应的客户端协议。送免费十连时调十次，用十个键。

### 做免费抽

每日免费转盘、活动送一次这类功能，次数规则归你的工程。写一个自己的 Nest handler，在里面先调 `DrawFree`，再判次数：

```go
r, err := target.Gacha().DrawFree(request.Key, wheelPoolID)
if err != nil {
	return nil, err
}
if !r.Replayed {
	today := int64(clock.BusinessDay(time.UnixMilli(nowUnixMilli)))
	if state.GetFreeDay() >= today { // state 是工程自己的状态，例如“上次免费转的业务日”
		return nil, apperrors.ErrWheelFreeUsed
	}
	state.SetFreeDay(today)
}
```

`wheelPoolID`、`state` 和 `ErrWheelFreeUsed` 都是你工程里自己的东西。`nowUnixMilli` 是 handler 的参数 `nowUnixMilli int64`，由 Nest 在执行时填入业务时间，客户端不传。

- `Replayed` 为真时原样返回结果，不要再记一次次数。
- 次数超了就返回带码的错误。Nest 会把这次抽卡一起回滚，道具、保底和回执都撤销。
- 请求键用这次免费抽自己的身份，例如 `wheel:` 加业务日。客户端重试带同一个键。

只许免费、不许付费的池要多做一步。`GachaDraw` 协议仍然能按 `price` 付费抽它，你要在 `game/controllers/gacha.go` 的端点里拒绝这个池号，或者不把这个池号给客户端。

### 从别处替玩家抽卡

后台任务、运维入口这类不在 Nest handler 里的代码，用生成的同步 Sender 调同一个 handler。它在包 `game/handler/syncsender` 里，下面引入为 `syncsender`：

```go
resp, err := syncsender.NewGachaDrawSender(client).Sync_GachaDraw(ctx, playerEntityID,
	&pb.GachaDrawRequest{Key: key, PoolID: poolID, Count: count})
```

`playerEntityID` 是完整实体号。它照常扣这名玩家的金币。Nest handler 里不能这样调，同步 Sender 在 handler 内会返回 `nest.ErrSyncInHandler`。

### 背包空间检查

组件在抽样之前检查背包空间，而且按最坏情况算。对这个池的每一种候选道具，包括权重为 0 的保底道具：

- 道具要通过 bag 的 `ItemRule`，否则返回 `bag_item_invalid`。
- 持有量加上 `Count` 不能超过这种道具的单种上限，否则返回 `bag_stack_full`。
- 背包现有的种类数，加上 `min(Count, 还没持有的候选种类数)`，不能超过 `bag.MaxKinds`，否则返回 `bag_kinds_full`。

所以它可能拒绝一次实际放得下的抽卡。这样做是为了堵住一种玩法：玩家把背包塞满，靠“失败不扣费”反复重抽，直到抽中想要的道具。

### 改规则

价格、概率、保底抽数和保底道具是配置。其余规则写在装进工程的 Go 文件里，直接改：

| 想改什么 | 改哪里 |
| --- | --- |
| 保底算法，例如软保底、概率递增 | `game/components/gacha/gacha.go` 里的抽样循环，以及 `rules.go` |
| 扣哪种货币、一次能抽几抽 | `game/components/gacha/gacha.go` |
| 回执窗口的大小 | 常量 `GachaReceiptWindow`，缺省 64 |
| 每名玩家能记多少个池的保底 | 常量 `GachaMaxPools`，缺省 64 |
| 池的合法性校验、权重怎么映射到道具 | `game/components/gacha/rules.go` 的 `gachaRules` 和 `gachaPick` |

**改抽卡流程时保留两处顺序**：重放判断在配置查询之前，背包空间检查在抽样之前。前一条保证池下架后旧请求仍能拿回原结果，后一条堵住上面说的重抽。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Gacha`（`GachaState{Misses}`） | `Misses` 是“池号 → 距离上次出保底道具的抽数”的 map | 是 | 是，只有玩家本人可见 |
| `PlayerDao.GachaLedger`（`GachaLedger{Receipts, NextSeq}`） | `Receipts` 是“请求键 → 回执”的 map，`NextSeq` 是回执序号 | 是 | 否 |

一条回执是 `GachaReceipt{PoolID, Count, Cost, Balance, Items, Misses, Seq, Free}`。`Free` 标明它是 `DrawFree` 留下的。

这份回执和 wallet 的请求键记录互不相干，抽卡不占 wallet 的去重窗口。

保底进度的变化通过玩家的自身视图同步，没有单独的推送协议。

## 配置表

两张表的列定义在 `configs/schema/gacha_pool.go` 和 `configs/schema/gacha_drop.go`，数据在 `configs/table/` 下的同名 CSV。

`gacha_pool`，主键 `ID`：

| 列 | 类型 | 规则 | 含义 |
| --- | --- | --- | --- |
| `id` | int64 | 必填，唯一，最小 1 | 池号 |
| `price` | int64 | 最小 1 | 单抽的金币价格 |
| `pity_after` | int64 | 最小 1 | 保底抽数。上限 1000000 在抽卡时校验 |
| `pity_item_id` | int64 | 最小 1 | 保底道具 |
| `off` | bool | | 填 `true` 关闭这个池 |

`gacha_drop`，主键 `ID`：

| 列 | 类型 | 规则 | 含义 |
| --- | --- | --- | --- |
| `id` | int64 | 必填，唯一，最小 1 | 行号 |
| `pool_id` | int64 | 最小 1 | 属于哪个池 |
| `item_id` | int64 | 最小 1 | 道具号 |
| `weight` | int64 | 最小 0 | 权重 |

自带的数据是一个池和三行掉落：

| 池 `id` | `price` | `pity_after` | `pity_item_id` | `off` |
| --- | --- | --- | --- | --- |
| 1 | 10 | 10 | 1003 | false |

| 掉落 `id` | `pool_id` | `item_id` | `weight` |
| --- | --- | --- | --- |
| 1 | 1 | 1001 | 80 |
| 2 | 1 | 1002 | 15 |
| 3 | 1 | 1003 | 5 |

抽卡时还会做跨表校验。下面任何一条不满足，这个池的抽卡都返回 `gacha_pool_invalid`：

- 池存在，而且没有关闭。
- `price`、`pity_item_id` 为正，`pity_after` 在 1 到 1000000 之间。
- 这个池的掉落不超过 256 行，每一行的道具都在 `item` 表里，权重不为负。
- 保底道具出现在这个池的掉落里。
- 这个池的总权重为正。

`pity_after` 填 0 或留空，表在装载时就会被拒绝。填的值超过 1000000 时表能装载，但这个池抽不了。

## 错误码

| 码 | 含义 |
| --- | --- |
| `gacha_key_invalid` | 请求键不合规 |
| `gacha_key_conflict` | 同一个键换了池号或抽数，或者在免费和付费之间换用 |
| `gacha_count_invalid` | 抽数不是 1 或 10 |
| `gacha_pool_invalid` | 池不存在、已关闭，或者配置不合法 |
| `gacha_overflow` | 价格乘抽数溢出，或者回执序号用尽 |
| `gacha_pool_limit` | 这名玩家记着保底的池已经到上限 |

错误码定义在 `internal/errors/gacha.go`。

金币不足和背包放不下时，原样返回 wallet 和 bag 的码，例如 `wallet_short`、`bag_stack_full`、`bag_kinds_full`。

## 和其他模块配合

这个模块没有联动文件，抽卡成功也不发布事件、不提供登记点。要在抽卡成功时顺带做别的事，写自己的 handler，在里面调 `Draw` 或 `DrawFree`。

付费抽卡经 wallet 扣一次款，所以 wallet 的 `event.WalletSpent` 监听会执行一次，`Amount` 是这次的总花费。`DrawFree` 不碰钱包，不会触发它。

## 日志

| 日志 | 位置 | 字段 |
| --- | --- | --- |
| `gacha: draw completed` | `game/controllers/gacha.go` | `player_id`、`request_key`、`pool_id`、`count`、`cost`、`balance`、`items` |

这条日志在提交返回之后才写，级别是 Info。同一个请求键的重放也会记一条。

## 装进工程的文件

| 文件 | 内容 |
| --- | --- |
| `game/components/gacha/gacha.go` | 组件 `gacha.Component`、宿主接口 `gacha.Owner`、类型号 `gacha.CompTypeGacha`、两个上限常量、`Draw` 和 `DrawFree` |
| `game/components/gacha/rules.go` | 规则函数 `gachaRules` 和 `gachaPick` |
| `game/view/component_gacha.go` | 对外接口 `view.Gacha`、`view.GachaHolder` 和结果类型 `view.GachaResult` |
| `game/handler/gacha_draw.go` | Nest handler `handlerGachaDraw` |
| `game/controllers/gacha.go` | 协议的端点 `HandleGachaDraw` |
| `protocol/def/gacha_draw.go` | 协议 `GachaDraw` 的定义 |
| `db/def/gacha.go` | 状态类型 `GachaState`、`GachaLedger`、`GachaReceipt` |
| `configs/schema/gacha_pool.go`、`configs/schema/gacha_drop.go` | 两张表的列定义 |
| `configs/table/gacha_pool.csv`、`configs/table/gacha_drop.csv` | 两张表的数据 |
| `internal/errors/gacha.go` | 错误码 |
| `game/handler/gacha_test.go`、`game/components/gacha/rules_test.go` | 模块自带的用例 |

装进去之后这些都是工程自己的代码，可以直接改。

## 限制

- 只扣 wallet 的金币，而 wallet 只有一种货币。没有充值渠道，不区分付费货币和免费货币，没有抽卡券。要换货币请改 `Draw`。
- 每一抽给一个 bag 的堆叠道具。没有卡牌实例、重复卡转碎片、图鉴、跨池继承保底、UP 池的小保底和概率公示接口。
- 奖励是英雄实例或带随机属性的装备、需要可审计的随机和概率公示、或者要做付费直购抽卡时，不要直接用它。可以沿用它的两个做法：回执固定成功的结果而失败不留结果，抽样之前保守地检查容量。
- 随机数用标准库 `math/rand/v2` 在服务器上产生，不接受客户端种子，也没有可验证的随机承诺。
- 保底只有一种规则，而且关不掉。`pity_after` 必须在 1 到 1000000 之间。不要保底的池按[配一个没有保底的池](#配一个没有保底的池)来填。
- 一次只能抽 1 次或 10 次。`DrawFree` 只有单抽。
- 每个池最多 256 行掉落，超过后整池不可用。
- 每名玩家最多记 64 个池的保底（`GachaMaxPools`）。到上限后抽新的池返回 `gacha_pool_limit`。删掉池的表行不会清掉玩家在这个池的进度，所以池号不要复用。轮换很多池的游戏要自己设计清理和迁移。
- 回执只保留最近 64 次成功抽卡（`GachaReceiptWindow`）。**更早的键再发过来会被当成新请求，再扣一次钱，客户端不要重放旧键。**
- 失败的抽卡不留结果，用同一个键重试会重新抽样。只有成功的结果被回执固定。
- 免费和付费共用一个回执窗口，但同一个键不能换着用。先付费、再拿同一个键免费抽，或者反过来，都返回 `gacha_key_conflict`。
- 背包空间按最坏情况检查，背包快满时可能拒绝一次实际放得下的抽卡。让玩家先清背包再抽。
- 抽卡用缺省的 async 持久级别。进程崩溃不会丢已经回复的抽卡。整机掉电或内核崩溃时，最后一个组提交间隔里已经回复的抽卡可能丢失，扣费、道具、保底和回执会一起丢。客户端用同一个键重发时按新请求重新抽样，只扣一次、发一次，但结果可能和客户端已经展示过的不一样。不能接受时，把 `handlerGachaDraw` 改成 `durability=pipelined`，说明见[模块总览](../README.md)的“持久级别”一节。
- 成功日志不是资产流水，重放也会记一条。要对账请自己记流水。
- 组件直接读写 `PlayerDao`，不能像 wallet、bag 那样挂到别的实体上。两个入口都只在持有该 Player 的进程里、在 Nest 事务中有效，返回的错误要原样交还 Nest。
- 安装只接好了玩家 TCP 接入和自身视图的代码。要让真实客户端连上，还要实现认证器或者装 [login](../login/README.md)，执行 `roost config enable player-tcp`，并且有创建 Player 的入口，例如装 [enter](../enter/README.md)。
- 工程已经自己跑着 Sync Manager 时，安装要加 `--no-self-sync`，再按你自己的接法接入。一个进程里不能有两个 Manager。
- 没有卸载命令，模块库以后的改动也不会进你的工程。安装方面的通用限制见[模块总览](../README.md)的“限制”一节。

## 测试

```sh
roost module verify gacha
```

模块自带的用例使用真实的协议、controller、Nest 引擎和生成的代码，提交器是内存替身。用例不经过真实的存储和真实的 TCP 链路。

用例装载自己的三张表（`gachaLoad`）。你改工程的 `gacha_pool.csv`、`gacha_drop.csv`、`item.csv` 不影响这条命令的结果。
