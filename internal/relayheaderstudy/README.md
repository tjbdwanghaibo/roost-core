# 普通 Relay 定向数据：外层短头离线编码对照

本目录保留 SH1 外层短头的离线字节对照与编解码微基准测试，用于核对不同字段宽度与载荷大小下的帧长变化和单帧编解码开销。生产环境的启用方式、按连接协商规则、混房边界与三端 SDK 配置见 [房主中转与成员定向中继](../../docs/networking/relay-routing-modes.md)，真实五席跨语言互通回归见 [relayshortinterop](../relayshortinterop/README.md)。

## 字节对照（RS 16 B 固定头 vs SH1 4–14 B 变长头）

- **对照组（RS v2）**：[`wire.EncodeRelay` / `ReadRelay`](../../client/wire/relay.go)，固定 16 B 头（`52 53 02 | flags:u8 | msgID:u32be | slot:u32be | N:u32be | body[N]`）。
- **SH1 短头**：`flags:u8 | msgID:uvar32 | slot:uvar32 | N:uvar | body[N]`，采用最短无符号 LEB128 编码；首字节直接复用普通定向数据帧的合法 `flags`（Game `0x08..0x0d` 或 Room `0x10..0x15`），槽位非零，正文上限 64 KiB（受连接普通载荷上限约束）。

前两行字段取自[既有金样](../../client/spec/relay-packets.json)，后两行取自 [Go SDK 单测](../../client/relay/client_test.go)，`route-room-64` 为 64 B 定向 Room 对照帧，其余为边界宽度合成样本（均为离线编码字节数，不含传输层与协商帧）：

| 样本 | ID / 槽 | 正文 B | 头 B（RS / SH1） | 整帧 B（RS / SH1） | 省 B |
| --- | ---: | ---: | ---: | ---: | ---: |
| 金样 `game_to_host` | 101 / 3 | 2 | 16 / 4 | 18 / 6 | 12 |
| 金样 `game_host_to_slot` | 202 / 3 | 1 | 16 / 5 | 17 / 6 | 11 |
| SDK 定向 `state` | 202 / 2 | 5 | 16 / 5 | 21 / 10 | 11 |
| SDK 定向 `psst` | 7 / 3 | 4 | 16 / 4 | 20 / 8 | 12 |
| 路由对照 `route-room-64` | 101 / 3 | 64 | 16 / 4 | 80 / 68 | 12 |
| 空正文 | 0 / 1 | 0 | 16 / 4 | 16 / 4 | 12 |
| 单字节末端 | 127 / 127 | 127 | 16 / 4 | 143 / 131 | 12 |
| 两字节起点 | 128 / 128 | 128 | 16 / 7 | 144 / 135 | 9 |
| 中等正文 | 16383 / 128 | 1200 | 16 / 7 | 1216 / 1207 | 9 |
| 三字节起点 | 16384 / 16384 | 16384 | 16 / 10 | 16400 / 16394 | 6 |
| 上界 | 4294967295 / 4294967295 | 65536 | 16 / 14 | 65552 / 65550 | 2 |

## 单帧编解码微基准参考

环境：Go 1.27.3、darwin/arm64（Apple M5）、单核 100 ms × 3 轮中位数（RS / SH1）：

| 样本 | encode ns/op | decode ns/op | encode allocs/op | decode allocs/op |
| --- | ---: | ---: | ---: | ---: |
| 金样 202/3、1 B | 27.31 / 14.57 | 50.15 / 46.26 | 2 / 1 | 3 / 2 |
| 1200 B | 99.89 / 94.67 | 154.1 / 150.0 | 2 / 2 | 3 / 2 |
| 上界 64 KiB | 2918 / 2963 | 3201 / 3108 | 2 / 2 | 3 / 2 |

## 复跑命令

在仓库根目录执行（无需外部服务）：

```sh
GOWORK=off go test -count=1 -v ./internal/relayheaderstudy
GOWORK=off go test -run='^$' -bench=BenchmarkFrame -benchmem -benchtime=100ms -count=3 -cpu=1 ./internal/relayheaderstudy
```
