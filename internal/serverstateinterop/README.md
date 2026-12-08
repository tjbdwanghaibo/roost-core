# 区服状态：生成工程回环验收（01–11）

在仓库根执行 `ruby internal/serverstateinterop/run.rb`。需要 Ruby 标准库、Go（本地模块缓存已齐）、`etcd`、`etcdctl`、`redis-server`、`nats-server`（带 JetStream）、`mongod`、`mongosh`。仅在临时目录生成 `game-demo` 并 `roost add lobby`；Go replace 指向**当前检出**。先编译，再启动独占的回环依赖与两个 account/Portal、Lobby、global、activity、match 和两个 game。不要传入现有数据库地址。退出或收到 INT/TERM 时只关闭本次子进程，回收该目录；结果打印到标准输出。

- `accountctl -config` 登记 999、1000、1002→1000 和异服务过滤对照服。查 etcd 卡片、索引无租约；以 Portal 真票据访问 Lobby 的 `/rooms`，区分服务与区服。
- 在无人连接时先等两个 game 的真实心跳都报告已知 0。随后保持同一条认证 TCP 连接，对比 periodic/live Portal，并运行生成的 `accountctl -config periodic.yaml population -mode live -game sidcheck -sids 1000,1002`：必须返回两行绑定角色（1000=1，1002=0），且在线只有一行（1000=1）。核对前后周期样本的精确时间戳，排除悄悄跨过心跳。测试主动刷新，也测试 account 定时器。人口策略必须能推荐**较小服号**；老号回原角色。维护关口检查真实握手，而非把拿到票据当作已准入。
- 崩溃一台 game，实等 etcd endpoint 自然到期；正常停止另一台，核对在 TTL 之前撤销。两种 Portal 核对静态 TCP/WS 地址、永久标签、临时/派生标签移除、`load_known=false`，以及别名的承载服。

只验本机新部署、真实 TCP 会话及 WS **地址选择**；不等同于真实 WebSocket 握手、历史库迁移、Redis Cluster、生产 ACL、多人并发压测或 Gate/Relay 转发验收。`player.go` 是外部 TCP 客户端，不直接修改数据库、不替代游戏服务。