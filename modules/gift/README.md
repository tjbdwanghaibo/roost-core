# gift

让玩家把背包里的道具送给另一名玩家。道具从发送者的背包扣掉，作为邮件附件投进收件人的邮箱，投不出去就退回发送者。发送者和收件人可以在不同的服。

扣物和发邮件是两次独立的提交，所以一笔赠礼是一笔 **Saga**（`gift_item`）：先扣物，再投递，投递被拒绝就退款。

```sh
roost module add gift
```

依赖 bag、mailbox、rehome，安装时会一起装上。没有别的模块依赖它。

安装器会声明 Saga `gift_item`、它的步骤路由和 Player 上的步骤回执字段，不需要再手动 `roost add saga`。业务服务要有 nest、saga、mongo、dataengine 四个 Mod。托管服务 mail 和 account 在工程里没有时，安装器会声明并接上。

想先看安装会改什么，运行 `roost module plan gift`。

## 用法

### 发起赠礼

客户端发 `SendGift{ToPlayerID, ItemID, Count}`。发送者是谁取自登录会话，请求里不带发送者。

服务端在发送者的 Player 锁内检查背包够不够，然后把 Saga 的启动意图和这次事务一起提交。应答里的 `SagaID` 是这笔赠礼的业务键。`Code` 为 0 只表示赠礼已经发起，还没有送达。

同一帧重发不会送第二次。业务键由发送者、完整的会话 ID 和帧序号算出，重发的帧拿到的是同一个 `SagaID`。重连之后会话变了，同样的帧序号算一笔新赠礼。

### 查结果

客户端拿 `SagaID` 发 `GiftStatus` 轮询，直到 `Status` 是终态。只有发送者本人查得到。

| `Status` | 含义 | 客户端该做什么 |
| --- | --- | --- |
| `unknown` | 记录还没建立、已经过期，或者这笔赠礼不是你的 | 刚发完就继续轮询 |
| `pending`、`waiting`、`compensating` | 还在进行 | 继续轮询 |
| `completed` | 邮件已经投进收件人的邮箱 | 结束 |
| `compensated` | 没送成，扣掉的道具已经退回发送者。通常是投递被拒绝 | 结束，`LastError` 是原因 |
| `failed` | 没送成，什么都没扣。通常是扣物时背包已经不够 | 结束，`LastError` 是原因 |
| `manual_required` | 退款没有成功，等运维处理 | 结束，不要自动重发 |

### 领取

收件人收到一封带道具附件的邮件，用 mailbox 的 `MailboxClaim` 领取，道具进背包。邮件 7 天后过期。

### 改规则

这些都在 `game/modules/gift/gift.go` 里，文件归工程所有，可以直接改。

| 名字 | 缺省 | 作用 |
| --- | --- | --- |
| `gift.Deadline` | 2 分钟 | 整笔赠礼的截止时间。过了它，协调器不再发正向步骤，已经扣掉的道具会退回 |
| `gift.MailExpiresIn` | 7 天（单位秒） | 赠礼邮件可以领取多久 |
| `gift.Subject`、`gift.Body` | 返回英文文案的函数 | 邮件的标题和正文 |

## 协议

两条协议都是请求加应答，都只对已登录的玩家开放。协议号由安装器分配。game-demo 为了兼容已有客户端，固定用 `SendGift=10013`、`GiftStatus=10014`。

### SendGift

| 方向 | 字段 | 类型 | 含义 |
| --- | --- | --- | --- |
| 请求 | `ToPlayerID` | int64 | 收件人的玩家号 |
| 请求 | `ItemID` | int64 | 道具号 |
| 请求 | `Count` | int32 | 数量，必须是正数 |
| 应答 | `Code` | int32 | 0 表示已发起 |
| 应答 | `Reason` | string | 拒绝原因 |
| 应答 | `SagaID` | string | 这笔赠礼的业务键，查结果时带上 |

### GiftStatus

| 方向 | 字段 | 类型 | 含义 |
| --- | --- | --- | --- |
| 请求 | `SagaID` | string | `SendGift` 返回的业务键 |
| 应答 | `Code` | int32 | 0 表示读到了。读协调器出错时是错误码 |
| 应答 | `Reason` | string | 出错原因 |
| 应答 | `Status` | string | 见上面“查结果”的表 |
| 应答 | `Step` | int32 | 协调器当前所在步骤的序号，从 0 数：`debit` 是 0，`deliver` 是 1 |
| 应答 | `LastError` | string | 最近一次步骤被拒绝的原因 |

## 错误码

模块没有自己的错误码。`SendGift` 的拒绝用的是 bag 和 rehome 的码：

