# DL1：杀死 Relay 进程后的同房接管演练

从仓库根目录运行（Go 按 `go.mod`；`nats-server`、`redis-server`、`etcd` 均须在 PATH 上）：

```sh
go test -mod=readonly -tags=integration ./wiring/integration/relaydeliveryrecovery \
  -run '^TestRecoverableRoomProcessDeath$' -count=1 -v -timeout=2m
```

不读取现有服务地址，不依赖预建流，不需要 `source` 本机部署配置。每次运行使用回环临时端口、独立临时目录、三个 NATS 服务进程、一个 Redis、一个 etcd 和两个与测试驱动同二进制、不同 PID 的 Relay 子进程。失败也按本次启动的进程句柄终止并回收，不用 `pkill`。要单独检查依赖，可将 `-run` 改为 `'^TestIsolatedDependencyPreflight$'`；**这项预检不验证房间恢复。**

## 只有以下各项都通过才算接管成功

1. NATS 初始账户没有流。在写入房间后检查该房间所用的实际 JetStream KV 流：File、3 副本、leader 与两个 current 跟随者属于本次的三个服务器。
2. 两个正式 Relay 子进程通过自己的 etcd 租约登记 TCP 端点、boot ID、`recoverable` profile 和 `score_v1` 消息掩码的摘要。Lobby 通过实际 Redis 目录、etcd 发现和 HTTP 创建房间、再签票；其 NATS 准入应答不能是固定放行。测试账号由本地 provider 校验，不测试 Account RPC。签名令牌的房间、身份和代次必须与 Lobby 返回的 DTO 一致；SDK 按十进制字符串读取 `generation`。
3. A 的 host 收到三个不同请求的 `committed`。玩法检查点在权威游标 1（得分 11）；成员 SDK 已应用 1 后离线保座；操作 2、3 是不同增量而非同一个末值。先读取已存在的第 1 代 writer 记录，仅为稍后尝试迟到的 Save 保存实际 owner 和 revision。
4. SIGKILL A 并等待该 PID 退出和源 TCP 断开。等待其 etcd 租约自行失效，核对 Redis 房间已过普通心跳期限、仍在恢复窗内；不删除广告、不改 Redis 路由。只允许 Lobby 的原房 Join 推进到 B（代次 2、原房号与 incarnation）。排序更靠前的缺 profile、同名但错误策略摘要广告不得入选。
5. B 经过实际验权并恢复候选，而不是用空房 Host Welcome 授权。未 Ready 的合法 Event 在网上实际发送，不能提交。候选必须加载检查点，并按序验证两个尾事件的 ID、游标和正文，达到 `caught_up(3)` 后才发 Ready 并等待 `HostChanged`。
6. 用 A 的旧 writer 身份对**同一实际房间**调用持久 Store.Save，明确要求 `ErrStoreFenced`，不接受普通 revision 冲突/超时。B 能查到 A 已确认的请求，原 SDK 成员用保存了实际玩法状态和游标的原席位追齐操作 2、3；B 的新写入获 `committed(4)`，成员实际效果序列为 `1 | 2,3,4`，总分 27。测试驱动不调用二代 Acquire、不重签 Relay 令牌。

边界：这是同机、真 TCP 的进程退出演练，不是多机掉电、NATS 多数派故障、提交前/回执前两个故障点或多语言 SDK 的证明。严格判据以 [DL1 契约](../../../docs/networking/relay-delivery-wire.md) 为准。
