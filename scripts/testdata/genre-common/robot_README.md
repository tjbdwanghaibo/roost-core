# 回合 / 经营 Robot

这个 Robot 按步骤文件向服务端发送 `ScenarioCommand`，用来验证回合 PvP 和社交经营这两类玩法的业务链路。它复用公共 Robot、player-tcp 传输和本工程生成的 PB。要对一个跑起来的服务做功能验收，或者给业务写组合场景时读这篇。

宿主负责三件事：鉴权、建立房间或好友关系、提供实际端点。操作者身份只取自鉴权会话，连接标识取自服务端 Session，请求里不能指定操作者。

## 运行

```sh
go run ./cmd/robot -endpoint 127.0.0.1:7000 -steps steps.json -timeout 30s
```

票据通过环境变量 `ROOST_ROBOT_TICKET` 注入，不要写进步骤文件。

| 参数 | 默认值 | 含义 |
| --- | --- | --- |
| `-endpoint` | `127.0.0.1:7000` | 嵌入 TCP 或 Gate 的地址 |
| `-steps` | 无，必填 | 步骤文件，内容来自当前服务端的权威业务视图 |
| `-timeout` | `30s` | 整个场景的截止时间，必须大于 0 |

## 写步骤文件

步骤文件是 `[]loadtest.Step` 的 JSON。每一步的字段：

| 字段 | 含义 |
| --- | --- |
| `Request` | 一条 `pb.ScenarioCommandRequest` |
| `WantCode` | 预期业务码 |
| `Revision` | 成功时响应里预期的 Revision |
| `Reward` | 成功时响应里预期的 Reward |
| `Reconnect` | 为 true 时，执行这一步之前先重建连接 |

`Request` 的字段：

| 字段 | 含义 |
| --- | --- |
| `RoomID` | 命令目标的唯一号。回合 PvP 是房间号，社交经营是农场主人的玩家号 |
| `Seq` | 操作者自己的连续命令号 |
| `Revision` | 期望的版本 |
| `Kind` | 命令种类，例如 `attack`、`plant`、`help`、`reconnect` |
| `Choice` | 命令附带的选择 |
| `Epoch` | 席位代际，只有房间玩法用。填 0 时沿用最近一次接管拿到的代际 |

房间号、当前序号、代际和版本都要从真实的业务视图取得。下面示例里的 ID 不能直接拿去线上用。

## 回合 PvP（房间玩法）

`RoomID` 填房间号，也就是 room 的唯一号，和 room 自带协议同一口径。服务端会用 `room.EntityID` 把它换算成实体，不接受直接传 Entity ID。

每条新 TCP 连接的第一步必须是接管席位：

```text
{"Request":{"RoomID":123,"Kind":"reconnect","Epoch":<RoomJoin 拿到的代际>}}
```

服务端把它转成 room 的 `RoomReconnect`，应答里带新的代际。之后的步骤 `Epoch` 填 0，就会沿用这个新代际。

新房间第一拍的完整例子：

```json
[{"Request":{"RoomID":123,"Kind":"reconnect","Epoch":1}},{"Request":{"RoomID":123,"Seq":1,"Revision":0,"Kind":"attack"},"Revision":1,"Reward":1}]
```

`Revision` 是已消耗的回合数，等于 turn 的回合号减 1。

双人轮流操作时，用两份票据，各自一份步骤文件，并遵守服务端给出的回合和版本。

## 社交经营

`RoomID` 填农场主人的玩家号。这也是唯一号，服务端会把它换成 Player 的 Entity ID。

主人的第一个动作是 `plant`，好友访客的动作是 `help`。经营玩法没有席位，不要发 `reconnect`。

收获必须等到服务端的 `ReadyAt` 之后。

## 组合多个身份

`loadtest.Commands` 可以直接在代码里调用，让业务组合多个身份和动态生成的步骤。

## 测试

`game/handler/robot_complete_test.go` 演示了完整闭环、重试、换连接后接管席位，以及越权请求被拒的断言。

默认测试走嵌入 TCP/PB，直接进正式的 Nest/DAO。鉴权和提交器用替身，可信时间由测试拨动。

## 限制

- Robot 不能推进服务器时间，也不能自报奖励。时间和奖励都以服务端为准。
- 重放同一个回执只能用于功能验收，不能拿它的结果当写入 TPS。
- 默认测试没有覆盖完整 Gate、实际存储恢复和生产容量。部署到线上时，还要加上通过业务查询或 Sync 拿到的最终状态断言。
