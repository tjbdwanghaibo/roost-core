# friends

给玩家加好友、好友申请和黑名单，范围是同一个 game 进程里的玩家。好友关系是两名玩家各自档里的名单。要改双方名单的动作会同时锁住两个 Player，在一笔 Nest 事务里写两边，所以两边不会不一致。

适合单服、小规模、在线互加的需求。

```sh
roost module add friends
```

没有依赖，也没有别的模块依赖它。工程需要有 nest Mod 和玩家 TCP 接入，模块安装时声明 `access.transport: tcp`。

## 客户端最短流程

1. A 发 `FriendsChangeRequest{PeerID: B 的玩家号, Action: 1}` 申请加 B。这时 B 要在线。
2. B 发 `FriendsListRequest{}`，在应答的 `Incoming` 里看到 A。
3. B 发 `FriendsChangeRequest{PeerID: A 的玩家号, Action: 2}` 同意。这时 A 要在线。
4. 双方再发 `FriendsListRequest{}`，应答的 `Peers` 里都有对方。

关系变化没有推送，对方要自己再拉一次 `FriendsList`。

## 客户端协议

协议定义在 `protocol/def/friends_change.go` 和 `friends_list.go`，端点 `HandleFriendsChange`、`HandleFriendsList` 在 `game/controllers/friends.go`。操作者取自已认证的会话，请求里不带自己的玩家号，也伪造不了。

### FriendsChange

请求 `FriendsChangeRequest{PeerID, Action}`，应答 `FriendsChangeResponse{Code, Reason}`。`PeerID` 是对方的玩家号。`Action` 的常量在 `game/components/friends/friends.go`：

| 值 | 常量 | 做什么 | 对方要不要在线 |
| --- | --- | --- | --- |
| 1 | `FriendsApply` | 申请。写进对方的 `Incoming`。任一方把对方拉黑了就拒绝 | 要 |
| 2 | `FriendsAccept` | 同意。要求自己收到过对方的申请。同时写两边的好友，并清掉双方之间的申请 | 要 |
| 3 | `FriendsRemove` | 删除。同时移除两边的好友关系和双方之间的申请 | 要 |
| 4 | `FriendsBlock` | 拉黑。在操作者的黑名单里记下对方，并做一次删除 | 要 |
| 5 | `FriendsUnblock` | 取消拉黑。只删黑名单，不恢复旧好友或旧申请 | 不要 |
| 6 | `FriendsReject` | 拒绝。只删自己收到的这条申请 | 不要 |

“在线”指在本进程有已认证的 TCP 会话。前四种动作要改双方的名单，是一笔两个 Player 的事务。对方不在本进程在线时答 `friends_invalid`，两边都不改，也不会去冷加载对方的档。后两种只锁操作者一人，不装载对方。

三个名单各有 64 人的上限，满了答 `friends_full`：

| 动作 | 检查哪些名单 |
| --- | --- |
| 申请 | 双方的好友数，对方的 `Incoming` 数 |
| 同意 | 双方的好友数 |
| 拉黑 | 操作者的黑名单数 |

任何一项检查失败都不写。提交失败时两边一起回滚。

重复的请求不会写任何东西，也不多占名额，应答和成功时一样。这包括：重复的申请、对已是好友的再次同意、删除不存在的关系、重复拉黑、取消没有的拉黑、拒绝没有的申请。删除和拉黑遇到没有关系的对方时，不写对方的档。

### FriendsList

请求体为空。应答 `FriendsListResponse{Code, Reason, Peers, Incoming, Blocked}`：

| 字段 | 内容 |
| --- | --- |
| `Peers` | 好友 |
| `Incoming` | 收到的申请 |
| `Blocked` | 黑名单 |

三个字段都是玩家号，升序。只能看到自己的名单。

## 服务端入口

### Sender

别的业务代码要以服务端身份读写关系时，用生成的 Sender。参数里的 EntityID 都是完整的 Player EntityID，不是玩家号。

| 调用 | 作用 |
| --- | --- |
| `syncsender.NewFriendsChangeSender(nestClient).MultiSync_FriendsChange(ctx, actorEntityID, peerEntityID, action)` | 多实体 Nest 调用，锁两个 Player，六种动作都接受 |
| `syncsender.NewFriendsOwnSender(nestClient).Sync_FriendsOwn(ctx, actorEntityID, peerEntityID, action)` | 只锁操作者一人。只接受 `FriendsUnblock` 和 `FriendsReject`，别的动作答 `friends_invalid`。对方的档不参与 |
| `syncsender.NewFriendsListSender(nestClient).Sync_FriendsList(ctx, entityID)` | 返回 `friends.FriendsSnapshot{Peers, Incoming, Blocked}`，是排序后的值拷贝 |

`MultiSync_FriendsChange` 不检查对方在不在线。调用前你要自己确认两名玩家的档都归本进程写。

玩家号转 EntityID 的写法和端点里一样：

```go
actor, err := entity.BuildEntityID(actorPlayerID, player.EntityKindPlayer)
if err != nil {
	return err
}
peer, err := entity.BuildEntityID(peerPlayerID, player.EntityKindPlayer)
if err != nil {
	return err
}
return syncsender.NewFriendsChangeSender(nestClient).MultiSync_FriendsChange(ctx, actor, peer, friends.FriendsApply)
```

### 组件方法

组件挂在 Player 上，通过 `Friends()` 拿到，对外接口是 `view.Friends`。逻辑、类型号 `friends.CompTypeFriends` 和工厂登记都在 `game/components/friends/friends.go`。

