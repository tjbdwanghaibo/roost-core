# equipment

给玩家加一套按槽位穿卸的固定属性装备。装备即背包里的堆叠道具：穿上时从背包扣一件，卸下时退回一件，穿戴状态与背包在同一笔事务里变更。哪些道具可穿、对应哪个槽位以及每级加成写在配置表里。

```sh
roost module add equipment
```

依赖 [bag](../bag/README.md)，安装时会一起装上。要让装备加成真正作用于角色属性，再装 [attribute](../attribute/README.md)。工程需要 `nest` Mod、配置表功能，且实体名为 `Player`。安装时会打开玩家 TCP 接入和自身视图。

## 配置装备表

装备规则在独立配置表 `equipment_item`（主键 `ItemID`，schema：`configs/schema/equipment_item.go`，数据：`configs/table/equipment_item.csv`），不修改 bag 的 `item` 表。改完后运行 `roost generate`。

| 列 | 类型 | 规则 | 含义 |
| --- | --- | --- | --- |
| `item_id` | int64 | 必填，唯一，最小 1，引用 `item` 表 | 道具号，一种道具只对应一个槽位 |
| `slot` | int32 | 最小 1 | 穿戴槽位号（运行时限制 1 到 32） |
| `attack` | int64 | 最小 0 | 每级攻击加成（运行时上限 1e12） |
| `hp` | int64 | 最小 0 | 每级生命加成（运行时上限 1e12） |

自带三行样例数据（引用 bag 自带的道具）：

| `item_id` | `slot` | `attack` | `hp` |
| --- | --- | --- | --- |
| 1001 | 2 | 0 | 25 |
| 1002 | 1 | 5 | 0 |
| 1003 | 1 | 15 | 5 |

规则查询函数和常量在 `game/modules/equipment/equipment.go`：

- 函数：`Lookup(itemID) (slot, attack, hp, ok)`、`SlotFor(itemID) (slot, ok)`、`ValidSlot(slot)`、`Slots()`。
- 常量：`SlotWeapon = 1`、`SlotArmor = 2`、`MaxSlots = 32`、`MaxLevel = 10000`、`MaxStat = 1e12`。自定义槽位常量可照此追加。

## 用法

### 让客户端穿卸

模块提供两条请求 / 应答协议（玩家身份取自登录会话），穿戴状态通过玩家自身视图同步，无单独查询协议：

| 协议 | 请求 | 应答 |
| --- | --- | --- |
| `EquipmentEquip` | `EquipmentEquipRequest{ItemID}` | `EquipmentEquipResponse{Code, Reason, Slot, Replaced}`（无替换时 `Replaced` 为 0） |
| `EquipmentUnequip` | `EquipmentUnequipRequest{Slot}` | `EquipmentUnequipResponse{Code, Reason, ItemID, Found}`（空槽时 `Found` 为 `false`，`Code` 为 0） |

客户端穿上的装备等级固定为 1。

### 在服务端读、改穿戴与做强化

装备组件挂在 Player 上（`equipment.CompTypeEquipment`，接口在 `game/view/component_equipment.go`）。在持有 Player 锁的 Nest handler 里（目标声明为 `view.IEquipmentEntity` 或 `view.PlayerEntity`）通过 `Equipment()` 调用：

| 方法 | 作用 |
| --- | --- |
| `Equip(itemID int64, level int32) (slot int32, replaced int64, err error)` | 穿上一件（服务端可传 1 到 10000 级），组件自动处理背包扣退 |
| `Unequip(slot int32) (itemID int64, found bool, err error)` | 卸下一个槽并退回背包；空槽返回 `found=false` 不报错 |
| `Worn(slot int32) (int64, int32, bool)` | 查询指定槽位的道具号、等级和是否有装备 |
| `RangeWorn(fn func(int32, int64, int32) bool)` | 遍历所有已穿戴装备 |

```go
slot, replaced, err := target.Equipment().Equip(itemID, 1)
if err != nil {
	return err // 原样返回，让背包与穿戴一起回滚
}
```

模块没有强化协议。要做强化时，在自己的 Nest handler 里扣完材料后，对已穿戴的同一道具以新等级再调一次 `Equip`（同道具仅改等级时不碰背包）：

```go
itemID, level, ok := target.Equipment().Worn(slot)
if !ok {
	return nil
}
// 在此扣除强化材料与金币
if _, _, err := target.Equipment().Equip(itemID, level+1); err != nil {
	return err
}
```

不在该玩家事务里时，使用生成的同步 Sender（走协议背后的 `handlerEquipmentEquip` / `handlerEquipmentUnequip`，等级固定为 1）：

```go
resp, err := syncsender.NewEquipmentEquipSender(client).Sync_EquipmentEquip(ctx, playerEntityID, &pb.EquipmentEquipRequest{ItemID: itemID})
```

