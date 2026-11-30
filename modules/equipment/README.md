# equipment

给玩家加一套按槽位穿卸的装备。装备就是背包里的堆叠道具：穿上时从背包扣一件，卸下时退回一件，两边在同一笔事务里。哪些道具能穿、穿在哪个槽、每级加多少属性，写在一张配置表里。需要“固定属性、按槽位穿戴”的装备时用它。

```sh
roost module add equipment
```

依赖 bag，安装时会把它一起装上。没有模块依赖 equipment。attribute、combat、scene 和它有联动，见[和其他模块配合](#和其他模块配合)。要让装备真的加属性，再装 attribute。

工程需要 `nest` Mod 和配置表（configdata）。模块装在名为 `Player` 的实体上。安装时会一并打开玩家 TCP 接入和自身视图，但真实客户端还连不上，要做的事见[限制](#限制)。

## 用法

装备是挂在 Player 上的一个组件。在已经锁住 Player 的 handler 里，通过 `Equipment()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `Equip(itemID int64, level int32) (slot int32, replaced int64, err error)` | 穿上一件。组件自己从背包扣新的、把旧的退回背包。返回穿进的槽号和被换下的道具号，没有换下时 `replaced` 为 0 |
| `Unequip(slot int32) (itemID int64, found bool, err error)` | 卸下一个槽。组件把道具退回背包后清槽。空槽返回 `found=false`，不算错误 |
| `Worn(slot int32) (int64, int32, bool)` | 读一个槽：道具号、等级、是否有装备 |
| `RangeWorn(fn func(int32, int64, int32) bool)` | 遍历所有穿着的装备。`fn` 的参数依次是槽号、道具号、等级，返回 `false` 停止 |

这四个方法都只能在持有 Player 锁的 Nest 事务里调用，`Worn` 和 `RangeWorn` 也一样。`Equip` 和 `Unequip` 返回的错误要原样交还 Nest，让背包和穿戴一起回滚。

各种情况下背包怎么变，见[穿卸规则](#穿卸规则)。

### 让客户端穿卸

模块自带两条请求 / 应答协议。玩家身份取自登录会话，请求里不用带玩家号。

| 协议 | 请求 | 应答 |
| --- | --- | --- |
| `EquipmentEquip` | `EquipmentEquipRequest{ItemID}` | `EquipmentEquipResponse{Code, Reason, Slot, Replaced}`。`Slot` 是穿进的槽，`Replaced` 是被换下的道具号，没有为 0 |
| `EquipmentUnequip` | `EquipmentUnequipRequest{Slot}` | `EquipmentUnequipResponse{Code, Reason, ItemID, Found}`。空槽时 `Found` 为 `false`，`Code` 仍是 0 |

客户端穿上的装备等级固定为 1。被拒绝时错误码放在应答的 `Code` 里。

没有“查询穿戴”的协议。穿戴随玩家的自身视图同步给本人。

### 在自己的 handler 里读、改穿戴

把 handler 的目标参数声明成 `view.IEquipmentEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
slot, replaced, err := target.Equipment().Equip(itemID, 1)
if err != nil {
	return err // 错误要原样返回，让背包和穿戴一起回滚
}
```

背包的扣和退都由组件做，调用方不要再自己动背包。服务端代码可以传 1 到 10000 的等级。

### 从别处让玩家穿卸

没有锁住该玩家的地方，用生成的 Sender：

```go
resp, err := syncsender.NewEquipmentEquipSender(client).Sync_EquipmentEquip(ctx, playerEntityID, &pb.EquipmentEquipRequest{ItemID: itemID})
```

卸下用 `NewEquipmentUnequipSender(client).Sync_EquipmentUnequip`，请求是 `&pb.EquipmentUnequipRequest{Slot: slot}`。`playerEntityID` 是玩家的完整实体号。这条路走的是协议背后的 handler，等级同样固定为 1。

### 加装备、改槽位和加成

改 `configs/table/equipment_item.csv`，然后运行 `roost generate`。道具本身要先在 bag 的 `item` 表里。列的含义见[配置表](#配置表)。

### 加槽位名字

在 `game/modules/equipment/equipment.go` 里加常量，照 `SlotWeapon`、`SlotArmor` 的写法。槽号最大到 `MaxSlots`。

### 做强化

模块没有强化协议。自己写一个 Nest handler，对已经穿着的那件再调一次 `Equip`，传新的等级：

```go
itemID, level, ok := target.Equipment().Worn(slot)
if !ok {
	return nil // 槽是空的，按你的业务处理
}
// 强化的消耗（材料、金币）在这里扣，和下面的改等级在同一笔事务里
if _, _, err := target.Equipment().Equip(itemID, level+1); err != nil {
	return err
}
```

同一件道具只换等级时，组件只改等级，不动背包。

### 穿卸之后顺带做点别的

每次穿上或卸下成功修改穿戴之后，组件会在 Player 上发布事件 `event.EquipmentChanged{Slot}`。重算战力、换外观这类事，在你自己的组件或 Player 实体上写一个监听：

```go
//roost:listen
func (c *Component) OnEquipmentChanged(ev event.EquipmentChanged) error {
	// 和穿卸在同一笔事务里执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

组件上的监听通过自己的宿主拿别的组件。监听返回错误时，穿戴、背包和所有监听的写入一起回滚。不要去改 `Equip` 和 `Unequip` 里的顺序。

## 穿卸规则

| 情况 | 背包 | 穿戴 | 事件 |
| --- | --- | --- | --- |
| 穿上，槽是空的 | 扣一件新道具 | 写入这个槽 | 发布 |
| 穿上，槽里是另一种道具 | 先扣一件新道具，再退回旧道具 | 换成新道具，`replaced` 是旧道具号 | 发布 |
| 穿上，槽里是同一道具、同一等级 | 不动 | 不变，直接返回成功，`replaced` 为 0 | 不发布 |
| 穿上，槽里是同一道具、等级不同 | 不动，背包是空的也能换 | 只改等级，`replaced` 为 0 | 发布 |
| 卸下，槽里有装备 | 退回一件 | 清掉这个槽 | 发布 |
| 卸下，槽是空的 | 不动 | 不变，返回 `found=false` | 不发布 |

穿、卸、背包的扣和退、监听的写入都在一笔事务里。任何一步失败，或者提交被拒，全部回滚。

换装时先扣后退。新道具扣到 0 会腾出一个种类位置，背包种类已满时，退回的旧道具可以用这个位置。

两条协议的 handler 是 `handlerEquipmentEquip` 和 `handlerEquipmentUnequip`，都声明了 `//roost:nest rollback=undo`，持久级别用缺省的 async。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Equipment`（`EquipmentState{Slots}`） | `Slots` 是“槽号 → `GearPiece{ItemID, Level}`”的 map | 是 | 是，只有玩家本人可见。装了 scene 后附近玩家也能看到 |

穿戴变化通过玩家的自身视图同步，没有单独的推送协议。

## 配置表

表名是 `equipment_item`，主键是 `ItemID`。列定义在 `configs/schema/equipment_item.go`，数据在 `configs/table/equipment_item.csv`。它是一张独立的表，不改 bag 的道具表。

| 列 | 类型 | 规则 | 含义 |
| --- | --- | --- | --- |
| `item_id` | int64 | 必填，唯一，最小 1，引用 `item` 表 | 道具号。一种道具只能对应一个槽 |
| `slot` | int32 | 最小 1 | 穿在哪个槽 |
| `attack` | int64 | 最小 0 | 每级的攻击加成 |
| `hp` | int64 | 最小 0 | 每级的生命加成 |

自带三行数据，引用 bag 自带的三种道具：

| item_id | slot | attack | hp |
| --- | --- | --- | --- |
| 1001 | 2 | 0 | 25 |
| 1002 | 1 | 5 | 0 |
| 1003 | 1 | 15 | 5 |

运行时还有一道检查：`slot` 超过 32，或者 `attack`、`hp` 超过 1e12 的行，这件道具不能穿，返回 `equipment_item_invalid`。

读表用 `game/modules/equipment/equipment.go` 里的规则函数：

| 函数 | 作用 |
| --- | --- |
| `Lookup(itemID int64) (slot int32, attack, hp int64, ok bool)` | 读一种道具的装备规则。表里没有这一行，或者这一行没通过运行时检查，`ok` 为 `false` |
| `SlotFor(itemID int64) (int32, bool)` | 只取槽号 |
| `ValidSlot(slot int32) bool` | 槽号是否在 1 到 `MaxSlots` 之间 |
| `Slots() []int32` | 返回全部槽号，1 到 `MaxSlots` |

同一个文件里的常量：

| 常量 | 值 | 含义 |
| --- | --- | --- |
| `SlotWeapon` | 1 | 武器槽 |
| `SlotArmor` | 2 | 防具槽 |
| `MaxSlots` | 32 | 槽号上限 |
| `MaxLevel` | 10000 | 等级上限 |
| `MaxStat` | 1000000000000（1e12） | `attack`、`hp` 每级加成的上限 |

## 事件

| 事件 | 方向 | 说明 |
| --- | --- | --- |
| `event.EquipmentChanged{Slot}` | 发布 | 穿上或卸下成功修改穿戴之后，在 Player 上发布。`Slot` 是变化的槽。定义在 `game/event/equipment.go` |

## 错误码

| 码 | 含义 |
| --- | --- |
| `equipment_item_invalid` | 这个道具没有合法的装备规则 |
| `equipment_level_invalid` | 等级不在 1 到 10000 之间 |
| `equipment_slot_invalid` | 槽号不在 1 到 32 之间 |

错误码定义在 `internal/errors/equipment.go`，码值在安装时分配。

背包的拒绝会原样透出 bag 的码：

| 码 | 什么时候出现 |
| --- | --- |
| `bag_short` | 穿的时候背包里没有这件道具 |
| `bag_stack_full`、`bag_kinds_full` | 退回道具时背包放不下 |
| `bag_item_invalid` | 要退回的道具已经从 bag 的道具表里删掉 |

## 日志

模块在端点里记两条成功日志，级别是 Info，都在提交返回之后才写：

| 日志 | 位置 | 字段 |
| --- | --- | --- |
| `equipment: equip completed` | `game/controllers/equipment.go` | `player_id`、`item_id`、`slot`、`replaced` |
| `equipment: unequip completed` | `game/controllers/equipment.go` | `player_id`、`slot`、`item_id`、`found` |

## 装进工程的文件

| 文件 | 内容 |
| --- | --- |
| `game/components/equipment/equipment.go` | 组件逻辑、类型号 `equipment.CompTypeEquipment`、工厂登记 |
| `game/view/component_equipment.go` | 对外接口 `view.Equipment` 和 `view.EquipmentHolder` |
| `game/modules/equipment/equipment.go` | 规则函数和常量 |
| `game/handler/equipment_equip.go`、`equipment_unequip.go` | Nest handler `handlerEquipmentEquip`、`handlerEquipmentUnequip` |
| `game/controllers/equipment.go` | 协议端点 `HandleEquipmentEquip`、`HandleEquipmentUnequip` |
| `protocol/def/equipment_equip.go`、`equipment_unequip.go` | 两条协议的定义 |
| `db/def/equipment.go` | 状态类型 `EquipmentState`、`GearPiece` |
| `game/event/equipment.go` | 事件 `event.EquipmentChanged` |
| `configs/schema/equipment_item.go`、`configs/table/equipment_item.csv` | 配置表的列定义和数据 |
| `internal/errors/equipment.go` | 错误码 |
| `game/handler/equipment_test.go` | 模块自带的用例 |

装进去之后这些都是工程自己的代码，可以直接改。

## 和其他模块配合

本模块自己不带联动文件。联动都写在对方模块里：

| 组合 | 效果 |
| --- | --- |
| 装了 [attribute](../attribute/README.md) | 每件穿着的装备给装备层加 `attack × 等级` 和 `hp × 等级`。穿卸的同一笔事务里重算属性。加载玩家时按已穿的装备重建属性层，这一层不落库 |
| 装了 [combat](../combat/README.md) | 换装带来的属性变化在下一拍才进入战斗。换装被拒时，战斗里保持原来的属性 |
| 装了 [scene](../scene/README.md) | `Equipment` 字段对场景里附近的其他玩家公开。背包等别的私有状态仍然只有本人可见 |

`-template game-demo` 建的参考工程，装备用的就是这个模块。

## 限制

- 没有物品实例。没有耐久、随机词条、镶嵌和套装，每件装备也不能各不相同或者单独交易。需要这些时不要直接用它，自己扩展 `GearPiece`，或者另写组件。可以借鉴它的做法：穿戴和背包变化放在一笔事务里，先扣后退。
- 等级只属于“穿着”这件事。卸下退回的是基础堆叠道具，等级不保留。
- 模块自己不算属性。`attack` 和 `hp` 只是表里的数，单装 equipment 时没有代码读这两列。要加到角色身上，装 [attribute](../attribute/README.md)。
- 客户端不能指定等级，也没有强化、升级的协议。要做强化，按[做强化](#做强化)自己写 handler。
- 槽号 1 到 32，每槽一件。等级 1 到 10000。`attack`、`hp` 每级最多 1e12。
- 重复的穿卸只按当前状态判断，协议不带请求键。延迟到达的旧请求可能再次改变穿戴，客户端应该以同步下来的穿戴为准，不要对穿卸自动重发。
- 从 `equipment_item` 删掉一行后，这件道具不能再穿，已经穿着的不再提供属性，但仍然留在槽里。模块不会自动销毁或退回，数据迁移要你自己做。
- 卸下时道具要能退回背包。背包放不下，或者这件道具已经从 bag 的道具表里删掉，卸下会失败，装备留在槽里。
- 进程里没有装载配置表时，任何道具都返回 `equipment_item_invalid`。你另起的测试包要自己装载 `item` 和 `equipment_item` 两张表，写法见 `game/handler/equipment_test.go` 的 `equipmentLoad`。
- 成功日志不是流水。重复的穿卸请求也会成功并再记一条，不要拿日志对账。
- 穿卸用缺省的 async 持久级别。整机掉电时，最后一小段已经回复客户端的穿卸可能丢失。穿戴和背包在同一笔提交里，会一起丢。
- 模块只能装在名为 `Player` 的实体上，文件按 `-template game` 的目录布局写。组件的宿主也固定是 Player，不能挂到别的实体上。
- 安装时打开了玩家 TCP 接入和自身视图，客户端可以收到穿戴和背包的初始全量和后续变化。但生成的鉴权缺省拒绝所有连接，监听也没有启用。要让真实客户端连上，先实现认证器或者装 [login](../login/README.md)，再运行 `roost config enable player-tcp`。玩家的 Player 实体也要先建出来，可以装 [enter](../enter/README.md)。
- 工程已经自己跑 entitysync Manager 时，安装要加 `--no-self-sync`。一个工程里不能同时创建两个 Manager。选项说明见[模块总览](../README.md)的命令选项表。
- 联动文件只在一对模块里后装的那个安装时写入，并且引用双方已经装好的源码。你改过本模块的接口之后再装 attribute、combat 或 scene，联动文件可能编译不过。`roost module add` 不编译工程，装完要跑 `roost module verify`。

## 测试

```sh
roost module verify equipment
```

模块自带的用例使用真实的 Nest 引擎、生成的 Sender 和协议端点，以及真实装载的测试配置表。提交器是内存替身。用例不经过真实存储和真实 TCP，也不覆盖跨机恢复。
