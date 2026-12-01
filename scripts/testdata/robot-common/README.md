# 业务 Robot

这是本工程自己的机器人场景，用来按真实协议给游戏服发业务请求，做功能冒烟和压测。它复用 roost-core 的公共 Robot、Player TCP 和本工程生成的 PB，不另带一套网络库。要从客户端视角验证玩法闭环，或者准备压测时读这一篇。

## 最短用法

```sh
go run ./cmd/robot -endpoint 127.0.0.1:7000 -steps /path/to/steps.json -timeout 30s
```

运行前把登录票据放进环境变量 `ROOST_ROBOT_TICKET`。

| 参数 | 默认值 | 含义 |
| --- | --- | --- |
| `-endpoint` | `127.0.0.1:7000` | 内嵌 TCP 或 Gate 的地址 |
| `-steps` | 无，必填 | 步骤文件路径 |
| `-timeout` | `30s` | 整个场景的截止时间，必须大于 0 |

`cmd/robot` 只跑一个账号。全部步骤通过时，它把场景统计、请求报告和流量报告以 JSON 打到标准输出。有任何一步失败，进程以非 0 退出。

## 装配宿主

业务请求定义在 `protocol/def/robot.go`。`game/modules/robotaccess.Dispatch` 拿到已鉴权的玩家身份和请求后，交给正式的 Sender 处理。

生成的骨架不会自动监听一个可玩的游戏。宿主要自己装配三样东西：

- Dispatcher
- 账号鉴权
- 实体和房间的初始化

**警告**：测试里用的固定票据鉴权器只能用于测试，不要用到生产。

## 编写步骤文件

步骤文件的内容是 `[]loadtest.Step`，也就是一个 JSON 数组。文件里只能有这一个数组，出现未定义的字段会报错。

| 字段 | 含义 |
| --- | --- |
| `Request` | 本工程生成的 `pb.PlayRequest` 字段 |
| `WantCode` | 期望的响应码：0 表示成功，1 表示业务拒绝 |
| `Reconnect` | 为 `true` 时，在这一步之前重建 TCP 会话 |

通用外形如下。`<本玩法命令>` 是占位符，不能原样执行：

```json
[{"Request":{"Seq":1,"Kind":"<本玩法命令>"},"WantCode":0}]
```

每个玩法合法的字段和完整的闭环示例在 `game/handler/robot_network_test.go`。

RoomID、Epoch、Round、Base 这类值要从服务端当前的业务视图取，不要把测试里的 ID 拿到线上用。

配置文件用 JSON，网络上的业务载荷是生成的 PB。`Seq` 是业务请求号，传输层的线序列由 transport 单独维护。

## 处理重试和重连

重试时沿用原来的业务参数。每个玩法的幂等键不同，只靠 `Seq` 做不到永久去重。

连接成功不等于业务重连完成。如果宿主切换了 epoch，要先恢复当前业务视图，再构造下一步。

## 扩展到多个机器人

压测时直接调用 `loadtest.Commands`，给每个机器人分配独立的身份和各自当前的业务步骤。

同一个幂等请求反复命中回执的速度不是写入 TPS。要测写入，每个机器人得发真正推进业务的请求。

## 运行业务测试

```sh
go test -race -run RobotBusiness ./game/handler
```

这个测试走完整链路：loopback TCP/PB → Sender → Nest → DAO。它覆盖本玩法的对局或经营闭环、结算重试、TCP 重连和拒绝路径。最终的 DAO 断言写在生成的测试里。

## 限制

- Robot 只校验响应的 Code 和 Seq，不检查业务结果。真实部署要自己加业务查询或同步视图的断言。
- 可信时间和敌方推进只由服务器测试驱动，步骤文件里不写这类推进。
- 业务测试里的提交器和鉴权是替身。真实 Gate、账号服务、WAL/Mongo、EntitySync、业务重登和容量都没有覆盖，要在你自己的部署上验证。
