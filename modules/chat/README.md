# chat

给游戏加聊天：世界频道、一对一私聊、按序号翻历史，还有服务端发的系统公告。

消息由框架托管的 chat 服务保存。它是独立的 chat 进程，按频道给消息编序号。本模块是 game 进程这一侧的端点和规则：有哪些频道，谁能发谁能读，一条消息长什么样，以及把存好的消息推给在线玩家。

```sh
roost module add chat
```

不依赖别的模块。notice 依赖它，装 notice 时会把它一起装上。

模块有两个前提，缺的话安装器会补上：

- 业务服务在 `roost.yaml` 里有 `uses: [chat]`。工程还没有托管 chat 服务时，安装器会声明它并加进 `uses`。
- 有玩家 TCP 接入。

安装还会用模块的 `services/chat/collaborators.go` 替换生成的拒绝桩，之后这个文件归工程所有。你已经改过这个文件的话装不了，安装器只替换没改过的生成桩。

运行时需要 chat 服务进程。game 进程启动时会取一次 chat 服务的客户端，取不到就起不来。

## 用法

### 发消息

客户端发 `ChatSend`，带上 `Kind`、`Target` 和 `Text`：

| `Kind` | `Target` | 发到哪里 |
| --- | --- | --- |
| `"world"` | 不用填 | 世界频道。只有一个世界 |
| `"private"` | 对方的玩家号 | 和对方的一对一会话。不能是自己，必须大于 0 |

发送者是登录会话里的玩家，请求里不带玩家号。应答里的 `Seq` 是这条消息在频道内的序号，翻历史时按它定位。

客户端重发同一帧不会存两次。幂等键是“玩家号 + 会话号 + 帧序号”。

