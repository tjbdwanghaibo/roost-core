# unlock

给玩家记“某个功能第一次解锁于何时”，并在玩法入口按当前配置决定放不放行。它回答两个问题：这个玩家有没有这个功能的认证记录，以及按这次请求看到的配置，这条记录现在能不能放行。

```sh
roost module add unlock
```

没有模块依赖，业务服务要有 `nest` Mod。没有别的模块依赖它。它不会自动接管任何玩法，要拦哪个功能由你在那个玩法的 handler 里调用。不安装就没有这些字段、事件和检查。

想按玩家当前等级解锁，装上 profile 联动：

```sh
roost module add unlock profile
```

profile 依赖 enter，会一起装上。

## 用法

解锁记录是挂在 Player 上的一个组件。在锁住该 Player 的**可回滚** Nest 事务里（例如 `//roost:nest rollback=undo`），通过 `Unlock()` 拿到它：

| 方法 | 作用 |
| --- | --- |
| `GrantFact(featureID int64, fact string, occurredAt int64) (bool, error)` | 按一个已经验证过的服务端事实写首次记录。返回是否本次新建 |
| `CertifyCurrent(featureID int64) (bool, error)` | 按玩家当前状态认证。只支持 `profile.level` 行，要装 profile 联动 |
| `Require(featureID int64) error` | 只读检查：现在能不能进这个功能 |
| `Record(featureID int64) (view.UnlockRecord, bool)` | 读历史记录的副本，不看当前配置 |

### 声明功能

功能写在 `configs/table/unlock.csv`，每行一个功能：

```csv
id,enabled,source,fact,min_level
1,true,fact,tutorial.completed,0
```

| 列 | 含义 |
| --- | --- |
| `id` | 功能 ID，1 到 4096，必填且唯一。这是长期身份，发布后不复用 |
| `enabled` | 本服当前是否放行。不为真时 `Require` 返回 `unlock_disabled` |
| `source` | 认证来源，必填。只认 `fact` 和 `profile.level` |
| `fact` | `source=fact` 时必填，是事实来源名，首尾不能有空白。`profile.level` 行留空 |
| `min_level` | `source=profile.level` 时必填，要大于 0。`fact` 行填 0 |

样例行只声明这个功能接受哪种事实，不会自动给任何玩家解锁。

`source` 不认识、该填的没填、不该填的填了，这一行就当作不可用，`Require`、`GrantFact` 和 `CertifyCurrent` 都返回 `unlock_unknown`。

改完 CSV 后照常生成和部署表数据。热载后，每条 Nest 消息用它开始时固定下来的配置快照。

### 记录一个已经发生的事实

调用方先从服务端的权威记录确认事实真的发生了，再把事实名和原始发生时间交给 `GrantFact`：

```go
// 教程结算方已经从服务端权威记录确认“该玩家完成了教程”，并拿到原始完成时间。
first, err := p.Unlock().GrantFact(1, "tutorial.completed", completedAtUnixMilli)
if err != nil {
	return err // 必须原样返回给 Nest，让整笔事务回滚
}
_ = first // true 只表示本事务里第一次写入，事务还没有提交
```

`occurredAt` 是事实来源给出的原始 Unix 毫秒时间。用收到请求或重试的时间来代替会把记录写错。模块不会按重放顺序去猜最早时间。

第一次成功时，记录里存两个时间：

| 字段 | 含义 |
| --- | --- |
| `OccurredAt` | 事实来源证明的原始发生时间，Unix 毫秒。0 表示不知道 |
| `RecordedAt` | 第一次建立记录的那笔事务的业务时间，Unix 毫秒 |

同一个功能再授予一次，返回 `false, nil`。时间不会被覆盖，事件也不会再发。

以下情况返回 `unlock_proof`，不写记录：事实名和配置不一致，这一行不是 `fact` 来源，`occurredAt` 小于等于 0 或晚于当前时间。

`enabled` 只管放行，不管记录。功能暂停期间，照样可以记录已经发生的可信事实。

### 在玩法入口检查

真正受限的玩法，在自己的 handler 里、写任何业务状态之前调用 `Require`，并且和业务修改放在同一笔事务里：

```go
if err := p.Unlock().Require(id); err != nil {
	return err
}
```

