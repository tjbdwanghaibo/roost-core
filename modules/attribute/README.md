# attribute

给玩家加一组战斗属性：生命 `HP`、攻击 `Attack`，以及由公式算出的战力 `Power`。属性分三层：**基础层**随等级成长并落库，**装备层**由别的模块提供来源，**最终层**是两者相加，再推导出 `Power`。需要“等级成长加装备加成”的面板属性时用它。

```sh
roost module add attribute
```

依赖 profile，玩家等级来自 `Profile().Level()`。安装时会把 profile 和它依赖的 enter 一起装上。combat 依赖本模块。安装还会启用 `nest` Mod 和 `attribute` 特性。

## 用法

属性是挂在 Player 上的一个组件。在已经锁住 Player 的 handler 里，通过 `Attribute()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `Final() (*gameattr.Combat, bool)` | 返回最终属性的副本。最终层为空时第二个返回值是 `false`。副本可以在释放锁之后继续用 |
| `Refresh() error` | 在 Nest 事务里重算全部三层。玩家还没有持久的基础记录时，这一次会把缺省基础值写进持久层 |
| `RefreshGear() error` | `Refresh` 的别名，装备层来源变化时调用 |
| `LevelUp(levels int32) error` | 基础层一次成长 `levels` 级并重算。由升级事件的监听调用，一般不用直接调 |

具体组件上还有一个不在 `view.Attribute` 接口里的方法，通过 `AttributeComp()` 调用：

| 方法 | 作用 |
| --- | --- |
| `Container() *coreattr.Container` | 返回基础、装备、最终三层的副本。装备层的选择器是 `attribute.Gear`。改副本不影响实体 |

上面的 `gameattr` 是工程里的 `game/modules/gameplay/attribute` 包，`coreattr` 是框架的 `github.com/tjbdwanghaibo/roost-core/gameplay/attribute` 包。

### 在玩家自己的 handler 里读属性

把 handler 的目标参数声明成 `view.IAttributeEntity`。同一笔里还要用别的组件时，声明成 `view.PlayerEntity`。

```go
p, ok := target.Attribute().Final()
if ok {
	damage := p.Attack // p 是副本，释放锁后也能继续用
	_ = damage
}
```

`ok` 为 `false` 表示最终层还没有建立。

### 在没有锁住玩家的地方读属性

用生成的 Sender，`playerEntityID` 是玩家的完整实体号：

```go
resp, err := syncsender.NewAttributeGetSender(client).Sync_AttributeGet(ctx, playerEntityID, &pb.AttributeGetRequest{})
```

### 让客户端读属性

模块自带协议 `AttributeGet`。请求 `AttributeGetRequest` 没有字段，应答是 `AttributeGetResponse{Code, Reason, HP, Attack, Power}`。读的是发请求的玩家自己的最终属性，玩家身份取自登录会话。最终层为空时应答里三个值都是 0。

协议背后的 handler `handlerAttributeGet` 声明了 `//roost:nest durability=memory`：不开事务，不取回滚快照，不写 WAL。在这个 handler 里改持久字段会 panic。

