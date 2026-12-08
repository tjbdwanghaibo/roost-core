# Relay 负载：真实回环验收

在仓库根目录运行。需要 Unix（使用进程信号）、Go，以及 PATH 中的 `etcd`、`redis-server`、`redis-cli`（Redis 6 或更新，需 ACL）和 `nats-server`。显式选择本测试而缺少依赖时会失败，不会 SKIP。测试自起单节点 etcd、独立 Redis、独立 NATS 和 Relay 子进程，在临时目录用 `127.0.0.1` 动态端口，不接受外部依赖地址，不需要镜像或预先布署的服务。

```sh
go test -mod=readonly -tags relayloadinterop -count=1 -timeout 120s -v ./wiring/integration/relayloadinterop
go test -mod=readonly -tags relayloadinterop -race -count=1 -timeout 120s -v ./wiring/integration/relayloadinterop
```

`TestLeaseScopedRelayLoad` 在两个普通 TCP Relay 和一个 Lobby 上检查：

- 从正式 Lobby 的 `POST /rooms` 取房主票，在票据给出的地址连 TCP、用票握手收到 Welcome。Relay 向真实 NATS 上的 Lobby 验权；Redis 房间目录、实际房间计数与广告使用生产 Mod/Server。读原始 etcd KV，并比较房间数从 0 到 2 前后的完整 KV（含字节值、租约和 `ModRevision`），断言无 `rooms` 字段。`ModRevision` 比的是这个广告键，不是集群全局版本。
- 两实例接入能力相同，实际 `relay-a=2、relay-z=1` 时，HTTP 票据选名字较大的 `relay-z`。只暂停指定 Relay 写 Redis 脚本的权限，等观察样本自然到期，不删除广告：`a` 未知、`z` 已知零时选 `z`；都未知时按名选 `a`，并用新票再次完成真实握手。
- 正常退出后广告已撤，不能再获选；同名新进程的租约不同。故意用旧租约写入值 41，同时使新租约尚无样本：直接读 Redis 与 `EtcdRelays` 分别确认旧值仍在、新值未知；恢复写权限后新进程自己报告零。另对有三个真实房间的 `a` 注入 SIGKILL，无优雅停机，等待广告与 Redis 样本分别到期，下一张票选余下实例。
- Redis 正常时短暂暂停 etcd：目录读取和正式 `Service.CreateRoom` 都返回上游超时，不给端点或票据；恢复后目录重新可读。随后终止 Redis 并撤销存活 Relay 的当前 etcd 租约：Redis 不恢复，Relay 仍能重新登记，`EtcdRelays` 读到新租约的同一端点、负载未知，端口可拨通。

**边界**：游戏账号校验器是固定测试账号；不是生成项目二进制、真实账号服务或整套 App 启停验收。缺样本时的建房和握手保持了真实 Redis 房间目录；整个 Redis 进程停止后的保证仅限目录/端点，不代表可写房间或通过准入。覆盖普通 TCP、单机回环；不代表 WS、DL1、Redis Cluster、跨机或长稳验收。故障段的 etcd deadline、Redis 拒连是预期注入结果。
