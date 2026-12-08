# 普通房 SH1：三个真实 SDK 与旧客户端同房

在仓库根运行 `python3 internal/relayshortinterop/run.py`。需要与根模块匹配的 Go 和已缓存模块、支持原生 WebSocket 的 Node ≥22、锁文件对应的 `client/ts/node_modules`、.NET 10 SDK 与已缓存的 `NETStandard.Library.Ref`、本地 Git 对象 `bd2c259b8efb0657db18a3b67c31e5dcaad591dc`。另一个工作树已有相同 Node 依赖时，可用 `ROOST_TS_NODE_MODULES=/绝对路径/node_modules` 只读复用。脚本不下载依赖；在本目录的独立 `.run-*` 中重编译、运行并清理。只认可退出码 0 且输出 `INTEROP PASS`。

- **席位**：一个启用 `ShortHeader` 的生产 `service/relay.Server` 和 `service/lobby` HTTP 服务；Go/TCP 房主，TS/WS、C#/TCP、C#/WS 成员，同房另有从固定基线的 `client/relay` 和 `client/wire` 构建的真实旧 Go/TCP 成员。旧二进制从未链接当前 SDK。使用回环临时端口、内存房目录、静态实例广告、测试身份和进程内报告/验权；真实走 HTTP 领普通房票和 `rt1.` 接入。
- **字节证据**：从 Relay 的每条真实 `net.Conn` 记录实际成功读写的字节（WS 已解封装，令牌内容脱敏）。独立切帧，逐字节比对所有业务上下行，不把成功回调当成短头证据。64 B 同档正文在单字节 ID/槽/长度下，RS 为 80 B，SH1 为 68 B；收发两端分别判定。旧席全程不 Offer，广播上下行以及所有控制仍为 RS；每条新连接的 Offer/Accept 都必须是金样字节，并严格在本次 Welcome 之后。
- **应用语义**：逐席比对完整有序回调（通道、flags、消息号、实际来源、正文与次数）。定向 Room 不串席；成员的 Game 即使填第三人作目标也只到房主，房主业务回调再原样转发，最终成员看到的来源是房主。广播不回送自身。
- **重连**：断开 TS 的真实 WS，原 SDK 重新领票并回到原槽。暂缓新连接的 Welcome **之后**的下行，让旧成员先收到 TS 上行的定向 RS 帧，再释放真实 Accept；随后旧→新、新→旧双向流量逐腿核验 80/68 B 的选择。不伪造协商帧。

这里的字节数是 Relay 帧，不含 TCP/IP、TLS 或 WebSocket 封装，不是吞吐量测试。不覆盖 DL1、跨实例接管、真实浏览器、Unity/IL2CPP 或其他 SDK 的掉线恢复。
