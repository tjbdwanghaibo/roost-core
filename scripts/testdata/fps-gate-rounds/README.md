# Generated Room + Gate TCP + FPS owners A/B

从仓库根目录运行 `scripts/test-fps-gate-rounds.sh`。需要 Go、本机模块缓存、protoc、Python 3 和 `nats-server`；输出默认写入 `ROOST_FPS_ROUNDS_OUTPUT_PARENT`（未设时为 `${TMPDIR:-/tmp}`）下新建的临时目录。脚本不读共享 broker 地址，不访问 Unity 或已运行的集群，不下载依赖。它从本检出构建 `roost`，生成新的消费者，安装 Room/Bag，按实际 `protocol_manifest.json` 协商 FPS 契约。生成工程、二进制、构建信息和 `check.log` 均留在脚本打印的运行目录。

**哪一条是全链：** `TestGeneratedGateFPSRounds`。Go Gate SDK 与 Gate 是真实 TCP；Gate 与 GameIngress 经一个新启的普通 NATS，Game/Gate/A/B 的路由适配器经另一个带逐角色 ACL 的新 NATS。Gate、GameIngress 和两个独立 FPS Host 是同一测试进程内的实例；没有把同机角色叫作跨机服务。票据与部署目录为固定测试输入；Room 与 Player 是生成的实体、真实 Nest handler 和内存测试提交器，不证明 Mongo 落盘。每局加载独立的 authority-lane fixture 与导航，`FinishRun` 由可信测试宿主结算。

- 同一 Gate socket：Room Ready/Start/Access 开 A、收 A，再开 B。两局第一个 FPSInput 的内层字节逐字节相同；检查 owner 接收记录、SDK 解码的位置和速度变化，以及帧体 SHA-256 对应原 owner 收到的 Grant/席位/Binding；不把写 socket 或入队当作世界采纳。每次 BagDiscard 比对原生 PB、Game 分发计数、Player 背包实际余额。重复 Access 保留活跃句柄。
- B 局在测试 owner 处跳过一个已编号的普通下行帧；后继帧经真实 NATS 到达 Gate，先观测到 Gate 主动关闭旧 TCP（超时不算），再另取票据登录；经生成 RoomReconnect 恢复原席位，重新 Access。验证新绑定从 tag 1 开始、同一世界的完整基线、旧水位和新动作的反向位移。通过已认证的 fabric 重交旧绑定输入与旧帧，要求旧输入被拒、新句柄只收到正确授权的帧。默认单向下行可本地发布旧帧，不能把 Publish 成功当 Gate 接纳或要求远端逐帧答错；有界预留也可在本地提前拒绝失效授权。条件替换在同一绑定重建基线，重试旧 admission 的恢复请求只返回胜出的健康句柄。
- `TestGeneratedGateGameReconnect` 单独验证无 FPS 路由时的固定 Game/Room/Bag 接入，不计作 FPS 验收。

**采样口径：** `check.log` 给每条 FPS 客户端连接实际写入与读出的应用字节（含认证、控制及 RS 16 B 头，不含 TCP/IP 头或重传）。每条连接另取 100 个连续、已解码且对上 owner 输出的普通帧；记录同机 `SourceUnixNano` 至本帧最后一次 `net.Conn.Read` 返回的时间，P50/P99 用最近秩。只是单玩家功能样本，不是吞吐、容量、多机尾延迟或 Unity 成绩。

一次本机完整参考运行（两项 PASS，零跳过）：

| 连接 | 客户端写 / 读 B（整个连接） | 采样流 | 帧数 | P50 / P99 | 100 帧合计 body / routed PB / RS B |
|---|---:|---|---:|---:|---:|
| 首登，同连接 A → B | 826 / 12041 | A | 100 | 299 µs / 2.186 ms | 7922 / 8322 / 9922 |
| 在 B 重登 | 568 / 11613 | B | 100 | 291 µs / 1.238 ms | 7922 / 8322 / 9922 |

该次正常切局无 Fence/Ack。实际输入为 53 B 内层、57 B 信封、73 B RS；此处使用短号 1/2，并未强制回绕或测 tag 127/128/16383。慢席、故障注入、跨机以及容量测试不在本脚本内。
