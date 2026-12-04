# attribute

给实体加一组战斗属性：生命 `HP`、攻击 `Attack`，以及由公式推导的战力 `Power`。属性分为三层：**基础层**随等级成长并落库，**装备层**由外部来源汇总，**最终层**为前两层之和并推导 `Power`。

```sh
roost module add attribute
```

依赖 [profile](../profile/README.md)（及其依赖 enter），安装时会一起装上，并启用 `nest` Mod 和 `attribute` 特性。[combat](../combat/README.md) 依赖本模块。

## 用法

### 在服务端读写属性

属性组件挂在 Player 上（`attribute.CompTypeAttribute`，接口在 `game/view/component_attribute.go`）。在已锁住实体的 Nest handler 中（目标声明为 `view.IAttributeEntity` 或 `view.PlayerEntity`），通过 `Attribute()` 调用：

| 方法 | 作用 |
| --- | --- |
| `Final() (*gameattr.Combat, bool)` | 返回最终属性的副本（锁外可用）；最终层尚未建立时第二个返回值为 `false` |
| `Refresh() error` | 在事务内重算全部三层；若尚未落库基础记录，会把缺省基础值写入持久层 |
| `RefreshGear() error` | `Refresh` 的别名，用于装备层来源变更时 |
| `LevelUp(levels int32) error` | 基础层一次成长 `levels` 级并重算（Player 上由升级监听自动调用） |

具体组件类型上另提供 `AttributeComp().Container() *coreattr.Container`，返回基础、装备（选择器 `attribute.Gear`）、最终三层的只读副本。其中 `gameattr` 指工程内的 `game/modules/gameplay/attribute`，`coreattr` 指框架的 `gameplay/attribute`。

```go
p, ok := target.Attribute().Final()
if ok {
	damage := p.Attack
	_ = damage
}
```

不在该玩家事务里时，用生成的同步 Sender 读取最终属性：

```go
resp, err := syncsender.NewAttributeGetSender(client).Sync_AttributeGet(ctx, playerEntityID, &pb.AttributeGetRequest{})
```

### 让客户端读属性

客户端发 `AttributeGet` 协议（`protocol/def/attribute_get.go`），请求无字段，应答为 `AttributeGetResponse{Code, Reason, HP, Attack, Power}`（最终层为空时均为 0）。身份取自登录会话。

对应的 `handlerAttributeGet` 声明了 `durability=memory`（只读、不开事务、不写 WAL，在其中修改持久字段会 panic）。属性变化也会随玩家自身视图同步下发。

### 调整成长数值、公式或新增属性

属性定义在 `game/modules/gameplay/attribute/combat.go`，归工程维护：

- `_Power`：推导公式，缺省 `Power = Attack*2 + HP/10`（合并基础层与装备层后再推导一次，不是各层 `Power` 相加）。
- `ForLevel(level)`：尚无持久基础记录时的缺省值，缺省 `HP = 100 + level*10`、`Attack = 10 + level*2`。
- `(*Combat).LevelUp(levels)`：每级在现有基础值上增加 `HP +10`、`Attack +2`（自定义写进持久基础层的数值会保留）。

要新增一种属性：

1. 在 `Combat` 结构体中加带 `attr` 标签的字段，运行 `roost generate`。
2. 在 `game/components/attribute/attribute.go` 的 `refresh` 与 `gear.go` 的 `CollectPlayerGear` 中补上新属性的合并与溢出校验。
3. 给 `AttributeGetResponse` 增加对应字段。

### 注册属性来源

坐骑、称号、养成等外部加成可通过 `game/components/attribute` 包的 `OnAttributeGear` 登记为装备层来源（仅限 `init` 注册，空名、重名或 nil 钩子会 panic）：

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

- 钩子在 `Refresh` 持有 Player 锁时按注册名排序依次调用，只读同一实体；返回错误会导致所在事务整笔回滚。
- 无加成时返回空的 `&gameattr.Combat{}`（返回 `nil` 会触发 `attribute_overflow`）。
- 来源变化时在同一笔事务内调 `Attribute().RefreshGear()`，或监听对应实体事件，不要直接写 `AttributeGear`/`AttributeFinal`。

### 监听最终属性变化

当业务刷新切实改变了最终属性时，组件在同一笔事务内发布 `event.AttributeChanged{}`（加载重建与最终值未变时不发布）：

```go
//roost:listen
func (c *Component) OnAttributeChanged(ev event.AttributeChanged) error {
	// 与属性刷新同事务执行，不能再调 Refresh 或做 I/O
	return nil
}
```

监听返回错误时，属性与监听的修改一起回滚。