| 码 | 来自 | 什么时候返回 |
| --- | --- | --- |
| `bag_count_invalid` | bag | `Count` 不是正数 |
| `bag_short` | bag | 发起时背包里的数量不够 |
| `rehome_moving` | rehome | 发送者正在换服 |
| `rehome_elsewhere` | rehome | 会话里的 `server_id` 不是本服，或者发送者现在绑定在别的服 |

投递阶段的拒绝不走错误码，写在 `GiftStatus` 的 `LastError` 里。收件人没有 Player 档时，原因是 `recipient has never entered the game`。

## 一笔赠礼的步骤

| 步骤 | 类型 | 在哪里执行 | 做什么 |
| --- | --- | --- | --- |
| 发起 | Nest 事务 `handlerStartGift`，`durability=strict` | 发送者会话所在的服 | 锁内检查背包，提交 Saga 启动意图。不改 Player |
| `debit` | 原生 Nest 步骤 `handlerGiftDebit`，`durability=pipelined` | 只投给发送者绑定的服 | 从背包扣掉道具 |
| `deliver` | Mongo 步骤 | 业务服务的任意一个副本 | 按收件人当前绑定的服查他的 Player 档，再发一封带道具附件的邮件 |
| `debit` 的补偿 | 原生 Nest 步骤 `handlerGiftRefund`，`durability=pipelined` | 只投给发送者绑定的服 | 把道具放回背包 |
| `deliver` 的补偿 | Mongo 步骤 | 业务服务的任意一个副本 | 什么都不做，邮件不回收 |

扣物和退款各自最多生效一次。背包变更、操作回执和完成结果在同一笔事务里提交，回执存在 `PlayerDao.SagaReceipts`。命令重投或者步骤重试时，框架找到回执就直接回放结果。

投递不在 Nest 事务里，靠邮件服务去重。邮件的 `RequestID` 是 `gift:` 加这一步的幂等键，所以一步只会发出一封邮件。

投递只读收件人的 Player 档是否存在，不会在本服创建或加载收件人。

步骤的结果分两种：

- 业务拒绝：发送者背包不够、收件人没进过游戏、收件人邮箱已满、附件发不出去。步骤以不可重试的失败结束，协调器开始补偿。
- 基础设施错误：Mongo、消息总线或 Nest 暂时不可用。步骤会重试，不算拒绝，不触发退款。

原生步骤、Mongo 步骤和按 sid 路由的契约见 [Saga 文档](../../docs/framework/SAGA.md)。

## 发送者换服时的处理

扣物和退款改的是发送者的 Player，只有他当前绑定的那个服可以执行。模块在三个地方核对归属：发起之前，执行扣物之前，执行退款之前。

发起时由 `gift.SenderSID` 核对。会话里的 `server_id` 和发送者当前的绑定都必须是本服，否则返回上面的 `rehome_moving` 或 `rehome_elsewhere`。`server_id` 由登录认证器写进会话，装了 [login](../login/README.md) 就有。

扣物和退款执行前，由步骤的准入函数 `giftruntime.Admit` 核对：

| 发送者现在的情况 | 这条步骤命令怎么办 |
| --- | --- |
| 绑定在本服 | 执行 |
| 绑定在别的服，比如发起之后换了服 | 退回协调器，改投到他现在绑定的服 |
| 正在换服 | 退回协调器，不执行，不消耗重试次数。换服结束后再投 |
| 绑定在本服，但本地副本正在卸载 | 返回错误，稍后重投到本服 |
| 查不到绑定 | 返回错误，稍后重投 |
| 赠礼数据里没有发送者的 sid | 拒收，不再重试。扣物会让赠礼失败，退款会进 `manual_required`。正常发起的赠礼都带 sid |

收件人换服不影响投递。投递每次都按收件人当前的绑定去找他的档。

## 配置退款的重试预算

退款只投给发送者绑定的那个服。那个服的进程重启期间没有人取命令，每一次尝试都会等到超时。重试次数用完，这笔赠礼就进 `manual_required`，要人工处理。所以 `debit` 这一步的重试预算要盖住一次崩溃重启的时间。

在业务服务的配置里写：

```yaml
saga:
  steps:
    gift_item:
      debit:
        max_attempts: 15
```

| 配置键 | 作用 |
| --- | --- |
| `saga.steps.gift_item.debit.max_attempts` | `debit` 这一步的尝试次数。正向扣物和退款共用同一个预算 |

15 是 game-demo 的取值，它的开发配置、生产示例和部署配置都用这个数。单次超时 5s，退避 100ms 到 5s，15 次能覆盖约 95s 的重启窗口。95s 的算法是 `singleton.startup_wait` 的 35s，加 `singleton.ttl` 的 15s，再留 45s 给进程拉起和初始化。你的重启窗口不一样时，按同样的方法算自己的次数。