消息存好之后，服务端把它推给在线玩家：世界频道推给本进程[在线名单](#在线名单)里的所有人，私聊推给双方。

### 接收推送和补读

服务端用 `ChatMessage` 推送一行 `ChatMessagePush`。历史返回的每一行也是这个形状，客户端只用处理一种。

推送可能漏。客户端记住每个频道见过的最大 `Seq`，重连之后发 `ChatHistory`，把它填进 `AfterSeq`，就能拿到之后的消息。应答的 `HasMore` 为真时，把 `NextCursor` 当作下一次的 `AfterSeq` 接着翻。

重发的消息可能被推送两次，客户端按 `Seq` 去重。

`ChatHistory` 能读世界、私聊和系统三种频道。

### 从服务端发公告

别的模块或业务代码要以游戏的名义在世界频道说一句话，用 `AnnounceWorld`：

```go
controller, err := controllers.FromRegistry(registry)
if err != nil {
	return err
}
err = controller.AnnounceWorld(ctx, text, requestID)
```

`requestID` 是幂等键，用稳定的业务键。同一个键重发不会存两次。

公告存进世界频道的历史，并推给本进程的在线玩家。客户端收到的消息 `System` 为真，`FromID` 为 0，`FromName` 是常量 `SystemActor` 的值 `"game"`。

这个入口只给服务端用，客户端调不到。

### 让玩家一上线就收到世界频道

玩家进了在线名单才收得到世界频道的推送。缺省情况下，玩家发过一次言或者翻过一次历史之后才加入。

想让玩家更早加入，在他上线的地方调：

```go
chat.DefaultPresence().Add(playerID) // game/modules/chat 包
```

同时装了 enter 模块时不用自己调，玩家进入游戏时会自动加入。

### 加一个不存历史的频道

附近聊天、房间内聊天这类即时消息不需要历史。用 `OnLocalChannel` 登记一个**本地频道**，`ChatSend` 的 `Kind` 等于登记名时，文本校验通过后会交给你登记的函数。不用改 `HandleChatSend`。

```go
func init() { OnLocalChannel("room", sendRoomChat) }

func sendRoomChat(c *Controller, ctx *playeraccess.Context, request *pb.ChatSendRequest) (*pb.ChatSendResponse, error) {
	// 自己检查权限，确定收件人，再推送 ChatMessagePush
	return &pb.ChatSendResponse{}, nil
}
```

上面的例子写在 `game/controllers` 包里，scene 模块的附近聊天就是这么做的。

登记有几条规则：

- 只在 `init` 里登记。
- 名字不能是 `world`、`private`、`system`、`group`，也不能为空。
- 重复登记同一个名字会 panic。

登记的函数在端点的请求上下文里执行，不在任何实体事务里。权限和收件范围要自己检查。

### 改规则

规则都是工程里的代码，装完直接改：

| 想做的事 | 改哪里 |
| --- | --- |
| 改消息长度上限 | `game/modules/chat/chat.go` 的 `MaxTextBytes` |
| 分区世界 | 把区号放进 `game/modules/chat/chat.go` 的 `WorldChannelTarget` |
| 换发送者显示名 | `game/modules/chat/chat.go` 的 `PlayerSender` |
| 开放群组频道 | `game/modules/chat/chat.go` 的 `Allow` 和 `ChannelOf`，按队伍或公会的成员关系授权。`game/controllers/chat.go` 的 `chatDeliver` 也要补上群组的收件人 |
| 加敏感词或频率限制 | 在 `HandleChatSend` 里、调用 `messaging.Publish` 之前加检查 |

game 进程和 chat 进程都 import `game/modules/chat` 这个包，所以两边用的是同一套规则。

改 `services/chat/collaborators.go` 时，文件里不要再出现 `is not configured` 这句话。`roost project doctor` 靠它判断这个文件是不是还是拒绝桩。

## 协议

三条协议都定义在 `protocol/def/` 下，端点在 `game/controllers/chat.go`。

### ChatSend

定义在 `chat_send.go`，端点 `HandleChatSend`。

| 消息 | 字段 | 类型 | 含义 |
| --- | --- | --- | --- |
| `ChatSendRequest` | `Kind` | `string` | `"world"`、`"private"`，或者一个登记过的本地频道名 |
| | `Target` | `int64` | 私聊时是对方玩家号。世界频道不用填 |
| | `Text` | `string` | 消息文本 |
| `ChatSendResponse` | `Code` | `int32` | 0 表示成功，其余见[错误码](#错误码) |
| | `Reason` | `string` | 拒绝原因 |
| | `Seq` | `int64` | 频道内序号。本地频道没有历史，这里是 0 |

### ChatHistory

定义在 `chat_history.go`，端点 `HandleChatHistory`。

| 消息 | 字段 | 类型 | 含义 |
| --- | --- | --- | --- |
| `ChatHistoryRequest` | `Kind` | `string` | `"world"`、`"private"` 或 `"system"` |
| | `Target` | `int64` | 私聊时是对方玩家号 |
| | `AfterSeq` | `int64` | 游标，不含这一条。0 表示从保留的最早一行开始 |
| | `Limit` | `int32` | 必填，这一页最多几条。1 到 200，上限是 chat 服务的 `MaxPageSize` |
| `ChatHistoryResponse` | `Code` | `int32` | 0 表示成功 |
| | `Reason` | `string` | 拒绝原因 |
| | `Messages` | `[]ChatMessagePush` | 按序号从小到大的若干行 |
| | `NextCursor` | `int64` | 下一次填进 `AfterSeq` 的值 |
| | `HasMore` | `bool` | 后面还有没有 |

### ChatMessage

定义在 `chat_message.go`。服务端推送，没有请求。

| 字段 | 类型 | 含义 |
| --- | --- | --- |
| `Kind` | `string` | 频道种类 |
| `Target` | `int64` | 频道的目标号 |
| `Seq` | `int64` | 频道内序号 |
| `FromID` | `int64` | 发送者玩家号。系统消息是 0 |
| `FromName` | `string` | 发送者名字。玩家是 `player-<玩家号>`，系统消息是发言方的标签 |
| `Text` | `string` | 消息文本 |
| `System` | `bool` | 是不是系统消息 |

## 服务端接口

### Controller 上的入口

在 `game/controllers/chat.go`。`Controller` 用生成的 `controllers.FromRegistry(registry)` 取得。下表里的 `chat` 是工程的 `game/modules/chat` 包。

| 入口 | 作用 |
| --- | --- |
| `AnnounceWorld(ctx context.Context, text, requestID string) error` | 以游戏的名义在世界频道发一条，并推给在线玩家 |
| `Presence() *chat.Presence` | 本进程的世界频道在线名单 |
| `OnLocalChannel(name string, send LocalChannel)` | 包级函数，登记一个本地频道 |

`LocalChannel` 的类型是 `func(*Controller, *playeraccess.Context, *pb.ChatSendRequest) (*pb.ChatSendResponse, error)`。

### 规则函数

在 `game/modules/chat/chat.go`。下表里的 `svcchat` 是框架的 `service/chat` 包。

| 函数或变量 | 作用 |
| --- | --- |
| `ChannelOf(kind string, target int64) (svcchat.Channel, bool)` | 把协议里的 `Kind` 和 `Target` 换成频道。认 `world`、`private`、`system` |
| `ValidateText(body []byte) error` | 消息体校验：不能为空，至多 `MaxTextBytes` 字节，必须是合法 UTF-8 |
| `Allow(who svcchat.Sender, channel svcchat.Channel) error` | 频道政策，发布和读取共用。世界频道和私聊对每个已认证的玩家开放，其余拒绝 |
| `PlayerSender(playerID int64) svcchat.Sender` | 玩家的发送者身份，名字是 `player-<玩家号>` |
| `PrivateChannel(peer int64) svcchat.Channel` | 和 `peer` 的一对一会话 |
| `WorldChannel` | 世界频道 |
| `DefaultPresence() *Presence` | 本进程的在线名单 |
| `NewPresence() *Presence` | 建一份空名单 |

别的代码想复用文本校验，直接调 `chat.ValidateText([]byte(text))`。

### 在线名单

`Presence` 记着本进程认为在线的玩家，世界和系统频道的推送就发给他们。它是进程内存，不落库。

| 方法 | 作用 |
| --- | --- |
| `Add(playerID int64)` | 记为在线 |
| `Remove(playerID int64)` | 记为离线 |
| `Holds(playerID int64) bool` | 在不在名单里 |
| `Snapshot() []int64` | 在线玩家号的副本 |

玩家在这些时候加入：进入游戏（装了 enter 时）、发过言、翻过历史。在这些时候移除：最后一条连接关闭，或者推送失败时发现他没有会话。

### 常量

在 `game/modules/chat/chat.go`。模块没有配置表，也没有配置键。

| 常量 | 值 | 含义 |
| --- | --- | --- |
| `MaxTextBytes` | `256` | 一条消息的长度上限，按字节算 |
| `WorldChannelTarget` | `1` | 世界频道的目标号 |
| `TypeText` | `"text"` | 唯一的消息类型 |
| `SystemActor` | `"game"` | 系统消息在历史里带的标签 |

### chat 进程的协作者

`services/chat/collaborators.go` 是 chat 进程向工程要的几个函数：

| 函数 | 作用 |
| --- | --- |
| `Policy()` | 谁能发、谁能读。用的是 `Allow`。系统频道任何人可读 |
| `Bodies()` | 登记允许的消息体类型。只有 `TypeText`，用 `ValidateText` 校验 |
| `System()` | 认证系统消息入口。缺省无条件授予，见[限制](#限制) |
| `Rules()` | 频道种类和保留条数。用的是 chat 服务的缺省规则 |
| `Metrics()` | 接收服务的计数器，写进进程的指标 |

## 数据

模块不在任何实体上挂字段。消息保存在 chat 服务里，在线名单是进程内存。

世界和私聊的发送不经过 Nest，不取任何实体锁，也不改任何实体。

## 错误码

模块自己不定义错误码。拒绝时，应答的 `Code` 和 `Reason` 来自框架 `service/chat` 的错误，经 `errcode.ClientError` 映射。常见的几个：

| 码 | 错误 | 什么时候出现 |
| --- | --- | --- |
| `580101` | `ErrChannelInvalid` | `Kind` 不认识，或者玩家往系统频道发 |
| `580103` | `ErrMessageInvalid` | 文本为空、超过 256 字节，或者不是合法 UTF-8 |
| `580105` | `ErrNotPermitted` | 频道政策拒绝，比如私聊对象是自己 |
| `580106` | `ErrRequestInvalid` | `ChatHistory` 的 `AfterSeq` 是负数 |
| `580108` | `ErrRangeInvalid` | `ChatHistory` 的 `Limit` 不在 1 到 200 之间 |

chat 服务返回的其他错误也按同样的方式映射。

## 日志

`AnnounceWorld` 发布成功记一条 Debug，失败记一条 Error。同一个 `requestID` 重发时，成功日志会再记一次。

玩家发言不记日志，正文也不进日志。`ChatSend` 和 `ChatHistory` 遇到内部错误时记一条 Error。

## 和其他模块配合

- 装了 enter：玩家进入游戏时自动加进本进程的在线名单。不会发登录公告，要发就自己调 `AnnounceWorld`。
- 装了 scene：多一个本地频道 `nearby`。`ChatSend` 里填 `Kind="nearby"`、`Target=0`，消息推给同一场景里附近的玩家，没有历史。细节见 [scene](../scene/README.md)。
- notice：公告和跑马灯通过 `AnnounceWorld` 发到世界频道。见 [notice](../notice/README.md)。

## 限制

- 没有群组频道。队伍、公会频道会被拒绝，要开放请按“改规则”一节改 `Allow`、`ChannelOf` 和 `chatDeliver`。
- 没有敏感词过滤、禁言、屏蔽、举报和发言频率限制，也没有已读状态和离线消息提醒。需要的话自己加。
- 玩家不能往系统频道发消息，只能读。
- 发送者名字固定是 `player-<玩家号>`，不读档案里的名字。要显示昵称请改 `PlayerSender`。
- 一条消息至多 256 字节的合法 UTF-8 文本，不能为空。
- 历史只保留最近的消息：世界和私聊频道各 200 条，系统频道 100 条，更早的翻不到。这是 chat 服务的缺省规则，由 `collaborators.go` 的 `Rules` 给出。
- 推送是尽力而为，chat 服务里存下的才是记录。推送失败或者玩家不在名单里都不会重试，客户端要用 `ChatHistory` 按 `Seq` 补读。
- 同一条公告重发时，在线推送可能重复。客户端按 `Seq` 去重。
- 在线名单按进程计，多个 game 进程不互相扇出。一个进程上的玩家发言只推给同一进程名单里的人，私聊的对方连在别的进程上时也收不到推送，都要靠历史补读。需要跨进程实时可见时，改为订阅 chat 服务的流。
- 断线移出名单的订阅，在本进程第一次推送聊天消息时才挂上。在那之前断线的玩家会留在名单里，直到给他的推送失败才被移走。不要把在线名单当成准确的在线判断。
- 本地频道不经 chat 服务存储。没有历史，没有重发去重，也不保证送达。
- 系统消息入口缺省无条件授予，前提是 chat 服务只能经内部总线访问。总线能被不可信的一方够着的部署，必须把 `collaborators.go` 的 `System` 换成对调用方身份的检查。
- `AnnounceWorld` 是跨进程调用，会等 chat 服务应答。不要在 Nest handler 里调，放到 handler 之外。

## 测试

```sh
roost module verify chat
```

模块自带的用例是离线的，玩家传输用替身。覆盖的是文本校验、频道寻址、频道政策、在线名单的增删、本地频道的分发，以及协作者执行同一套政策。

经 chat 服务发布世界或私聊消息、读回历史、`AnnounceWorld`、实际的推送，这几条路径没有用例。真实的 chat 进程、NATS 总线和 TCP 推送也不在这些用例里，上线前请自己联调。
