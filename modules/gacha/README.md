# gacha

给玩家加抽卡功能：用金币在卡池里单抽或十连，每一抽获得一个背包道具。价格、掉落权重和硬保底由两张配置表控制，随机数在服务端产生。扣金币、发道具、更新保底与请求去重在同一笔事务里完成，任一步失败则整笔回滚。

```sh
roost module add gacha
```

依赖 [wallet](../wallet/README.md) 和 [bag](../bag/README.md)，安装时会一起装上。工程需要 `nest` Mod、`config` 特性，且实体名为 `Player`。安装时会同时开启玩家 TCP 接入和自身视图，客户端通过自身视图同步保底进度、余额和背包。

装好即自带样例卡池 1：单抽 10 金币，10 抽保底出道具 1003，掉落 bag 自带的道具 1001、1002、1003。

## 配置卡池

卡池定义在 `configs/table/gacha_pool.csv`（schema：`configs/schema/gacha_pool.go`），掉落定义在 `configs/table/gacha_drop.csv`（schema：`configs/schema/gacha_drop.go`）。修改后运行 `roost generate`，配置热更对下一次新抽卡生效，单次十连全程使用同一份配置快照。

`gacha_pool`（主键 `ID`）：

| 列 | 类型 | 规则 | 含义 |
| --- | --- | --- | --- |
| `id` | int64 | 必填，唯一，最小 1 | 池号 |
| `price` | int64 | 最小 1 | 单抽金币价格 |
| `pity_after` | int64 | 最小 1 | 硬保底抽数，抽卡时校验上限 1000000 |
| `pity_item_id` | int64 | 最小 1 | 保底道具号 |
| `off` | bool | | 设为 `true` 关闭卡池 |

`gacha_drop`（主键 `ID`）：

| 列 | 类型 | 规则 | 含义 |
| --- | --- | --- | --- |
| `id` | int64 | 必填，唯一，最小 1 | 行号 |
| `pool_id` | int64 | 最小 1 | 所属池号 |
| `item_id` | int64 | 最小 1 | 道具号，须存在于 `item` 表 |
| `weight` | int64 | 最小 0 | 权重；为 0 表示只从保底产出 |

自带样例数据：

- `gacha_pool.csv`：`1,10,10,1003,false`
- `gacha_drop.csv`：`1,1,1001,80`、`2,1,1002,15`、`3,1,1003,5`

抽卡前会校验整池合法性：池存在且未关闭，`price`、`pity_item_id` 为正，`pity_after` 在 1 到 1000000 之间，掉落不超过 256 行且全部在 `item` 表中，保底道具须出现在掉落表里，总权重为正且不溢出。任一条件不满足时返回 `gacha_pool_invalid`。

### 保底规则

每个卡池独立计数：连续 `pity_after - 1` 抽未出保底道具时，下一抽必出保底道具。随机抽中保底道具也会将计数清零；十连逐抽判断，中途触发后接着从 0 计数。免费单抽与付费抽卡共用该池计数。

如果某个普通奖池或转盘不需要保底，可将 `pity_after` 填上限 1000000、`pity_item_id` 填该池的一个普通道具（如权重最大项）。

## 用法

### 让客户端抽卡

客户端发 `GachaDraw` 协议（`protocol/def/gacha_draw.go`），身份取自登录会话：

| 消息 | 字段 | 含义 |
| --- | --- | --- |
| `GachaDrawRequest` | `Key`、`PoolID`、`Count` | `Key` 为 1 到 64 字节请求键（ASCII 字母、数字、`-`、`_`、`:`）；`Count` 只能是 1 或 10 |
| `GachaDrawResponse` | `Code`、`Reason`、`Cost`、`Balance`、`Items`、`Misses` | `Items` 为按抽取顺序排列的道具号列表；`Balance` 与 `Misses` 为成交时快照 |

重试约定：

- 超时重发须带同一个 `Key`、`PoolID` 和 `Count`，服务端命中回执直接返回原结果（即便卡池后续下架或改表）。
- 同一个 `Key` 换了池号、抽数，或在付费与免费之间混用，返回 `gacha_key_conflict`。
- 被拒绝的抽卡不留回执，可用同一个 `Key` 重试并重新抽样。

### 在服务端抽卡与做免费抽

抽卡组件挂在 Player 上（`gacha.CompTypeGacha`，接口在 `game/view/component_gacha.go`）。在已锁住 Player 的 handler 里把目标声明成 `view.IGachaEntity` 或 `view.PlayerEntity`，通过 `Gacha()` 调用：

| 方法 | 作用 |
| --- | --- |
| `Draw(key string, poolID, count int64) (GachaResult, error)` | 扣金币的单抽或十连 |
| `DrawFree(key string, poolID int64) (GachaResult, error)` | 不扣金币的单抽，不碰钱包；`Cost` 为 0，`Balance` 为当时余额 |

`GachaResult{Cost, Balance, Items, Misses, Replayed}` 中的 `Replayed` 为 `true` 表示命中回执重放、本次未写任何数据。

```go
r, err := target.Gacha().Draw(key, poolID, count)
if err != nil {
	return nil, err // 原样返回，让 Nest 回滚整笔事务
}
```

做每日免费抽或活动送抽时，在自己的 Nest handler 中先调 `DrawFree`，仅当 `!r.Replayed` 时扣减次数；次数不足返回错误即可让 Nest 一并回滚本次抽卡：