安装器不写这个键，也不会覆盖工程里已有的预算。`roost module plan gift` 和 `roost module add gift` 的输出里都有一条 `todo:` 提醒你配它。没配时，这一步用 Saga 定义和 `saga.step_defaults` 里的值，框架缺省只有 5 次。

预算是共用的，所以正向扣物的尝试次数也跟着变多。这没有副作用：同一笔扣物最多生效一次，一直失败时什么都没扣，只是更晚才判赠礼失败。

## 启动步骤消费者

普通工程不用做任何事。模块清单登记了 `game/modules/gift/runtime` 的 `Start`，业务服务启动时会调它，停机时排空消费者。`Start` 用 `rehome.Binding` 查玩家当前的绑定。

工程自己维护玩家驻留表时，改用 `StartSteps`，把驻留表交给它。game-demo 就是这样接的，它的驻留表是 `PlayerOwners`。

```go
steps, err := giftruntime.StartSteps(ctx, registry, owners)
```

- `owners` 实现 `gift.Ownership`，只有一个方法 `AdmitBound(ctx, playerID) (gift.Admission, error)`。
- 等宿主的写闸门就绪之后再调，只调一次。
- 停机时调 `steps.Drain(ctx)`。它返回错误时再调 `steps.Stop()`。

`Start` 和 `StartSteps` 启动的是同一组消费者，一个进程里只用其中一个。

`gift.Admission` 的字段：

| 字段 | 含义 |
| --- | --- |
| `Local` | 玩家绑定在本服。同时返回了错误，表示本地副本正在卸载 |
| `Moving` | 玩家正在换服 |
| `SID` | 玩家当前绑定的 sid |

## 数据

| 位置 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.SagaReceipts` | 原生步骤的操作回执。Player 上所有 Saga 的原生步骤共用这一个字段 | 是 | 否 |
| Saga 记录的 `Data`，即 `gift.State{From, FromSID, To, ItemID, Count}` 的 JSON | 一笔赠礼的内容，发起时写一次 | 由 Saga 协调器保存 | 否 |

模块不给 Player 加别的字段。

## 文件

| 文件 | 内容 |
| --- | --- |
| `protocol/def/send_gift.go`、`protocol/def/gift_status.go` | 两条协议的定义 |
| `game/controllers/gift.go` | 端点 `HandleSendGift`、`HandleGiftStatus` |
| `game/handler/start_gift.go` | 发起事务 `handlerStartGift` |
| `game/handler/gift_debit.go`、`game/handler/gift_refund.go` | 扣物和退款的 handler |
| `game/modules/gift/gift.go` | `State`、`SagaID`、截止时间、邮件有效期和文案 |
| `game/modules/gift/ownership.go` | `Ownership`、`Admission`、`SenderSID` |
| `game/modules/gift/runtime/gift_saga.go` | `Start`、`StartSteps`、`Admit` 和四个步骤消费者 |
| `saga/gift_item/` | 安装器声明的 Saga 定义 |

## 限制

- `SendGift` 成功只表示已经发起。要知道送没送到，客户端得用 `GiftStatus` 轮询到终态。
- 发起时的背包检查不预留道具。扣物执行前道具被花掉了，赠礼以 `failed` 结束，什么都不扣。
- `unknown` 分不出三种情况：启动意图还没到协调器，记录过了保留期，或者赠礼不是你的。刚发完的第一次轮询通常就是 `unknown`，接着查就行。终态记录缺省保留 1 小时，由 `saga.terminal_retention` 控制。
- 轮询超时不等于赠礼失败。很多玩家同时送礼时，一笔赠礼可能要等几秒才到终态。客户端不要因为没等到结果就重发，重发是一笔新赠礼。
- 收件人必须进过游戏。没有 Player 档的收件人会被拒绝，道具退回发送者。
- 邮件送达后不回收。收件人过期没领，道具也不会退回发送者。
- 退款可能失败并停在 `manual_required`：重试次数用完，或者退款时发送者的背包放不下这些道具。框架不会自动再发一份，你也不要据此自动补发。由运维查看 Saga 记录，排除原因后用 Saga 引擎的 `Resume` 让退款继续。
- 赠礼依赖带 `server_id` 的登录会话、account 的角色绑定，以及每个服自己的 Player 库。**不要另开让客户端指定发送者或路由的入口**。发送者和执行扣物的服只能来自认证会话和当前绑定。
- 整笔赠礼有 2 分钟的截止时间。到时还没投递成功，协调器不再发正向步骤，已经扣掉的道具走退款。
- 模块没有吞吐数据，也没有容量保证。自带的用例也没有覆盖真实集群里的宕机恢复。上线前按自己的规模压测和演练。

## 测试

```sh
roost module verify gift
```

模块自带的用例覆盖业务键的生成与重放、发送者的归属检查、收件人存在与不存在，以及按收件人绑定的服查档。Mongo 用的是内存替身。
