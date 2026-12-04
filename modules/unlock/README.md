# unlock

记录玩家“某个功能首次在何时解锁”，并在玩法入口按当前配置开关决定是否放行。它只做权威认证记录与准入检查，不自动接管任何玩法，由具体玩法在自己的 handler 中调用。

```sh
roost module add unlock
```

无模块依赖，业务服务需要 `nest` Mod 及 `entity`、`dao`、`config`、`errcode` 特性。需要按玩家当前等级解锁时，安装 profile 联动（连带安装 profile 及其依赖 enter）：

```sh
roost module add unlock profile
```

## 配置功能表

功能定义在 `configs/table/unlock.csv`（schema：`configs/schema/unlock.go`），改完后运行 `roost generate`。支持热载，每条 Nest 消息使用其开始时固定的配置快照。

```csv
id,enabled,source,fact,min_level
1,true,fact,tutorial.completed,0
```

| 列 | 含义 | 约束 |
| --- | --- | --- |
| `id` | 功能 ID（长期身份，发布后勿复用） | 必填，唯一，1 到 4096 |
| `enabled` | 本服当前是否放行；为 `false` 时 `Require` 返回 `unlock_disabled` | bool |
| `source` | 认证来源：仅支持 `fact` 与 `profile.level` | 必填 |
| `fact` | `source=fact` 时的事实来源名（无首尾空白）；`profile.level` 行留空 | string |
| `min_level` | `source=profile.level` 时的等级门槛（须大于 0）；`fact` 行填 0 | int32，最小 0 |

配置列不合法（来源未知、必填缺失、互斥列多填，或 `profile.level` 行未装 profile 联动）时，整行视为不可用，`Require`、`GrantFact` 和 `CertifyCurrent` 均返回 `unlock_unknown`。

## 用法

解锁组件挂在 Player 上（`unlock.CompTypeUnlock`，接口在 `game/view/component_unlock.go`）。所有方法都应在锁住该 Player 的可回滚 Nest 事务（如 `//roost:nest rollback=undo`）中通过 `Unlock()` 调用：

| 方法 | 作用 |
| --- | --- |
| `GrantFact(featureID int64, fact string, occurredAt int64) (bool, error)` | 按已验证的服务端事实写入首次记录，返回是否为本次新建 |
| `CertifyCurrent(featureID int64) (bool, error)` | 按当前玩家权威状态认证（仅支持 `profile.level`，需装 profile 联动） |
| `Require(featureID int64) error` | 只读准入检查 |
| `Record(featureID int64) (view.UnlockRecord, bool)` | 读取历史记录副本，不看当前配置开关 |

### 授予事实解锁

调用方先从服务端权威状态确认事实成立，再传入事实名和原始发生时间（Unix 毫秒，切勿用收到请求或重试时间代替）：

```go
first, err := p.Unlock().GrantFact(1, "tutorial.completed", completedAtUnixMilli)
if err != nil {
	return err // 原样返回，让 Nest 回滚整笔事务
}
_ = first // true 表示本事务首次写入（尚未提交）
```

- 首次写入记录两个时间：`OccurredAt`（原始发生时间，0 表示未知）与 `RecordedAt`（首次建档事务的业务时间 `fctx.NowMilli()`）。
- 对已解锁的功能重复授予返回 `false, nil`，不覆盖时间，也不重复发事件。
- `enabled=false` 只暂停放行，不妨碍记录已发生的权威事实。
- 事实名不匹配、非 `fact` 来源、`occurredAt <= 0` 或晚于当前时间均返回 `unlock_proof`。

### 按当前等级认证

安装了 profile 联动后，可在表中配置 `profile.level` 行（如 `2,true,profile.level,,5`），并在 Player 事务里显式调用：

```go
first, err := p.Unlock().CertifyCurrent(2)
```

组件直接读取本玩家的 `Profile().Level()`，不接收外部传入的等级。因只能证明此刻已达标而无法证明何时首次达标，此类记录的 `OccurredAt` 为 0、`RecordedAt` 为本次认证时间。等级不足或来源不是 `profile.level` 时返回 `unlock_proof`。

### 在玩法入口做准入检查

在受限玩法写业务状态之前、同一笔事务内调用 `Require`：

```go
if err := p.Unlock().Require(id); err != nil {
	return err
}
```

- `unlock_unknown`：ID 越界、无配置行或配置行不可用。
- `unlock_disabled`：当前配置 `enabled` 为 `false`。
- `unlock_locked`：玩家无有效认证记录（含 `fact` 行记录的 `OccurredAt` 为 0 的情形）。
- `nil`：放行。

`Record(id)` 仅用于读取历史记录副本（配置下架或暂停后仍可读到），不可用来替代 `Require` 判断当前准入。

### 监听首次解锁事件

首次写入记录时，组件在同一笔事务内同步发布 `event.FeatureUnlocked{FeatureID, RecordedAt, OccurredAt}`（`game/event/unlock.go`）：

```go
//roost:listen
func (c *Component) OnFeatureUnlocked(ev event.FeatureUnlocked) error {
	// 与写记录同事务同步执行，仅改同一个 Player
	return nil
}
```

监听返回错误、外层业务失败或提交被拒时，解锁记录与监听写入一并回滚。

## 数据与错误码

数据定义在 `db/def/unlock.go`：

| 字段 | 内容 | store 键 | 落库 | 下发给客户端 |
| --- | --- | --- | --- | --- |
| `PlayerDao.Unlock`（`UnlockState{Records}`） | 功能 ID → `UnlockStamp{RecordedAt, OccurredAt}` | `unlock` | 是 | 否 |

错误码定义在 `internal/errors/unlock.go`：

| 码 | 含义 |
| --- | --- |
| `unlock_unknown` | 功能 ID 未知、已下架、来源不支持或配置缺项 |
| `unlock_disabled` | 功能当前处于暂停状态 |
| `unlock_locked` | 玩家无有效认证记录 |
| `unlock_proof` | 认证条件不成立（事实名不符、时间无效或在未来、等级不足或来源与调用方法不匹配） |

## 和其他模块配合

- [profile](../profile/README.md)（`unlock/with/profile`）：提供当前玩家权威等级供 `CertifyCurrent` 读取；不监听升级事件，也不自动追溯历史。

## 测试

```sh
roost module verify unlock
go test -race ./game/handler -run '^(TestUnlock|TestWithUnlockProfile)'
```

自带用例使用内存提交器，不经过真实 MongoDB、跨进程调用与物理落盘。

## 限制

- 无客户端自解锁协议、通用远程授权 handler 或跨服权限中心；服务端入口须自行校验权威事实，切勿直接透传客户端参数给 `GrantFact`。
- 所有方法需在持有该 Player 锁的可回滚事务内调用且错误原样交还 Nest；`Require` 不得跨请求缓存结果。
- 仅记录“曾经认证过”，不提供撤销、过期、实时动态进出、跨服可见或全服统一开关；停开、删行或恢复配置均不改写玩家历史记录。
- `enabled` 仅看本服配置表，热载按 Nest 消息逐条生效，不做集群级原子切换。
- 功能 ID 上限 4096（每玩家最多 4096 条记录），发布后不要复用 ID 或变更来源类型（例如把 `profile.level` 行改为 `fact` 行会导致 `OccurredAt == 0` 的旧记录被 `Require` 判为未解锁）。
- 等级解锁不自动监听升级、不回填历史也不批量扫描老玩家，须由业务适时调用 `CertifyCurrent`。
- `FeatureUnlocked` 是事务内同步事件而非提交后通知，不要在监听中做推送、跨服调用或外部发奖；对外投递请自行设计持久 effect 与去重。