| 方法 | 作用 | 需要的锁 |
| --- | --- | --- |
| `Change(peer view.PlayerEntity, action int32) error` | 六种动作都接受。先检查全部容量和权限，再写双方 | 同时锁住双方的事务 |
| `ChangeOwnSide(peerEntityID int64, action int32) error` | 只改本人的名单：取消拉黑、拒绝申请 | 本人的锁 |
| `Snapshot() FriendsSnapshot` | 读三个名单，返回排序后的玩家号 | 本人的锁 |

要判断两人是不是好友，在锁住其中一名玩家的 Nest handler 里读 `target.Friends().Snapshot()`，或者直接调 `Sync_FriendsList`。

### Nest handler

handler 在 `game/handler/friends_change.go`、`friends_own.go`、`friends_list.go`。操作者参数是 `view.IFriendsEntity`，对方是 `view.PlayerEntity`。

| handler | 锁的实体 | 事务选项 |
| --- | --- | --- |
| `handlerFriendsChange` | 两个 Player | `rollback=undo`，持久级别取缺省的 async |
| `handlerFriendsOwn` | 一个 Player | 同上 |
| `handlerFriendsList` | 一个 Player | 只读 |

## 数据

| 字段 | 内容 | 落库 | 下发给客户端 |
| --- | --- | --- | --- |
| `PlayerDao.Friends`（`FriendsState{Peers, Incoming, Blocked}`） | 好友、收到的申请、黑名单。键是对方的完整 EntityID | 是 | 否 |

类型定义在 `db/def/friends.go`。名单不走同步，客户端只能通过 `FriendsList` 看到自己的名单。

模块没有配置表和配置键。名单上限是 `game/components/friends/friends.go` 里的常量 `FriendsLimit`，值是 64。

## 错误码

定义在 `internal/errors/friends.go`。

| 码 | 含义 |
| --- | --- |
| `friends_invalid` | 操作不合法：对象是自己、`Action` 未知，或者双边动作的对方不在本进程在线 |
| `friends_full` | 名单已满 |
| `friends_blocked` | 任一方拉黑了对方 |
| `friends_application_missing` | 同意时没有对应的申请 |

## 日志

日志在 `game/controllers/friends.go` 里写，用 `slog`。

| 时机 | 级别 | 消息 | 字段 |
| --- | --- | --- | --- |
| 关系操作成功 | Info | `friends: change completed` | `player_id`、`peer_id`、`action` |
| 关系操作遇到内部错误 | Error | `friends: change failed` | `player_id`、`peer_id`、`err` |
| 拉名单遇到内部错误 | Error | `friends: list failed` | `player_id`、`err` |

成功日志在事务提交返回之后才写。业务错误码只回给客户端，不记日志。

## 按需求改

装进工程后这些文件就是你的业务代码，可以直接改。

- 改名单上限：改 `game/components/friends/friends.go` 的 `FriendsLimit`。
- 名单里要带名字、等级：`FriendsList` 只给玩家号。让客户端按玩家号另取，或者在端点里对每个玩家号查展示数据，再拼进应答。
- 关系变化要通知对方：在 `HandleFriendsChange` 的事务成功之后自己推送。
- 允许离线的双边动作：把 `game/controllers/friends.go` 的 `friendsChange` 里那段会话检查换成你自己的归属证明，比如按 account 的绑定确认对方归本服。`Change` 本身不关心对方在不在线。

**不要直接删掉会话检查。** 它是唯一拦着“往别的进程的玩家档里写”的东西。

## 和其他模块配合

没有。本模块没有 `with/` 目录，别的模块也不带 `with/friends`。关系变化没有钩子可以登记。

## 限制

- 申请、同意、删除、拉黑要求双方都在本进程有认证会话。对方离线或在别的进程时答 `friends_invalid`，两边都不改。拒绝申请和取消拉黑只改本人，不受影响。
- 没有跨服好友，也不能给离线玩家发申请。模块不为远端玩家建本地镜像，也没有 Saga 或邮件的降级路径。需要这些，或者好友数很大时，要做独立的关系服务或异步的申请队列。可以借鉴的是这里的写法：双方名单在一笔两实体事务里写，先检查全部容量和权限，再写两边。
- 普通 Player 冷加载时没有持久的跨服归属检查。源服重启后，内存里的交出屏障证明不了离线的档仍归本服。所以放开离线双边动作之前，工程要先提供归属路由或独立的关系权威。
- 会话检查不是锁。检查通过之后对方的实体被迁移或交出时，DataEngine 的交出屏障会拒绝提交，这次操作返回失败。
- `MultiSync_FriendsChange` 不做会话检查。实体的归属必须是工程的正式接线，不能让两个进程写同一个实体。
- 名单里只有玩家号，没有名字、等级和在线状态。收到申请、被同意、被删除都没有推送。好友聊天、赠送、推荐、备注、分组都要自己做。
- 三个名单各 64 人。要改就改 `FriendsLimit`。
- 只存当前名单。没有关系历史，申请也不会过期。
- 事务用缺省的 async 持久级别。整机掉电时，最后一小段已经回复客户端的修改可能丢失。双方的修改在同一条提交记录里，会一起丢，两边仍然一致。
- 重复的请求也会写成功日志，日志不能当关系变更的流水用。

## 测试

```sh
roost module verify friends
```

自带用例在 `game/handler` 和 `game/controllers` 两个包里，名字以 `TestFriends` 开头。它们用真实的 Nest 和生成的 DAO、Sender、协议、controller。提交器、实体装载和在线会话是替身，不经过真实的 TCP、MongoDB 和 WAL，也不跨进程。

对方不在内存、由真实 DataEngine 冷加载的路径没有用例覆盖。