```go
r, err := target.Gacha().DrawFree(request.Key, wheelPoolID)
if err != nil {
	return nil, err
}
if !r.Replayed {
	today := int64(clock.BusinessDay(time.UnixMilli(nowUnixMilli)))
	if state.GetFreeDay() >= today {
		return nil, apperrors.ErrWheelFreeUsed
	}
	state.SetFreeDay(today)
}
```

若某个卡池只允许免费抽、不允许客户端付费抽，需在 `game/controllers/gacha.go` 的 `HandleGachaDraw` 中拦截该池号（表里的 `price` 仍需填正数）。

不在该玩家事务里时，用生成的同步 Sender 调 `handlerGachaDraw`（不可在 Nest handler 内部调用）：

```go
resp, err := syncsender.NewGachaDrawSender(client).Sync_GachaDraw(ctx, playerEntityID,
	&pb.GachaDrawRequest{Key: key, PoolID: poolID, Count: count})
```

### 背包预检查与规则修改

组件在抽样之前会按最坏情况预检背包容量（遍历本池所有候选道具，含权重为 0 的保底项）：必须通过 `bag.ItemRule`，每种候选道具持有量加 `Count` 不超堆叠上限，且现有种类数加 `min(Count, 未持有候选种类数)` 不超 `bag.MaxKinds`。这能防止玩家靠塞满背包触发回滚来刷抽样结果。

需要定制保底算法、货币、抽数或窗口上限时，直接修改工程内的 `game/components/gacha/gacha.go`（`GachaReceiptWindow`、`GachaMaxPools`、`Draw`）与 `rules.go`（`gachaRules`、`gachaPick`）。**修改流程时须保持两处先后顺序**：回执重放判断在配置查询之前，背包预检在抽样之前。

## 数据

定义在 `db/def/gacha.go`：

| 字段 | 内容 | store 键 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `PlayerDao.Gacha`（`GachaState{Misses}`） | 各池连续未出保底道具的抽数 | `gacha` | 是 | 是，仅本人可见 |
| `PlayerDao.GachaLedger`（`GachaLedger{Receipts, NextSeq}`） | 最近 64 次成功抽卡的回执（`GachaReceipt`） | `gacha_ledger` | 是 | 否 |

抽卡回执独立于 wallet 的去重窗口。

## 错误码

定义在 `internal/errors/gacha.go`：

| 码 | 含义 |
| --- | --- |
| `gacha_key_invalid` | 请求键不合规或请求为空 |
| `gacha_key_conflict` | 同一个键换了池号、抽数，或在付费与免费间混用 |
| `gacha_count_invalid` | 抽数不是 1 或 10 |
| `gacha_pool_invalid` | 卡池不存在、已关闭或配置不合法 |
| `gacha_overflow` | 总价溢出或回执序号用尽 |
| `gacha_pool_limit` | 玩家记录保底的卡池数达到上限 |

金币不足和背包空间不足时，原样透出 wallet 和 bag 的错误码（如 `wallet_short`、`bag_stack_full`、`bag_kinds_full`、`bag_item_invalid`）。

## 日志与模块配合

- 日志：`game/controllers/gacha.go` 在提交返回后以 Info 级别记录 `gacha: draw completed`（含 `player_id`、`request_key`、`pool_id`、`count`、`cost`、`balance`、`items`）。重放也会记一条，不能当资产流水；服务端直接调 `Draw`/`DrawFree` 需调用方自行记日志。
- 模块配合：本模块不带 `with/` 联动文件，也不发布事件。付费抽卡会经 wallet 扣款，从而触发一次 `event.WalletSpent`（`DrawFree` 不触发）。

## 测试

```sh
roost module verify gacha
```

自带用例使用真实的协议、controller、Nest 引擎和内存提交器，不经过真实存储和 TCP。用例会装载内置测试配置表，修改工程 CSV 不影响该命令结果。

## 限制

- 仅消耗 wallet 的单一金币、仅产出 bag 堆叠道具；不含抽卡券、大小保底、跨池继承、重复卡转碎片、英雄/随机装备实例或概率公示接口。
- 使用 `math/rand/v2` 服务端随机，不接受客户端种子，无外部可验证随机承诺。
- 一次只能抽 1 次或 10 次；`DrawFree` 仅支持单抽（免费十连需用不同请求键调十次）。
- 单池最多 256 行掉落；每名玩家最多记录 64 个卡池的保底（`GachaMaxPools`），删表行不会自动清掉玩家已有保底进度，池号发布后不可复用。
- 回执仅保留最近 64 次成功抽卡（`GachaReceiptWindow`），超窗旧键再发会被当作新请求再次扣款。
- 背包预检按最坏情况计算，背包接近上限时可能拒绝一次实际放得下的抽卡。
- 默认使用 `async` 持久级别。整机掉电时，最后一个组提交间隔内已回复的抽卡可能丢失（扣费、道具、保底和回执一起丢），客户端重发会按新请求重新抽样；若无法接受结果变化，请将 `handlerGachaDraw` 改为 `durability=pipelined`（参见[模块总览](../README.md)的“持久级别”一节）。
- 组件直接绑定 `PlayerDao`，只能挂在 `Player` 实体上并在持有该实体锁的进程内调用。
- 安装打开了 TCP 接入和自身视图代码，但真实客户端接入前还需配置鉴权（或装 [login](../login/README.md)）、执行 `roost config enable player-tcp` 并提供建档入口（如装 [enter](../enter/README.md)）。工程已有自建 Sync Manager 时，安装需加 `--no-self-sync`。