属性变化也会随玩家的自身视图同步下发，见[数据](#数据)。

### 改成长数值和战力公式

属性定义在 `game/modules/gameplay/attribute/combat.go`，这个文件归工程所有，直接改：

| 定义 | 缺省内容 |
| --- | --- |
| `Combat` 结构 | 带 `//roost:attribute` 标注。属性号、Setter 和公式更新代码由生成器产出 |
| `_Power` | 推导公式 `Power = Attack*2 + HP/10`。`Power` 不能直接写 |
| `ForLevel(level)` | 没有基础记录时的缺省基础值：`HP = 100 + level*10`，`Attack = 10 + level*2` |
| `(*Combat).LevelUp(levels)` | 每级 `HP +10`、`Attack +2` |

升级只在现有基础值上加成长量。你自己加进持久基础层的数值，升级后会保留。

### 加一种属性

1. 在 `Combat` 结构里加一个带 `attr` 标签的字段，运行 `roost generate`。
2. `game/components/attribute/attribute.go` 的 `refresh` 和 `game/components/attribute/gear.go` 的 `CollectPlayerGear` 目前只合并 `HP` 和 `Attack`。在这两处补上新属性的合并和溢出检查。
3. 给协议 `AttributeGet` 的应答加上对应字段。

### 加一个属性来源

坐骑、称号、公会科技这类加成，登记成一个装备层来源。在你自己的包的 `init` 里调用 `OnAttributeGear`：

```go
func init() {
	attribute.OnAttributeGear("mount", func(owner view.PlayerEntity) (*gameattr.Combat, error) {
		p := &gameattr.Combat{}
		p.SetHP(50)
		p.SetAttack(5)
		p.Update()
		return p, nil
	})
}
```

这里的 `attribute` 是工程里的 `game/components/attribute` 包。登记点的签名是 `OnAttributeGear(name string, hook AttributeGearHook)`，钩子类型是 `func(view.PlayerEntity) (*gameattr.Combat, error)`。

- 钩子在 `Refresh` 里、持有 Player 锁时调用，只能读同一个 Player。
- 多个来源按名字排序，`HP` 和 `Attack` 各自相加。
- 钩子返回错误，这次刷新和所在的事务都会失败。
- 没有加成时返回一个空的 `&gameattr.Combat{}`。返回 `nil` 会被当成越界，报 `attribute_overflow`。
- 只在 `init` 里登记。重名、空名或钩子为 `nil` 会直接 panic。

来源变化时，在同一笔事务里调 `Attribute().RefreshGear()`。也可以在属性组件上监听来源变化的实体事件，写法照 equipment 联动的 `attribute_equipment.go`。不要直接写 `AttributeGear` 或 `AttributeFinal` 字段。

### 属性变化时顺带做点别的

最终属性变化时，组件会在宿主上发布实体事件 `event.AttributeChanged{}`。只有业务刷新确实改变了最终值才发布。加载时的重建和没有变化的刷新不发布。

在你自己的组件或实体上写一个监听：

```go
//roost:listen
func (c *Component) OnAttributeChanged(ev event.AttributeChanged) error {
	// 和属性刷新在同一笔事务里执行，只能改已经锁定的实体
	return nil
}
```

监听只登记到挂着它的那种实体上。只关心 Player，就写在 Player 上，或者写在只挂在 Player 上的组件上。监听里不能再调 `Refresh`，不能做 I/O，也不能另开事务。监听返回的错误会交还给调用方，属性和监听里的修改一起回滚。

### 给别的实体也挂属性

怪物、NPC、防御塔、宠物都可以用同一个组件，不用新写模块。组件通过宿主接口 `attribute.Owner` 取状态，不认具体实体。

1. 在那个实体的 DAO（`db/def/<实体>.go`）里加三个字段。store 键自己起，发布后不要再改。

   ```go
   AttributeBase  AttributeValues `store:"attribute_base" dao:"persist,sync"`
   AttributeGear  AttributeValues `store:"attribute_gear" dao:"nopersist,nosync"`
   AttributeFinal AttributeValues `store:"attribute_final" dao:"nopersist,sync"`
   ```

   持久和非持久的划分不要改。同步与否按这个实体给谁看来定。

2. 在实体结构体里加组件字段，然后运行 `roost generate`。

   ```go
   attribute *attribute.Component `comp:"attribute.CompTypeAttribute"`
   ```

   生成器会写出 `Attribute()` 访问器，以及 `AttributeBase()`、`AttributeGear()`、`AttributeFinal()` 三个宿主方法。

3. 在实体包里手写 `AttributeLevel() int32`。基础层没有记录时按它派生。

4. 有装备层来源时，再实现可选的 `CollectAttributeGear() (*gameattr.Combat, error)`。不实现的话装备层为空。

5. 宿主等级变了之后，在同一笔事务里调 `LevelUp(升了几级)`。

之后 `view.IAttributeEntity` 的 handler 对这个实体同样适用。挂了属性的实体分属不同服务时，handler 要写明 `target=<实体>`。

模块测试里的 `TestAttributeSecondHost*` 是一个完整的例子，在 `game/handler/attribute_test.go`。

## 重算时机

| 时机 | 发生什么 |
| --- | --- |
| 加载实体 | 重建装备层和最终层，不写基础层。没有基础记录时按当前等级用 `ForLevel` 派生 |
| 玩家升级 | 组件监听 `event.ProfileLevelUp`，调 `LevelUp(To - From)`。和经验、等级在同一笔事务里 |
| 你调 `Refresh()` 或 `RefreshGear()` | 重算三层，基础层有变化时落库 |

升级成长和装备变化引起的刷新，都在调用方的同一笔 Nest 事务里。任何一个监听或装备层来源失败，经验、等级、基础层、最终层一起回滚。

`Power` 的算法是先把各层的 `HP`、`Attack` 相加，再对合计值推导一次。它不是各层 `Power` 的和。

## 数据

三层都在 `PlayerDao` 上，类型是 `AttributeValues`。内容是“属性号 → 值”的 map，值为 0 的属性不存。

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.AttributeBase` | 基础层 | 是 | 是，只有玩家本人可见 |
| `PlayerDao.AttributeGear` | 装备层 | 否，加载时重算 | 否 |
| `PlayerDao.AttributeFinal` | 最终层 | 否，加载时重算 | 是。装了 scene 后附近玩家也能看到 |

模块没有配置表。成长数值和公式写在 `game/modules/gameplay/attribute/combat.go`。

## 事件

| 事件 | 方向 | 说明 |
| --- | --- | --- |
| `event.AttributeChanged{}` | 发布 | 业务刷新改变了最终值时，在宿主上发布 |
| `event.ProfileLevelUp` | 监听 | 组件方法 `OnProfileLevelUp`，`//roost:listen priority=30`。只在发布这个事件的实体上起作用，也就是 Player |

## 错误码

| 码 | 含义 |
| --- | --- |
| `attribute_overflow` | 属性为负，或者超过支持的范围。单项上限是 `math.MaxInt64/4` |

组件拒绝溢出时会记一条 Warn 日志，带 `entity_id` 和 `entity_kind`。

## 文件

安装后写进工程的文件：

| 文件 | 内容 |
| --- | --- |
| `game/components/attribute/attribute.go` | 组件逻辑、类型号 `attribute.CompTypeAttribute`、工厂登记、宿主接口 `attribute.Owner` |
| `game/components/attribute/gear.go` | 登记点 `OnAttributeGear` |
| `game/components/attribute/profile.go` | 升级事件的监听 |
| `game/view/component_attribute.go` | 对外接口 `view.Attribute`、宿主方法 `view.AttributeHolder` |
| `game/entities/player/attribute.go` | Player 手写的 `AttributeLevel` 和 `CollectAttributeGear` |
| `game/modules/gameplay/attribute/combat.go` | 属性定义 |
| `game/handler/attribute_get.go` | Nest handler `handlerAttributeGet` |
| `game/controllers/attribute.go` | 协议端点 `HandleAttributeGet` |
| `protocol/def/attribute_get.go` | 协议 `AttributeGet` |
| `db/def/attribute.go` | 状态类型 `AttributeValues` |
| `game/event/attribute.go` | 事件 `event.AttributeChanged` |
| `internal/errors/attribute.go` | 错误码 |
| `game/handler/attribute_test.go`、`game/modules/gameplay/attribute/combat_test.go` | 模块自带的测试 |

## 和其他模块配合

- 装了 [equipment](../equipment/README.md)：多一个文件 `game/components/attribute/attribute_equipment.go`。它登记来源 `OnAttributeGear("equipment", …)`，按已穿戴的装备和装备等级算装备层。属性组件监听 `event.EquipmentChanged`，方法是 `OnEquipmentChanged`，用缺省优先级。穿卸装备的同一笔事务里会调 `RefreshGear()`。装备规则已经被移除的穿戴物不再提供属性。
- 装了 [enter](../enter/README.md)：多一个文件 `game/components/attribute/attribute_enter.go`。属性组件监听 `event.EnterFirst`，方法是 `OnEnterFirst`，`//roost:listen priority=10`。首次建档时调 `Refresh()`，按初始等级建立基础层和最终层，和建档一起提交或回滚。
- 装了 [scene](../scene/README.md)：`AttributeFinal` 登记为对附近玩家公开的字段。基础层仍然只有本人可见，装备层仍然不下发。
- [combat](../combat/README.md) 依赖本模块，开战时从 `Final()` 取最大生命和攻击。

## 限制

- 只有 `HP`、`Attack`、`Power` 三个属性。要更多属性，按[加一种属性](#加一种属性)改定义文件。
- 没有 buff、临时加成层、百分比加成和随机词条。需要这些时另写一套，不要在本模块上改。可以借鉴它的分层方式：持久层只存基础值，派生层加载时重建，来源经登记点汇总，公式只在合计后推导一次。
- 没有战斗中的当前血量。当前血量在 combat 模块的战斗 DAO 里。
- `HP`、`Attack` 每项不能为负，也不能超过 `math.MaxInt64/4`。越界时返回 `attribute_overflow`，整笔事务回滚。
- 属性不会自动刷新。改了成长数值或装备规则后，在线玩家的属性不变，配置热更也一样。你要在事务里调 `Refresh()`。玩家重新加载时，装备层和最终层会按新规则重算。
- 已经有基础记录的玩家，基础层以记录为准。改 `ForLevel` 只影响还没有基础记录的玩家。
- `AttributeGet` 只读已经派生好的最终层，不触发重算。
- 模块只能装在名为 `Player` 的实体上，文件按 `-template game` 的目录布局写。实体叫别的名字的工程装不了。
- 协议、`OnAttributeGear` 登记点、升级监听和各联动都只属于 Player。把组件挂到别的实体时，等级从哪里来、谁在升级时调 `LevelUp`、装备层来源都要你自己接。
- 组件的每个方法只改所在宿主自己的 DAO，并且只在持有该实体的进程里有效。要按另一个实体的状态改属性，比如公会科技加成到成员，同一进程内用多实体 handler，跨进程用 Remote 实体或 Saga。组件不替你协调。
- 属性靠玩家的自身视图下发给客户端。enter 在安装时打开了玩家 TCP 接入和自身视图，但鉴权缺省拒绝所有连接，监听也没有启用。要让真实客户端连上，先接入你自己的鉴权，再运行 `roost config enable player-tcp`。

## 测试

```sh
roost module verify attribute
```

模块自带的用例使用真实的 Nest 引擎、生成的 DAO、属性生成代码和 profile 组件，提交器是替身。它们不经过真实数据库和 TCP 客户端链路，也不检查同步数据是否到达客户端。
