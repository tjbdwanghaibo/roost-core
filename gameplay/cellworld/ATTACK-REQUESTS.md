# 分区攻击的请求号

分区场景里，攻击应答可能因为超时或断线丢掉，客户端不知道这一下打没打出去。`AttackTargetRequest.RequestID`（protobuf 字段 2）给玩家的每一次主动攻击编一个号：用同一个号、同一个目标重发，Base 返回第一次的**准入回执**，不会再打一下。

客户端要做断线重试，或者服务端要接带号攻击时，读这一篇。分区场景本身见 [CellWorld](README.md)。

## 最短用法

客户端：

1. 每次新的攻击取下一个正整数作请求号，从 1 开始。
2. 发送前把请求号和目标存下来。
3. 超时、应答丢失或结果不明时，用原来的号和原来的目标重发。

服务端在已认证连接的攻击入口里调用：

```go
hit, err := node.AttackSession(ctx, playerEntityID, session, target, damage, request.RequestID)
```

`hit` 是这次攻击的 `HitID`。重发时拿到的是同一个 `HitID`。

## 在客户端分配请求号

请求号标识玩家的一次主动操作。它和连接、包序号、目标、伤害推送、服务端的 `HitID` 都没有关系。

- 同一个玩家的所有重连会话共用一个正 `int64` 号段，不同玩家互不影响。
- 连接序号重连后可以从头开始，请求号要接着往上取。
- 同一账号在多台设备上登录时，设备之间要协调分配，不能各自从 1 开始。
- 重试只能用原号和原目标。不要自动换一个新号，也不要改成不带号。

## Base 怎么处理一个请求

| 请求 | Base 的行为 |
| --- | --- |
| 不带号，或号为 0 | 每次调用都是一次新的攻击 |
| 新的正号，玩家在场并且已知所在 Cell | 在这个玩家的 strict 事务里登记号、目标和完整的 `HitID`。事务提交成功才发出这次攻击 |
| 新的正号，玩家不在场或所在 Cell 未知 | `ErrNotInWorld`，不登记，不出手 |
| 窗口内，同号同目标 | 返回原来的 `HitID`。不重发攻击，不重算伤害，不重推结果 |
| 窗口内，同号不同目标 | `attack_request_conflict`（100904）。原回执不变，不出手 |
| 号已过期 | `attack_request_expired`（100903）。不会当成新攻击执行 |
| 负号 | `attack_request_invalid`（100902）。不出手 |

Base 先查回执，再看玩家当前的场景路由。所以重登之后不用等到 Cell 的归属通知，就能取回旧回执。服务端的伤害配置或玩家面板在两次请求之间变了，重发拿到的仍是原回执。

只有带号的攻击走 strict 提交。不带号的攻击和移动不等落盘。

## 请求号的有效窗口

每个玩家保留最近 64 个号的回执（`AttackRequestWindow`），外加一个只增不减的高水位 H。H 是这个玩家已登记的最大正号。

- `id <= H-64` 的号先被判为过期。
- `id > H-64` 的号再去查 `id % 64` 这个槽里记的完整号。
- 窗口内还没用过的号可以乱序到达。跳号会把窗口相应往前推。
- 只有新号准入成功才会替换槽、推进 H。移动、不带号的攻击和重登都不碰这份记录。

例如 H=65 时，1 号永久过期，2 号仍然能取回。

窗口按号的个数算，和时间无关。离场再入场、Base 重启恢复之后，高水位都不会回退。

## 读攻击应答

`AttackTargetResponse.Code == 0` 表示 Base 接受过这次操作。`Seq` 和 `AttackID` 用来对上之后异步到达的 `AttackResultPush`。

攻击有没有生效，只看 Cell 给出的结论，也就是 `AttackResultPush` 里的 `applied` 或 `rejected`。结论是 `unknown`，或者一直没收到推送时，客户端把结果当作未知。

## 在服务端接入

`Node` 上有四个攻击入口：

| 入口 | 什么时候用 |
| --- | --- |
| `Attack(ctx, playerEntity, target, amount)` | 没有会话、不带号的调用方。等同于请求号为 0 |
| `AttackWithRequest(ctx, playerEntity, target, amount, requestID)` | 没有会话、带号的调用方 |
| `AttackSession(ctx, base, session, target, damage, requestID)` | 来自已认证物理连接的攻击 |
| `AttackReceiptSession(ctx, base, session, target, requestID)` | 连接还不能出手，只想取回旧回执 |

四个入口都返回 `(HitID, error)`。

### 校验连接身份

`AttackSession` 的 `session` 是一个 `BaseSession`，要从本机已认证的连接上取，不能用客户端自己报上来的值。

Base 在玩家事务里先确认三件事，再查请求号或出手，做法和 `MoveSession` 一样：

- 这个身份仍是玩家当前绑定的会话。
- 会话没有被标记离线。
- `SessionActive` 确认这条连接属于该玩家并且还活着。

