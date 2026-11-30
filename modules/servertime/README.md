# servertime

把服务器的业务时间、当前业务日和下一次每日重置的时刻告诉客户端。

签到、每日任务、体力、商店都按业务日惰性清零：跨天之后要等下一次写入才清。客户端显示之前要知道“今天是哪个业务日”。这个模块用服务端判定业务日的同一份日历把答案算好下发，客户端不用自己按时区推算。

```sh
roost module add servertime
```

没有依赖，也没有模块依赖它。工程还没有玩家 TCP 接入时，安装会先执行 `roost add transport tcp`。工程里已经装了 [enter](../enter/README.md) 时，还会得到“玩家每次进入游戏推一次”的联动。

两个术语：

- **业务时间**是真实时间加上部署配置的偏移 `time.logic_offset`。生产环境偏移必须为 0。
- **业务日**是按业务时区和每日重置时刻切出来的一天，写成 YYYYMMDD 的十进制数，例如 `20261110`。各功能存进状态的 `Day` 是同一种写法。

## 客户端怎么用

### 协议

定义在 `protocol/def/servertime_sync.go` 和 `protocol/def/servertime_now.go`。

| 协议 | 类型 | 消息 | 说明 |
| --- | --- | --- | --- |
| `ServertimeSync` | 请求 / 应答 | `ServertimeSyncRequest{ClientTick}`，`ServertimeSyncResponse{Code, Reason, ClientTick, Time}` | 客户端主动问一次。`Time` 是服务器答这条请求那一刻的快照。这条协议没有业务拒绝，`Code` 总是 0 |
| `ServertimeNow` | 推送 | `ServertimeNowPush{…}`，字段见下表 | 服务器主动推一份快照。`ServertimeSync` 应答里的 `Time` 是同一个形状，客户端只处理一种 |

`ClientTick` 是客户端发请求时自己单调时钟的读数。单位和起点由客户端自己定，不需要时填 0。服务器原样带回，不解释，也不参与任何判断。客户端收到应答时用“现在的读数 - `ClientTick`”得到往返时延。

### 快照字段

`ServertimeNowPush` 的字段。时刻都是 Unix 毫秒的绝对时刻。

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `NowUnixMilli` | `int64` | 生成这条消息时的业务时间 |
| `Day` | `int64` | 当前业务日 |
| `DayStartUnixMilli` | `int64` | 当前业务日的起点，也就是最近一次每日重置的时刻。不晚于 `NowUnixMilli` |
| `NextResetUnixMilli` | `int64` | 下一次每日重置的时刻，晚于 `NowUnixMilli`。倒计时等于它减去当前业务时间 |
| `NextDay` | `int64` | 从 `NextResetUnixMilli` 起的那个业务日 |
| `PrevDay` | `int64` | `Day` 的前一个业务日，也就是“昨天”。连续签到这类状态要用它：最近签到日是 `Day` 或 `PrevDay` 时连续天数还作数，更早就已经断了 |
| `UTCOffsetSeconds` | `int32` | 这一刻业务时区比 UTC 快多少秒，东八区是 28800。用来显示服务器的墙上时间 |
| `Zone` | `string` | 给人看的业务时区名，缺省是 IANA 名，例如 `UTC`、`Asia/Shanghai` |

### 让时间在客户端走起来

快照是服务器生成消息那一刻的值，不会自己走。客户端这样用：

1. 收到快照时记下自己单调时钟的读数 `m0`。之后任何时刻的业务时间等于 `NowUnixMilli` 加上单调时钟从 `m0` 走过的毫秒数。用开机以来的毫秒数这一类时钟，不要用设备的墙上时间，玩家可以改它。
2. 每秒的倒计时由客户端自己走，不要每秒问一次。
3. 每次收到新的一份快照，整份换掉旧的，不和旧的求平均。
4. 算出来的业务时间到达 `NextResetUnixMilli` 时，当前业务日就是 `NextDay`。手里各功能的 `Day` 都按“不是今天”处理，然后再发一次 `ServertimeSync` 拿新一天的数据。在线的客户端会在同一刻到点，各自随机晚几秒再问。
5. 另外三种时候也要再问一次：
   - 进入游戏后手里还没有时间。没装 enter 时服务器不会主动推；装了也只是尽力推，等一两秒没收到就自己问。
   - 应用从后台回来或设备休眠醒来。有的平台单调时钟在休眠时不走。
   - 每隔一段时间，例如半小时。两边时钟的走速有差别，一天能累积出几秒。

收到 `ServertimeSync` 应答的那一刻，服务器的业务时间在 `NowUnixMilli` 和 `NowUnixMilli` 加往返时延之间。往返时延很大的那一次误差也大，丢掉重问。

显示签到、任务、体力、商店的状态之前，拿状态里的 `Day` 和快照的 `Day` 比对，不要按设备时区推算。

## 服务端用法

| 入口 | 位置 | 作用 |
| --- | --- | --- |
| `At(nowUnixMilli int64) Snapshot` | `game/modules/servertime` | 某一刻的快照。只算不读时钟，同样的参数总是得到同样的结果 |
| `Now() Snapshot` | `game/modules/servertime` | 此刻的快照，现读进程业务时钟 |
| `ZoneName(location *time.Location) string` | `game/modules/servertime/servertime_zone.go` | 对外展示的业务时区名。这个文件留给工程改 |
| `ServertimePushNow(ctx context.Context, registry *app.Registry, playerID int64) error` | `game/controllers/servertime.go` | 把此刻的 `ServertimeNow` 推给一名玩家的全部连接 |
| `Controller.HandleServertimeSync` | `game/controllers/servertime.go` | `ServertimeSync` 的协议端点，不经过 Nest |

