# Gate 会话路由 SDK（RS v2，可靠有序 TCP）

`sessroute` 是 Gate、owner、Game 和客户端共用的声明及 PB codec；`gateclient` 是首个 FPS 消费端。业务固定包不套信封。编号是消费工程配置，不是 core 全局保留号；兼容性按完整 profile 判定。此 SDK 不向 Dual/KCP、多 lane 或直连 FPS 发布同一 profile。

- 生成工程使用 `msgid.FreezeSessionRoutes()` 获取全组目录；`dir.FPS()` 取得 FPS 视图，并保留其他组的号码。也可用 `sessroute.ReadFPSManifest(raw)` 读 `protocol/protocol_manifest.json`（不是 C#/TS 消息常量表）。`FreezeDirectory` 为手动接线提供同一校验；传入已经占用的固定业务号。`CheckPayloadBudget` 将最坏 tag 和长度前缀也计入 RS payload 限制。
- `gateclient.Dial(ctx, address, ticket, generation, Config{Catalog: cat, MaxPayload: n})` 对一条 TCP 连接完成登录。`ctx` 的存活时间覆盖整个连接。此 SDK 不创建房或代办业务重连：先用 `Game(id, rawPB)` 发普通 Join、Ready、Start 或 Reconnect，再用 `Access` 私下请求本席授权；请求 IDs、房号、成员 epoch、轮次和 normal/shots 模式来自应用。
- 为**每条连接**保持一个 `Read()` 循环，处理 `GamePacket`、`Installed`、`FrameReceived`、`Closed`、`Fenced` 与 `Rejected`。`Read` 返回非空 error 是传输故障；`Event.Fault` 是本次操作/流故障，不关闭大厅。`Installed` 已发 Ready，**不是**首帧。收到完整基线前 `Handle.Submit` 返回 `ErrNotActive`；成功写出也不代表 owner 采纳。
- 动作、超时和渲染任务捕获事件里的原 `*Handle`。`Submit` 为新动作分配输入序号，`SendInput` 接收已经编号的 53 字节 body 并验证它正好是下一个序号。丢失授权后两者都不会重贴下一局的 tag。`Dispatch(event, apply)` 原子核对帧的原句柄；回调应短且不得回调 SDK。`Handle.Done()` 可取消应用任务，`Status()` 给出退役原因。
- 出错后可在同一 `Client` 上重新 `Access`，`ReplaceAdmission` 传故障授权的 `AdmissionID`；新基线会有独立 FPSR 解码器。不自动重放动作。场景/轮次退出时用 `CancelAccess(seq)` 取消迟到的 Access 安装。物理断线使用**新 Client**和业务重连，不复用旧句柄。长时间只在大厅无流量时，应用可按 Gate 配置调用 `Heartbeat()`；空 ACK 通过 `Read` 交回，CLI 相应命令为 `{"op":"heartbeat"}`。

## 用真实 Gate 做验收

```sh
# ROOST_GATE_TICKET 在环境里提供，不要放到命令行或日志中。
go run ./client/wire/sessroute/cmd/routegate \
  -gate 127.0.0.1:PORT -manifest /path/to/project/protocol/protocol_manifest.json \
  -max-payload 1048583
```

工具仅连接 Gate，不具备安装/撤销授权的特权。按行输入 JSON；保持 stdin 开放以继续接收包，`{"op":"quit"}` 或 EOF 退出。以下是假设业务请求号和轮次的写法，请替换成本工程实际值：

```jsonl
{"op":"game","id":10001,"hex":"0801"}
{"op":"access","room":"1","epoch":"7","round":"1","mode":"normal"}
{"op":"input","handle":1,"input":{"Action":"fire","SeenTick":42,"Aim":{"Z":1}}}
```

`game` 的 `hex` 是生成 PB 的裸字节（不含 RS 头）；`access` 可附加 `"replace":"故障 admissionID"`。等 `installed` 和 `frame` 后再提交新输入；用 `installed` 输出的本地 `handle` 序号，而不是 routeTag。`sent` 仅指 socket 写出，`input` 的 `seq` 是 FPS 输入序号，`game/access` 的 `seq` 是 RS Seq。实际采纳请核对权威端或本席帧，不用发送日志代替。`frame` 同时打印 bodyBytes 与实际 RS 完整包大小 wireBytes。

`go test -race ./client/wire/sessroute/...` 覆盖公共格式、碰撞/预算、混合多组和 TCP 上的句柄、首帧、回绕与同 writer 屏障。真实 Game/Gate/owner 部署验收独立于这套 SDK 回环测试。