任何一条不满足就返回 `ErrStaleSession`。被新连接接替的旧连接即使知道原来的号，也查不了回执、占不了号、发不了不带号的攻击。

### 冷恢复后取回回执

Base 冷恢复之后，玩家可能既没入场，也没有任何会话绑定记录，但回执已经从 WAL 里恢复出来了。这时属于该玩家的活连接可以通过 `AttackSession` 只读地查带号回执：

- 同号同目标：返回原来的 `HitID`。
- 同号不同目标、号已过期：照常报错。
- 新号、不带号：`ErrNotInWorld`。
- 负号：`ErrAttackRequestInvalid`。

这几种情况都不占号，不出手。玩家正常离场后会话记录还在，不属于这种情况，照常返回 `ErrStaleSession`。

### 只取回执，不出手

`AttackReceiptSession` 做和 `AttackSession` 相同的会话检查和请求号检查，但只查旧回执：

| 情况 | 结果 |
| --- | --- |
| 命中旧回执 | 返回原来的 `HitID` |
| 同号不同目标、号已过期 | 照常报错 |
| 没有命中，玩家在场 | `ErrStaleSession` |
| 没有命中，玩家未进场 | `ErrNotInWorld` |
| 请求号为 0 或负数 | `ErrStaleSession` |

它不出手，也不占号。连接还不是写入方时用它，比如 game-demo 里入场已经提交但视野还没装好，或者冷恢复后还没入场。这样重试仍然能取回原回执，又不会因此打出新的一击。

### 给玩家加上持久账本

带号请求要求玩家实体实现可选接口 `AttackRequestPlayer`：

```go
type AttackRequestPlayer interface {
	CellAttackSlot(slot int64) (high int64, receipt AttackReceipt)
	SetCellAttackSlot(slot, high int64, receipt AttackReceipt)
}
```

高水位和槽要写进这个玩家的持久私有 DAO 字段，并且在玩家的 Nest 锁内读写。没写过的槽读出来是零值回执。事务回滚时，槽、高水位和显示序号一起还原，攻击也不会发出去。

生成的工程把账本放在 `PlayerDao.CellworldBase`（`nosync`）里，读写用 `cellworldhost.ReadAttackSlot` 和 `cellworldhost.WriteAttackSlot`。装配见 [modules/cellworld](../../modules/cellworld/README.md)，完整接线见 [game-demo](../../demo/README.md)。

已有的 `Node.Attack` 调用方和只实现了 `BasePlayer` 的玩家实体不用改。

## 错误

| cellworld 错误 | 含义 | game-demo 返回给客户端的码 |
| --- | --- | --- |
| `ErrAttackRequestInvalid` | 请求号是负数 | `attack_request_invalid`（100902） |
| `ErrAttackRequestExpired` | 请求号已过期，原攻击的结果未知 | `attack_request_expired`（100903） |
| `ErrAttackRequestConflict` | 同一个号换了目标 | `attack_request_conflict`（100904） |
| `ErrStaleSession` | 这条连接不是玩家当前的会话 | `partition_stale_session`（100905） |
| `ErrNotInWorld` | 玩家没进分区场景，或所在 Cell 未知 | `partition_not_entered`（100045） |
| `ErrAttackLedgerMissing` | 玩家实体没有实现 `AttackRequestPlayer` | 没有专门的码 |

## 限制

- 应答成功只说明 Base 接受了操作，不说明攻击送达或造成伤害。结果以 `AttackResultPush` 为准。这里不提供可靠的最终送达、结论重播或无限期查询。
- 事务提交后，发往 Cell 的攻击消息可能丢失，进程也可能在 WAL 落盘之后、发出之前退出。重发只能取回回执，不会补发这次攻击。
- 只有最近 64 个号能重放。过期的号返回 `attack_request_expired`，这个错误说明不了原攻击命中还是没命中，客户端不要据此自动换号重打。
- 不带号或号为 0 的请求每次都是新攻击，补发会多打一下。需要重试就带号。
- 请求号用完后不能回绕。
- 同一账号的多台设备共用一个号段，框架不替它们分配。设备之间要自己协调。
- 客户端没有持久保存自己的分配状态时，不要猜原来的操作号。
- 改窗口宽度或取模规则需要迁移已有玩家数据，不能在有存量的情况下直接改 `AttackRequestWindow`。
- 手工接入的玩家实体没有实现 `AttackRequestPlayer` 时，带号请求返回 `ErrAttackLedgerMissing`。框架不会退回到内存去重，也不会改成不带号的攻击。
- 框架查不出账本是不是持久的。手工接入时把高水位和槽放在内存里，重启后旧号会被当成新号再打一次。账本一定要写进持久 DAO 字段。
- 没有升级的服务端可能忽略未知的 protobuf 字段，把每次重发都当成新攻击。先升级完服务端，再让客户端带号重试。

## 测试

```sh
GOWORK=off go test -count=1 ./gameplay/cellworld -run 'TestNumberedAttack|TestAttackSession'
```