### 穿卸规则与事件

| 情况 | 背包 | 穿戴 | `event.EquipmentChanged` |
| --- | --- | --- | --- |
| 穿上，空槽 | 扣 1 件新道具 | 写入该槽 | 发布 |
| 穿上，同槽是另一道具 | 先扣新道具，再退旧道具（可复用腾出的种类槽） | 换成新道具，返回 `replaced` | 发布 |
| 穿上，同槽是同道具同等级 | 不动 | 不变，`replaced` 为 0 | 不发布 |
| 穿上，同槽是同道具不同等级 | 不动（空包亦可） | 仅更新等级，`replaced` 为 0 | 发布 |
| 卸下，槽有装备 | 退回 1 件 | 清空槽位 | 发布 |
| 卸下，空槽 | 不动 | 不变，`found=false` | 不发布 |

穿戴实际发生变更后，组件在同一笔事务内发布 `event.EquipmentChanged{Slot}`（`game/event/equipment.go`）：

```go
//roost:listen
func (c *Component) OnEquipmentChanged(ev event.EquipmentChanged) error {
	// 与穿卸在同一笔事务里执行，只能改同一个 Player，不能做 I/O
	return nil
}
```

监听返回错误时，穿戴、背包和监听的写入一起回滚。

## 数据

定义在 `db/def/equipment.go`：

| 字段 | 内容 | store 键 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `PlayerDao.Equipment`（`EquipmentState{Slots}`） | 槽号 → `GearPiece{ItemID, Level}` | `equipment` | 是 | 是，本人可见；装了 scene 后附近玩家可见 |

## 错误码

定义在 `internal/errors/equipment.go`：

| 码 | 含义 |
| --- | --- |
| `equipment_item_invalid` | 道具无合法装备规则（或配置越界） |
| `equipment_level_invalid` | 等级不在 1 到 10000 之间 |
| `equipment_slot_invalid` | 槽号不在 1 到 32 之间 |

背包失败时原样透出 bag 的错误码：`bag_short`（背包无此道具）、`bag_stack_full`、`bag_kinds_full`（退回时背包放不下）、`bag_item_invalid`（要退回的道具已从 `item` 表删除）。

## 日志

`game/controllers/equipment.go` 在提交返回后记录两条 Info 日志：`equipment: equip completed`（含 `player_id`、`item_id`、`slot`、`replaced`）与 `equipment: unequip completed`（含 `player_id`、`slot`、`item_id`、`found`）。重复请求成功也会记录，不能作为资产流水对账。

## 和其他模块配合

本模块自身不含 `with/` 目录，联动由对方模块提供：

- [attribute](../attribute/README.md)：将穿着的装备按 `attack × level` 与 `hp × level` 计入装备层；穿卸同事务重算属性，加载时按已穿戴装备重建非持久层。
- [combat](../combat/README.md)：换装引起的属性变化在下一拍进入战斗；换装失败时保持原属性。
- [scene](../scene/README.md)：将 `Equipment` 字段公开给场景附近玩家。

## 测试

```sh
roost module verify equipment
```

自带用例使用真实 Nest 引擎、生成代码和内存提交器，装载测试配置表，不经过真实存储和 TCP。若在自建测试包中调用，须先装载 `item` 和 `equipment_item` 两张表（参考 `game/handler/equipment_test.go` 中的 `equipmentLoad`），否则所有道具都会返回 `equipment_item_invalid`。

## 限制

- 无独立物品实例：不支持耐久、随机词条、镶嵌、套装或单件交易；等级只绑定在穿戴槽上，卸下退回背包后等级不保留。
- 本模块本身不计算战斗属性（`attack`、`hp` 仅供属性层读取），需要属性生效请装 [attribute](../attribute/README.md)。
- 穿卸协议不带请求键，延迟到达的旧请求可能再次改变穿戴，客户端应以自身视图为准，不要自动重发穿卸请求。
- 从 `equipment_item` 删行后，已穿着的该装备不会自动退回或销毁，但不再提供属性；若从 `item` 表删掉该道具或背包已满，卸下会失败且装备留在槽里。
- 使用默认 `async` 持久级别；整机掉电时最后已回复的穿卸可能丢失，但穿戴与背包同丢同留。
- 组件绑定 `Player` 实体，不能直接挂到其他实体；修改了本模块公开接口后再安装联动模块可能导致编译失败，装完联动务必跑 `roost module verify`。
- 真实客户端连接前还需实现鉴权（或装 [login](../login/README.md)）、运行 `roost config enable player-tcp` 并有建档入口（如装 [enter](../enter/README.md)）。已有自建 Sync Manager 时安装需加 `--no-self-sync`。
