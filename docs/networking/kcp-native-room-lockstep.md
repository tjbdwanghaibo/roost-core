# Gate 原生 KCP 基线与分玩法验收

**传输层负责把字节可靠送达，玩法决定哪些信息需要业务冗余。** Gate Dual 的 Go 端与原生客户端采用 RD05 紧凑编码和原生 KCP 的 ACK/UNA、快速重传与超时重传，不再在传输层复制 UDP 密文、捎带旧 KCP 段或强制每包/每批提前刷 ACK。Hybrid 换路后只续传未被会话层累计确认的块，属于可靠交付而非主动冗余。

## 当前基线与接口变更

| 项目 | Gate KCP 行为 |
| --- | --- |
| 原生 KCP 参数 | Go 与 Native 均为 `NoDelay(1,10,2,0)`：快速模式、协议更新间隔 10 ms、原生快速重传阈值 2、**保留拥塞控制**；收发窗口各 128 段；KCP MTU 1152 B，算上 Dual 认证封装后 UDP 载荷不超过 1200 B。固定的 Go 与 C 核心都会把 1–9 ms 钳位到 10 ms；10 ms 也并非线程调度或单包送达承诺。 |
| 收包确认 | Go 使用本地固定版本的 `Input(..., false)`，Native 使用原生 `ikcp_input`；正常发送刷新、原生确认与定时更新照常推进，无“每包/每批立即刷 ACK”的自定义策略。`NoDelay` 与 `ACKNoDelay` 不是同一个概念。 |
| 会话与线协议 | 经 RH04 握手签名协商 `RC01` 启用 RD05 紧凑消息与记录格式，向后兼容 RD04。实时与大块两条 lane 各自按序去重、累计确认并受对端未读窗口流控；累计前沿优先捎带在反向数据中，稀疏流量按阈值或超时独立反馈。仅双方协商 RM01 的 KCP Hybrid 可从新源恢复同一 Gate Session；TCP 接管与这种换源不是一回事。独立的 QUIC 入口在 TLS 认证后验证新路径，不使用 RH04、RD05 或 RM01 来协商。 |
| 应用层 | Lockstep 的三帧回带、顺序释放与历史追帧保留；Room 的输入序号及每成员基线/增量协议不变，不为 Room 全部消息附加盲目重发。 |

**旧开发版调参接口已彻底移除，不保留兼容壳。**

| 曾使用过的开发版入口 | 迁移方式 |
| --- | --- |
| Go `KCPTuning` 及 Robot/Gate 同名字段 | 删除该类型构造与字段赋值，改用普通拨号/监听；保留旧写法会在编译期报错。 |
| C/C++ `roost_set_kcp_tuning`、`roost_transport_create_with_kcp_tuning`、`roost_get_kcp_stats`、`roost_transport_get_kcp_stats` 及对应 C++ 包装 | 删除调参与专属统计调用；低层使用 `roost_transport_create`，高层照常连接。直接链接或动态查找旧符号的调用方须修改代码并重新构建，不能仅替换动态库。 |
| 工程 YAML 的 `kcp_tuning` 及旧压测策略参数 | 删除整节配置与旧 CLI 选项（包括仅填 `disable_repair: true` 的写法）。生成工程配置校验会直接拒绝未知传输键，不做静默忽略。 |

**线协议兼容边界：** 普通 API 与 RD05/RD04 协商不受移除调参接口影响；发送策略由各端本地决定，仅升级 Gate 不会阻止旧二进制客户端继续发出保护副本。

**适用范围：** 本文针对玩家 Gate Dual KCP 路径，不包括独立装配的 [`framework/sync/nettransport.KCPTransport`](../../framework/sync/nettransport/kcp_transport.go)。后者直接封装上游 `kcp-go.UDPSession`，其既有 `ACKNoDelay` 属于底层传输选项，与 Gate Dual 策略独立，两者配置不应混用。

## 别把开源默认值当作游戏线上参数

