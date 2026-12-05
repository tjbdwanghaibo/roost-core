# DL1 真 SDK，单一对端的 TCP / WebSocket 互通

从仓库根运行：

```sh
python3 internal/relaydeliveryinterop/run.py --work "${TMPDIR:-/tmp}/dl1-sdk-interop"
```

需要本机 Go（符合根模块的版本）、Node ≥22、`client/ts/node_modules` 中匹配锁文件的 TypeScript、.NET 10 SDK 及 .NET Standard 2.1 引用包。为使运行不依赖外网，使用已有 Go 模块和 NuGet 缓存；如 SDK 未内置 `NETStandard.Library.Ref`，先在本机正常还原一次 `Roost.Client.Relay`。旧版对照需要本地 Git 对象 `00aa3eab65bdcd3874e04eb9121ea1fe7681d66d`。`--work` 必须是专用临时目录；构建与 JSONL 观测留在此目录，不往生产代码、SDK 工程、用户配置、Redis 或外部消息总线写入数据。

- **真实部分**：Go `service/lobby` 的 HTTP 处理器、签票和实时入场验权；一个正式 `service/relay.Server`，同时通过原生 TCP 与 `wsconn` 接入；当前的 Go、编译自本仓源码的 TS 和 C# Relay/Lobby SDK。Go 房主、Go/TCP、TS/WS、C#/TCP、C#/WS 共享同一房间、实例身份和代次。TS 在 Node 的 WebSocket 实现上运行；C# 用 .NET 桌面运行时和正式 TCP / WS 传输。
- **测试依赖**：仅回环地址，测试游戏账号，静态服务发现，进程内转送报告/入场请求，Lobby 的内存房间目录。关闭某个已接受的连接制造掉线，绝不改变或生成该连接上的任何交付帧。
- **判断**：普通房保留真实旧 Go SDK 的建房和收 Welcome；严格房由少能力的旧 Lobby 请求得到 `409/delivery_mismatch`，并另用有效的严格票据验证旧客户端原有的首帧被 Relay `Closed{token_rejected}` 拒绝。TS 与 C# 的意图到达 Go 房主，核对正文及服务端绑定的发起席位。新 SDK 的入场、同席重连、应用账本和应用得到的实际位置分别核对，不能拿调用返回或传输层完成作为通过。
- **轨迹**：先在所有席上应用两次事件、12 个可替换状态版本的末值，再让 TS 与两个 C# 席掉线，房主提交事件 3/4，Go 快席仍正常应用。回原席补齐后继续实时事件 5；另让 Go 成员掉线跨过事件 6，再所有席应用事件 7。逐席断言流、请求 ID、业务 ID、正文、连续游标和精确次数；最后一个位置版本必须是 12，但不要求任何固定中间帧数。最后四席均离线时产生一条此前从未出现的流，发送方不再发消息；重新接入后，要求不凭游戏预告流名也能应用并收到该流的 `caught_up`。另让四席离线时再提交主流的 8–27；首次分页末序为 23，后续 `caught_up(27)`。逐席核对最初到最后的 27 笔操作，各只生效一次。

只有 `INTEROP PASS` 且进程返回 0 才表示运行时的全部场景通过。`--build all` 仅编译，不算互通；`--build go|ts|cs|legacy` 可定位单个工具链错误。`--run-built` 仅适用于诊断，以前一次编译物运行；代码变化后应重新运行上面的默认命令。

范围是 `session` 房正常联网与连接丢失，不代表跨 Relay 进程接管、真实部署的 Redis / NATS、压测、真实浏览器或 Unity/IL2CPP 的证据。该门禁与 SDK 自己的金样、假对端和独立服务组件测试不同。