`Snapshot` 的字段和 `ServertimeNowPush` 一一对应。包 `game/modules/servertime` 只做计算，没有状态，不落库，不依赖任何 controller 和实体包。模块没有错误码。

`At` 和 `Now` 的包名是 `servertime`，`ServertimePushNow` 在包 `controllers` 里，和别的模块的端点同一个包。模块自己的代码把前者 import 成 `gameservertime`。

### 在 Nest handler 里取今天、昨天和下一次重置

用 `At`，参数就是 Nest 填给 handler 的那个 `nowUnixMilli`：

```go
snapshot := servertime.At(nowUnixMilli) // import "<你的模块路径>/game/modules/servertime"
today, yesterday := snapshot.Day, snapshot.PrevDay
nextReset := snapshot.NextResetUnixMilli
```

得到的 `Day` 和 `int64(clock.BusinessDay(time.UnixMilli(nowUnixMilli)))` 是同一个数，也就是各功能记进状态的那个 `Day`。

### 在自己的应答里带上服务器时间

不在 Nest 消息里的端点用 `servertime.Now()`。它每次调用都现读时钟。

### 主动给玩家推一次

状态变化后想让客户端马上对时，在事务之外调：

```go
if err := controllers.ServertimePushNow(ctx, registry, playerID); err != nil {
	// 只记日志，不要让自己的操作失败
}
```

每次调用都现取传输、现读时钟，不缓存。传输按能力名 `access.player.tcp` 取。

工程用自己的登录流程、没装 enter 时，服务器不会主动推。在玩家进入之后自己调一次 `ServertimePushNow`，或者让客户端进入后自己发 `ServertimeSync`。

### 改显示的时区名

想把时区显示成“服务器时间”、“UTC+8”或一个文案键，改 `game/modules/servertime/servertime_zone.go` 的 `ZoneName`。缺省原样返回 IANA 名。它只影响 `Zone` 字段，业务日和重置时刻不读它。

## 配置

模块没有自己的配置键和配置表。它读框架的三个时间配置，三个都只在服务进程启动时读一次。

| 键 | 默认值 | 作用 |
| --- | --- | --- |
| `time.business_timezone` | `UTC` | 业务时区，IANA 名，例如 `Asia/Shanghai`。业务日和每日重置按它划分 |
| `time.business_day_start` | `00:00` | 每日重置时刻，业务时区的墙上时间 `HH:MM`。业务日从这一刻开始 |
| `time.logic_offset` | 0 | 业务时钟偏移。只给测试环境前拨业务时间用，生产必须为 0 |

业务时钟和业务日历的说明见[时间](../../docs/framework/guide/10-time.md)。

## 和其他模块配合

- 装了 enter：多一个联动文件 `game/controllers/servertime_enter.go`。它用 `gamelogin.OnEntered("servertime", …)` 登记一个进入钩子，玩家每次进入游戏都调一次 `ServertimePushNow`，重连也算。推送失败只由 enter 记一条日志，登录照常成功。
- checkin、task、stamina、shop：它们的状态注释都要求客户端用这里下发的 `Day` 判断过期。这几个模块的代码不 import servertime，装它们时不会自动装上它。

## 限制

- 推送是尽力而为的。传输没装配、玩家没有连接、发送队列满都会让 `ServertimePushNow` 返回错误。调用方记日志就行，客户端没收到就自己发 `ServertimeSync`。
- 推送只对连接在本进程的玩家有效。
- 进入游戏时的推送在端点答复之前交给连接，客户端一般先收到 `ServertimeNow`、后收到 `EnterGame` 的应答。这个先后没有保证，客户端在等应答的时候也要能处理推送。
- 客户端算出来的业务时间是估计值：刚同步完比服务器慢一个网络时延，时间久了还有走速差。重置时刻前后几秒里，“今天做过没有”“能不能领”以服务器对那条业务请求的应答为准。
- 服务端不对 `ServertimeSync` 限流。每日重置之后在线客户端会集中来问一次，客户端要各自随机晚几秒。
- 运行中改不了时间，也没有“时间变了”的广播。要改偏移、业务时区或重置时刻，改配置并重启进程。
- 服务进程重启后，旧连接上的请求会失败。客户端要重新握手、进入游戏，再取一次时间。经独立 Gate 连接时也要这样处理，不能假定 Gate 保留旧会话。连接仍然可用的客户端靠定期再问发现时间变了。
- 模块只告诉客户端重置在什么时候，服务端不会在重置时刻触发或通知任何事。要在那一刻发奖、清榜，用定时器或活动模块。
- 有夏令时的业务时区，切换那一天是 23 或 25 小时，`NextResetUnixMilli` 不一定是 `DayStartUnixMilli` 之后 24 小时。重置时刻只看 `NextResetUnixMilli`，不要用 `UTCOffsetSeconds` 推算。
- `PrevDay` 是当前业务日起点之前那一刻所在的业务日。不要拿日期数字减一来算“昨天”。
- Nest handler 里不要调 `Now()`。它现读的时钟比这条消息冻结的时间晚，跨天那一刻两者可能不是同一个业务日。handler 里用 `At(nowUnixMilli)`。
- 不要改 `servertime.go` 里 `At` 的算法。它和 `clock.BusinessDay` 读同一份日历，改了之后客户端看到的业务日会和各功能记进状态的 `Day` 对不上。
- 每个场景不同的时间流速不归它管，那是 scene 的时间域。

## 测试

```sh
roost module verify servertime
```

装了 enter 时，这条命令会连联动的用例一起跑。模块自带的用例用内存传输，不经过真实的 TCP 和 Gate。和 checkin 等模块的业务日一致，靠的是两边都用 `clock.BusinessDay`，用例没有调它们的 handler 来对比。