### 给其他实体挂载属性组件

组件通过宿主接口 `attribute.Owner` 解耦，怪物、NPC、宠物等实体可复用同一组件：

1. 在目标实体 DAO（`db/def/<实体>.go`）增加三层字段（保持持久/非持久划分，store 键发布后不改）：

   ```go
   AttributeBase  AttributeValues `store:"attribute_base" dao:"persist,sync"`
   AttributeGear  AttributeValues `store:"attribute_gear" dao:"nopersist,nosync"`
   AttributeFinal AttributeValues `store:"attribute_final" dao:"nopersist,sync"`
   ```

2. 在实体结构体加字段 `attribute *attribute.Component \`comp:"attribute.CompTypeAttribute"\`` 并运行 `roost generate`。
3. 在实体包实现 `AttributeLevel() int32`；有装备层来源时再实现可选的 `CollectAttributeGear() (*gameattr.Combat, error)`。
4. 宿主升级时在同事务中调用 `LevelUp(levels)`。

完整示例见 `game/handler/attribute_test.go` 中的 `TestAttributeSecondHost*`。

## 重算时机与数据

重算时机：

- **实体加载**（`OnInitFinish`）：按持久基础层（无记录则按 `ForLevel` 派生）重建装备层和最终层，不写基础层，不发事件。
- **玩家升级**：组件以 `priority=30` 监听 `event.ProfileLevelUp`，同事务调用 `LevelUp(To - From)`。
- **显式刷新**：调用 `Refresh()` 或 `RefreshGear()` 重算三层并持久化基础层变化。

数据定义在 `db/def/attribute.go`（`AttributeValues{Values}`，值为 0 的属性不存）：

| 字段 | 内容 | store 键 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `PlayerDao.AttributeBase` | 基础层 | `attribute_base` | 是 | 是，仅本人可见 |
| `PlayerDao.AttributeGear` | 装备层 | `attribute_gear` | 否，加载重建 | 否 |
| `PlayerDao.AttributeFinal` | 最终层 | `attribute_final` | 否，加载重建 | 是；装了 scene 后附近玩家可见 |

## 错误码与日志

定义在 `internal/errors/attribute.go`：

| 码 | 含义 |
| --- | --- |
| `attribute_overflow` | 属性为负或超过单项上限 `math.MaxInt64/4`（或合并结果溢出） |

拒绝溢出时，组件会以 Warn 级别记录 `attribute: overflow rejected`（带 `entity_id`、`entity_kind`、`code`）。

## 和其他模块配合

- [equipment](../equipment/README.md)（`attribute/with/equipment`）：注册 `OnAttributeGear("equipment", …)` 汇总已穿装备属性，并监听 `event.EquipmentChanged` 在穿卸同事务中调用 `RefreshGear()`。规则已移除的装备不再提供属性；若已穿装备等级非法，返回 `equipment_level_invalid`。
- [enter](../enter/README.md)（`attribute/with/enter`）：以 `priority=10` 监听 `event.EnterFirst`，在首次建档事务中调用 `Refresh()` 建立初始基础层与最终层。
- [scene](../scene/README.md)：将 `AttributeFinal` 公开给附近玩家。
- [combat](../combat/README.md)：依赖本模块，开战时通过 `Final()` 读取最大生命与攻击。

## 测试

```sh
roost module verify attribute
```

自带用例使用真实 Nest 引擎、生成代码和内存提交器，不经过真实数据库与 TCP 同步链路。

## 限制

- 默认只有 `HP`、`Attack`、`Power` 三项属性，不含 buff、临时加成层、百分比修饰、随机词条或战斗中当前血量（当前血量在 combat 模块）。
- `HP`、`Attack` 不能为负且单项上限为 `math.MaxInt64/4`，越界会回滚整笔事务。
- 修改成长数值或装备配置热更后，在线玩家属性不会自动刷新，需在事务内显式调用 `Refresh()`（玩家重新加载时会按新规则重建非持久层）；已有基础记录的玩家不受修改 `ForLevel` 影响。
- `AttributeGet` 只读已派生好的最终层，不会触发重算。
- 安装文件固定面向名为 `Player` 的实体；`AttributeGet`、`OnAttributeGear`、升级监听与各联动都只绑定 Player，挂到其他实体时需自行接入等级与来源。
- 组件方法仅在持有宿主实体的进程内有效且只改本实体 DAO；跨实体属性影响（如公会科技）需用多实体 handler、Remote 实体或 Saga 协调。
- 真实客户端经自身视图接收属性前，需配置鉴权并执行 `roost config enable player-tcp`。