| 公开一手资料 | 可以确认什么 | 对本项目有用的部分 |
|---|---|---|
| [KCP 作者的配置说明](https://github.com/skywind3000/kcp/blob/master/README.en.md) | `interval` 是更新周期，`resend` 是依据后到确认触发快速重传的阈值，`nc=1` 禁用拥塞窗口约束。窗口单位是段，不是字节。 | 原生快重传可以保留，不要求另写快 ACK。窗口应按**每条连接**承载的目标吞吐、RTT、MSS 和内存预算选取，不能把全房带宽当成每人的带宽。 |
| [Mirror 的 KcpTransport](https://github.com/MirrorNetworking/Mirror/blob/master/Assets/Mirror/Transports/KCP/KcpTransport.cs) | 公开代码设置 `NoDelay=true`、`Interval=10`、`FastResend=2`、`CongestionWindow=false`、收发窗 4096；收包和发包分游戏循环阶段，批量目标取不可靠通道的最大包尺寸以避免过大的可靠消息挡住后续消息。 | 借鉴更新节奏、短消息合批和队列观测；不照搬 4096 段或关闭拥塞控制。100 条会话同时争用共享下行时，放大窗口不能制造物理带宽。 |
| 已发行游戏 [The Ultimate Game，开发者 v0.6.7.2 更新说明](https://steamcommunity.com/app/1437370/allnews/) | 开发者公开确认 Mirror Network 与 KCP transport 升级，KCP 组件由 v1.14 升至 v1.41。没有公开实际窗口、MTU、快重传阈值或线路设置。 | 这是游戏确实使用 KCP 的证据；上行和下行的线上参数**未知**，不能把 Mirror 仓库当前的默认值写成这款游戏的配置。 |
| [kcptun 客户端源码](https://github.com/xtaci/kcptun/blob/master/client/main.go) | 客户端分别设置 `SetNoDelay`、窗口、MTU、`SetACKNoDelay`；`acknodelay` 是单独的布尔选项。这个客户端是流式隧道，不是帧同步游戏。 | 借鉴把流量、原生重传、窗口和排队分开观察的做法；不引入它的流复用、FEC，也不把吞吐导向的隧道参数当游戏默认。 |
| [Syncthing v0.14.44 配置](https://github.com/syncthing/syncthing/blob/v0.14.44/lib/config/optionsconfiguration.go)与[实际拨号代码](https://github.com/syncthing/syncthing/blob/v0.14.44/lib/connections/kcp_dial.go) | 这份**历史发行版**使用 `SetACKNoDelay(false)`；默认 25 ms 更新、原生快重传关闭、拥塞控制开启、窗口 128/128。[下一版本的发行记录](https://github.com/syncthing/syncthing/releases/tag/v0.14.45)列明移除了 KCP。 | 文件同步对延迟、吞吐与开销的权衡和游戏并不一样。没有跨产品通用的“最优 KCP 参数”。 |

## 分玩法用带宽、判交付

| 场景 | 上行（客户端 → 权威） | 下行（权威 → 客户端） | 不能当作成功的证据 |
|---|---|---|---|
| **Room：上下行都重要** | 按同席、同输入序号测生成→服务器接纳和有效业务回执；区分被新控制状态覆盖的旧输入与一次性边沿。若要给连续移动加业务回带，先定义重复/过期规则，不能让跳跃等动作执行两次。 | 按成员实际解码/应用基线和增量，量权威提交→可见状态的 P95/P99、相邻新状态间隔及最长停顿。优先优化 AOI 相关性、量化和增量大小，不能随意丢单个依赖前基线的增量。 | 服务器发出或 Gate 准入不等于客户端应用；只看输入回执也不能说明下行流畅。 |
| **Lockstep：优先保证下行，仍单查上行** | 区分输入产生、到服、是否进入权威帧和该输入回执。定轨迹实验只能隔离下行负载，不能替代真实输入闭环。 | 实时广播默认“当前＋至多前两帧”，由 `FrameAssembler` 去重按序交付。按**权威帧/操作 × 同时在线席位**验内容、顺序、缺漏；另报全房追齐、各帧提交后 1 秒内交付比例、最慢席停顿。必要时用可靠历史补帧，不能用跳帧冒充完整操作。 | 最大帧号、传输 ACK、业务 ACK、快照安装都不能证明之前每一帧都应用了。 |

### 分玩法调优顺序与验收口径

| 玩法 | 调优顺序 | 验收与淘汰条件 |
| --- | --- | --- |
| Room | 固定成员数、物理 tick、输入序列与视野；分别限制上行、下行，再测双向。上行慢先查客户端排队到权威接纳，下行慢先查每成员出站字节、基线依赖和客户端应用停顿；需要调窗口时保持其余参数不变。 | 对账每席输入与其真实处置，边沿动作只生效一次；逐席核对解码后的状态与对应权威版本。分别报告输入到服、状态提交到应用的 P95/P99、最长无新状态时间及缺失分母。即使 ACK 更快，只要出现额外重复动作、错误状态或缺失增多，就不能判改善。 |
| Lockstep | 固定权威轨迹、帧率、席位和三帧回带深度；先固定上行只改共享下行，再用真实上行输入单独验闭环。下行贴限先看每帧广播字节及队列；有剩余容量才单测原生窗口或快重传阈值。 | 以“应交付权威帧 × 参测席位”为分母，对照每席连续前缀、顺序、操作内容；掉线或未追齐不剔除。分别报截止时全席交齐帧数、提交后 1 秒内交付率及最慢席停顿。对照若靠漏帧、跳帧或重复应用获得更低 P99，不通过。 |

两类试验均应独立建批，登记两端版本、方向、带宽、RTT、丢包、队列、人数及失败场次，同轮交替且每次只改一个变量。交付正确性与延迟分开判定，延迟目标按玩法预算预先约定，**不把 1 秒统计窗口当作两种玩法共同的合格线**。

**如何定位原生 KCP 的限制：**

1. **先看带宽和发包体积。** 当共享下行接近物理带宽上限时，广播载荷本身就会占满出队带宽并堆高队列；应优先减少业务冗余字节、避免跨 MTU 分片或为全房预留带宽余量，而不是先调传输层参数。常规弱网对照环境与口径见[Gate 接入层弱网实测](../performance/gate-dual-weaknet.md)。
2. **有余量却发不满，再看窗口。** 用每连接目标速率 × RTT 估算在途字节，结合有效 MSS、发送窗口、对端接收窗口和实际发送队列判断是否受窗口限制。仅在相同业务轨迹、相同方向速率下做单变量对照；带宽贴限而队列增长时，不先扩窗、压低 RTO 或关闭拥塞控制。
3. **帧晚到与会话超时分开查。** 按 lane 对齐提交 → 下发准入 → 实际写出 → 接收端按序应用；缺少哪一环观测就标注未观察。会话累计确认停滞时，先定位哪一席、哪条 lane、哪个待确认头块受阻，再评估恢复策略；不要由单次上行 ACK 丢失反推下行帧丢失。

## 如何自行验证与已知边界

### 回归验证入口

```sh
# 1. Go 端原生 KCP 确认、RD05 紧凑编码、RH04 协商、双 lane 累计 ACK 与换网恢复（含竞态）
go test -race -count=1 ./infra/network/dualconn ./infra/network/gateway

# 2. 代码生成与配置校验（含拒绝已移除的 kcp_tuning 等未知传输键）
go test -count=1 ./codegen/internal/roost -run 'Test(PlayerDual|GeneratedPlayerDual|GeneratedPlayerRejectsUnknownTransportKeys|RejectUnknownTransportKeys)'

# 3. 真实 Gate 与 C++、.NET、Unity 原生绑定（桌面宿主脚本，不是手机真机测试）
scripts/test-gate-dual.sh  # 原生插件 QUIC=OFF，验证 KCP 互通与 Hybrid 换网
scripts/test-gate-quic.sh  # 原生插件 QUIC=ON，验证 QUIC 接入、换网和错误证书名拒绝

# 4. C/C++ 公共头文件与动态库符号检查（确保旧 KCP 调参/统计符号不再暴露）
python3 client/cpp/tests/public_api.py headers client/cpp/include
```

### 已知边界

- **固定百席 Lockstep 复核入口**：[专用 Linux 测试夹具](../../scripts/qa/lockstep100/README.md)用同一测试二进制、同一权威输入轨迹分别运行 KCP 和 QUIC；[离线逐席复核](../../scripts/qa/lockstep100/verdict/README.md)读取两场各自的原始记录。入口或单元测试存在不等于正式场已通过，更不能当作 Room 成绩。
- **功能回归不等于弱网容量结论**：上述单测与本机互通仅验证收发、协商、换网、背压与接口边界，不代表公网 WAN、百人同房或整形弱网下的最新延迟与吞吐排名。如需复测整形弱网，请按[弱网压测手册](../../scripts/client/weaknet/README.md)在隔离 Linux VM 上执行。
- **慢速嵌入式 TCP 追帧窗口边界**：Lockstep 的慢速嵌入式 TCP 追帧路径（`TestACatchUpOverEmbeddedTCPFollowsTheLinkInsteadOfOverflowingIt`）在链路带宽/吞吐持续远低于产帧速率时，尽管连接仍存活，所需追帧页可能早于当前已被裁剪的历史窗口起点而无法仅靠历史追齐。该路径不经过 Gate KCP，不能拿它归因 KCP 行为，也说明实时三帧广播或正常换网通过并不等价于慢速 TCP 必然追齐，必须配合足够的历史保留窗口与快照恢复策略兜底。

[Gate Dual 传输设计与接入](gateway-dual-transport.md) · [Gate 接入层弱网实测](../performance/gate-dual-weaknet.md) · [Room 服务端输入语义](../../service/physicsroom/service.go) · [Room 增量提交与可靠出站准入](../../wiring/physicsroom/relay.go) · [Lockstep 业务广播编码](../../framework/sync/lockstep/wire.go)。
