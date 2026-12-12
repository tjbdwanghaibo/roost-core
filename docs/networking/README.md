# 网络与接入

本分区介绍客户端业务协议、自身状态同步、嵌入 TCP、独立 Gate、WebSocket 与 Dual 混合传输，以及大厅（Lobby）和转发（Relay）服务。独立 Gate 可增开 Dual 端口，让玩家在同一逻辑会话使用 TCP 和 KCP/UDP；[MOBA 原房间 KCP](../genres/moba.md) 是另一条路径，不经过这个入口。

## 接入模式选型

```mermaid
flowchart TD
    Q1{"服务端是否运行权威玩法？"}
    Q1 -->|"是（MMO / SLG / 养成 / 房间服）"| Q2{"初期单服开发，还是需要独立网关 / 弱网优化？"}
    Q1 -->|"否（房主即 Host 的开房间联机）"| LR["Lobby + Relay<br/>大厅发现 + 帧转发与房主迁移"]
    Q2 -->|"初期快速起服"| Emb["嵌入 Game TCP / WebSocket<br/>进程少，零额外转发跳数"]
    Q2 -->|"线上隔离连接 / 水平扩展"| Gate["独立 Gate（经 Core NATS 路由）<br/>支持 TCP / WebSocket"]
    Gate -->|"动作 / 物理 / 移动弱网场景"| Dual["可选 Gate Dual<br/>KCP + TCP，同会话续传"]
```

| 场景需求 | 推荐方案 | 参考文档 |
| --- | --- | --- |
| 快速编写第一条客户端协议与自身状态推送 | Controller + 生成 Sender + `self_sync` | [处理玩家协议](player-access.md) |
| 中小规模或本机开发，减少进程数 | 嵌入 Game 的 TCP / WebSocket | [Gate 与 Game 接入](gateway.md) |
| 隔离客户端长连接、支撑多 Game 进程与广播 | 独立 Gate 进程 | [Gate 与 Game 接入](gateway.md) · [独立 Gate：实现契约](gateway-implementation.md) |
| 移动端玩家换网后，希望保留登录与在途请求 | Gate Dual Hybrid（TCP + KCP），两端协商 RM01，恢复回原 Gate | [Gate Dual 传输设计与接入](gateway-dual-transport.md) · [Gate 原生 KCP 基线与分玩法验收](kcp-native-room-lockstep.md) |
| 排查高延迟、做客户端校时、插值与输入预测 | 延迟诊断 + 服务端时间估计 + 发送限流 | [网络体验优化](network-experience.md) |
| 连接要和 Game 之外的受信进程（如 FPS 权威世界）直接交换高频帧 | 独立 Gate 会话路由（手工装配） | [会话路由](gateway-implementation.md#11-会话路由) · [wiring/fpsroute](../../wiring/fpsroute/README.md) |
| 房主客户端承载逻辑，服务端只管建房与转发 | Lobby 大厅服 + Relay 转发服 | [大厅服 lobby](lobby.md) · [转发服 relay](relay.md) |

## 文档目录

| 文档 | 核心内容 |
| --- | --- |
| [处理玩家协议](player-access.md) | 定义 PB 协议、在 Controller 中提取鉴权身份、调用 Nest 与启用 `self_sync` 推送 |
| [Gate 与 Game 接入](gateway.md) | 嵌入 TCP 与独立 Gate 的接入步骤、协议分发链路及切换校验方法 |
| [独立 Gate：实现契约](gateway-implementation.md) | 独立 Gate 的 Session Binding、NATS 内部通道、单向下行与丢尾检测、广播、资源上限、停机排空规则，以及可选的会话路由 |
| [Gate Dual 传输设计与接入](gateway-dual-transport.md) | TCP 与原生 KCP、实时和大块分流、Hybrid 接管与 RM01 换网保留 Session 的条件 |
| [Gate 原生 KCP 基线与分玩法验收](kcp-native-room-lockstep.md) | 原生 KCP 固定基线、旧调参接口移除迁移、开源参数辨析与 Room / Lockstep 验收方法 |
| [网络体验：时间、调度、预测与诊断](network-experience.md) | 延迟分段诊断、服务端时钟估计、表现插值、单连接同步限速与客户端输入预测 |
| [大厅服 lobby](lobby.md) | 无玩法房间的创建、列表检索、准入校验与转发令牌签发 |
| [转发服 relay](relay.md) | 房主与成员间的数据帧转发、心跳检测以及房主掉线后的自动交接 |
| [房主中转与成员定向中继](relay-routing-modes.md) | 房主管房下的消息选路、普通房定向中继边界以及可选 SH1 定向短头按连接协商与接入（性能数据见 [Relay 百人房性能对照](../performance/relay-routing-short-header.md)） |
| [可选的 30/60 Hz 房间时钟 FC1](relay-optional-frame-sync.md) | 普通房与 DL1 session 的显式接入、消息选路、重连及校准；对照[同载荷实测](../performance/relay-absolute-pose.md)。 |
| [普通房主制 Relay：成员重连与换主](relay-hosted-recovery.md) | 成员可见快照与候选本地的连续结果；缺少结果时从最近可用状态继续，不承诺零丢失 |
| [Relay DL1 交付](relay-delivery.md) | 可选的会话/可接管房：广播、逐席操作、状态覆盖与慢席隔离；[SDK 接入](relay-delivery-examples.md) · [故障验收与上线边界](relay-delivery-acceptance.md) |

## 演进与排查要点

- **零改业务切换独立 Gate**：项目初期用嵌入 TCP 快速迭代；上线前按 [Gate 与 Game 接入](gateway.md) 拆出独立 Gate 进程，业务 Controller 与 Nest handler 无需改写。
- **Web 浏览器与 Unity WebGL**：使用 WebSocket 接入时，IPv6 主机需写成带方括号的标准形式（如 `ws://[2001:db8::1]:7080/ws`），并在 `portal` / `login` 中显式配置 `ws_addr`。
- **开启 Dual 弱网传输**：服务端 Gate、native 插件与 C# 客户端必须同版本构建，并在启动前通过 `--check-config` 校验 `max_buffered_bytes` 与通道容量配置。

客户端侧的 RS v2 封包规范以及 C# / Unity / WebGL / TypeScript / C++ SDK 接入代码，见 [客户端协议与 SDK 手册](../../client/README.md)。