| 结果 | 情况 |
| --- | --- |
| `unlock_unknown` | ID 不在 1 到 4096，配置里没有这一行，或者这一行不可用（来源不认识、列填得不对、等级行没装 profile 联动） |
| `unlock_disabled` | 这一行的 `enabled` 不为真 |
| `unlock_locked` | 没有有效的认证记录 |
| `nil` | 放行 |

`Require` 是只读的，不会顺手建档，也不看客户端缓存。不要在一个请求里检查、到另一个请求里再相信这个结果。

### 读历史记录

`Record(id)` 返回记录的副本和是否存在。它只读历史，不看当前配置。功能被暂停或下架了，原来的记录照样读得到，所以它的结果不能当作“现在能不能进”。要判断准入，用 `Require`。

### 按当前等级解锁

装了 profile 联动后，可以在配置里加一行等级门槛：

```csv
2,true,profile.level,,5
```

业务在锁住 Player 的事务里显式调用：

```go
first, err := p.Unlock().CertifyCurrent(2)
```

组件从这个玩家自己的 profile 组件读权威等级，不接受外部传入的等级。等级不够，或者这一行是 `fact` 来源，返回 `unlock_proof`。没装 profile 联动，或者这一行没填 `min_level`，返回 `unlock_unknown`。

今天才认证到玩家已经 5 级，并不能说明他哪天第一次到 5 级。所以这种记录的 `RecordedAt` 是本次认证的时间，`OccurredAt` 是 0。

### 解锁时顺带做点别的

第一次写记录时，组件在同一个 Player 上发布事件 `event.FeatureUnlocked{FeatureID, RecordedAt, OccurredAt}`。在你自己的组件上写一个监听：

```go
//roost:listen
func (c *Component) OnFeatureUnlocked(ev event.FeatureUnlocked) error {
	// 和写记录在同一笔事务里同步执行，只改同一个实体
	return nil
}
```

监听返回错误、外层业务返回错误或者提交被拒，解锁记录和监听里对这个实体的修改会一起回滚，之后可以重试。

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Unlock`（`UnlockState{Records}`） | 每个功能 ID 一条 `UnlockStamp{RecordedAt, OccurredAt}` | 是 | 否 |

记录是玩家私有的，只存首次认证的事实，不复制当前配置开关。

## 错误码

| 码 | 含义 |
| --- | --- |
| `unlock_unknown` | 功能 ID 未知、已下架、来源不认识，或者缺配置条件 |
| `unlock_disabled` | 功能当前被配置暂停 |
| `unlock_locked` | 玩家没有有效的认证记录 |
| `unlock_proof` | 认证条件不成立：事实名不对、时间无效或在未来、等级不足，或者这一行的来源和调用的方法对不上 |

## 限制

- 没有客户端自己解锁的协议，也没有通用的远程授权 handler 或跨服权限中心。需要时自己写服务端入口，在里面调用 `GrantFact`。
- `GrantFact` 的参数必须来自服务端权威记录。直接透传客户端给的事实名、时间、等级或功能 ID，玩家就能给自己解锁。
- 所有方法只能在锁住该 Player 的可回滚事务里调用，返回的错误要原样交还 Nest，否则回滚不会发生。
- 记录只表示“曾经认证过”，不表示永久可玩。要按当前条件实时进出、撤销、过期、迁移门槛、跨服可见或全服统一开关，需要自己定产品规则和一致性要求，不要覆盖旧记录来模拟。
- 停开功能、删掉配置行、再恢复配置，都不会改玩家记录。要让某个玩家失去资格，只能另外设计。
- `enabled` 只看本服的配置表，热载后按 Nest 消息逐条生效，不做集群范围的同步切换。
- 功能 ID 发布后不要复用，也不要改成另一种门槛。比如把等级行改成 `fact` 行后，按等级认证的旧记录 `OccurredAt` 是 0，`Require` 会把它们当成未解锁。
- 每个玩家最多 4096 条记录，由 ID 范围决定。
- 按等级解锁不会自动监听升级，不会倒推历史，也不会批量扫描老玩家。要给已经达标的玩家解锁，由业务在合适的时机调用 `CertifyCurrent`。
- `FeatureUnlocked` 在事务里同步执行，不是提交后的通知。不要在监听里推送、跨服调用或发外部奖励。需要提交后对外投递时，自己设计持久的 effect 和去重。

## 测试

```sh
roost module verify unlock
go test -race ./game/handler -run '^(TestUnlock|TestWithUnlockProfile)'
```

用例的提交器是内存替身，没有覆盖真实的 MongoDB、跨进程调用和物理落盘。
