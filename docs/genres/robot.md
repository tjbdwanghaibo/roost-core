# Robot 压测与功能验收手册

`robot/` 是框架内置的协议级客户端机器人框架：它直接通过 RS v2（TCP / Gate Dual）建立真实连接，按声明式或代码场景完成登录、业务请求、Sync 推送等待与最终数据校验，并输出结构化 JSON / Markdown 压测报告。无论是功能 Smoke、接口容量摸底、长稳演练，还是批量跑通 13 类玩法示例，都可以直接复用这套工具链。

## 1. 架构与最快上手

```mermaid
flowchart LR
    T[transport\nplayer-tcp / player-dual] --> S[session\nRS v2 关联表 / CallChecked / 推送路由]
    S --> A[action & scenario\nPB Registry / 步骤与分组 / SyncProbe]
    A --> R[runner\npool / arrival-rate / looping]
    R --> L[loadtest Manager\n门槛判定 / 流量与步骤报告]
```

在生成的 `game-demo` 工程中可直接运行自带的 `cmd/loadtest`：

```bash
# 功能 smoke：20 个机器人，每秒增加 2 个，导出 smoke.json
go run ./cmd/loadtest -count 20 -ramp-step 2 -ramp-interval 1s -report smoke.json

# 容量压测：每秒到达 10 个新场景，上限 100 并发，持续 1 分钟（默认开启 drop_rate=0 门槛）
go run ./cmd/loadtest -executor arrival-rate -rate 10 -max-concurrent 100 -duration 1m -seed 42 -report capacity.json
```

> 默认复合场景包含匹配等待、Saga 与战斗，衡量的是整条端到端链路而非单一 Nest 消息的纯吞吐；评估具体玩法的稳态容量时，应编写对应业务 Scenario。业务工程请直接引用 `robot/`，不要复制 demo 连接代码，也不要拿直调 Nest 的单元测试冒充网络压测。

## 2. 协议表与网络接入

### 注册生成的业务协议表

只要工程定义了业务 PB，`roost generate` 会自动生成 `loadtest/protocol/registry_gen.go`（含消息 ID 与逐消息编解码器）：

1. 创建空注册表：`reg := protocol.NewRegistry(nil)`。
2. 调用生成方法 `RegisterDefaults(reg)` 载入标准 PB 编解码器。
3. 使用 `action.RegisterCall` 注册业务调用，自动复用已注册编解码器。

### 接入嵌入 TCP、独立 Gate 与 Dual

- **TCP / 独立 Gate**：统一使用 `transport.PlayerTCPType`（`player-tcp`，走公共 RS v2 线协议）。握手首包必须每次调用 `transport.AuthPacket(token)` 生成——每次调用都会递增连接代号（`NextConnectionGeneration`），供 Game 识别换 Gate 时迟到的旧握手，**切勿缓存同一个首包跨重连复用**（协议细节见 [客户端手册](../../client/README.md) 与 [Gate 与 Game 接入](../networking/gateway.md)）。
- **Gate Dual（TCP + KCP/UDP）**：使用 `transport.PlayerDualType` 与 `transport.DialPlayerDual`，并在 Runner 中调用 `robot.RegisterPlayerDualDialer` 注册。通过 `Config.Dual.ServerPublicKey` 固定服务端公钥，`Mode` 可选 `dualconn.TCP` / `UDP` / `Hybrid`（默认 Hybrid）。Hybrid 发生 UDP → TCP 接管时对 Robot 透明，不触发业务重连。配置示例见 [双链路手册](../networking/gateway-dual-transport.md) 与 `scripts/test-gate-dual.sh`。
- **连接安全边界**：推送帧带 `FlagPush` 不会与同序号请求冲突；请求写出后超时仅释放关联并丢弃迟到响应，发送阶段超时则主动关闭连接防半帧污染；请求关联表达到 4096 条或线序列耗尽时连接自动关闭。

## 3. 编写场景、选择口径与观测 Sync 延迟

### 三类测试口径

| 测试目标 | 推荐执行器与配置 | 关键要点 |
| --- | --- | --- |
| 功能 Smoke | `pool`：固定人数与种子，覆盖登录、核心闭环、Sync/Lockstep、重连与最终数据断言 | 必须校验落库或权威视图结果，不能只看请求返回成功 |
| 容量测试 | `arrival-rate`：固定场景到达率与显式 `MaxConcurrent`，逐档递增 | `rate` 是每秒新场景数，不同于单消息 TPS 或 Nest TPS；默认卡 `drop_rate=0` 防压测端欠载 |
| 长稳测试 | 单个长连接场景内 `Loop` 驱动业务，或分阶段负载持续运行 | `looping` 执行器每轮重建会话重新登录；反复重放同一幂等回执不算有效写入负载 |

### 关键编写规范

- **区分协议成功与业务拒绝**：业务调用优先用 `session.CallChecked` 并传入结果校验函数——返回 `session.ErrRejected` 计入 `rejected`，其他错误计入 `errors`；纯 `Call` 只判断协议层收发成功。
- **步骤计时与步骤组**：YAML 顶层步骤自动计时，可在顶层加 `group: <组名>` 分组；Go 代码场景使用 `scenario.Step(name, node)` 或 `scenario.StepInGroup(group, name, node)`。例如 `game-demo` 将 Saga 轮询标为 `saga` 组，默认 `-max-p95` 校验 `p95_excluding:saga`（传 `-p95-exclude-group ''` 可改回校验整场景 `p95`）。
- **观测 Sync 端到端延迟（`SyncProbe`）**：每次运行新建 `robot.NewSyncProbe(maxPending)` 并通过 `runner.WithSyncProbe(probe)` 注入（不可跨 Runner 复用）。发请求前调 `Expect(key, time.Now(), timeout)`，收到并应用同步后调 `Observe(key, appliedAt)`，断线调 `CancelConnection`。`Connection` 须在整次运行内全局唯一（重连换新号），起点与终点必须在同一时钟域；服务端多 setter 改动可能合并成一帧，版本号跳跃不代表丢包。
- **Runner 生命周期**：单个 Runner 实例只能运行一次；身份分配失败或主动 `Stop` 时会取消在途请求并等待退出，被取消场景单独计入 `canceled` 而不算成功。

## 4. 运行 13 类玩法验收与业务 Robot

一条命令批量生成全部 13 类玩法工程，并用自定义 Go module 重新生成、执行 `build`/`vet`/`roost id check`/`roost generate --check` 及带 `-race` 的全量离线场景：

```bash
python3 scripts/test-genres-generated.py --out /tmp/roost-genres-acceptance
```

输出目录必须为空/不存在，脚本在其中保留各工程源码、日志与 JSON 汇总，不会隐式开启 REAL 模式。

### 13 类玩法 Robot 覆盖清单

| 玩法 | 目录名 | Robot 端到端核心链路 |
| --- | --- | --- |
| SLG | `slg` | 建造、研究、服务端完成建造与行军、重试防重扣 |
| MOBA | `moba` | 真实 KCP 丢帧追帧至基地摧毁、服务端幂等结算与 `BattleResult` 下发 |
| MMORPG | `mmorpg` | 双方转账、野外击杀拾取、任务奖励单次到账 |
| 卡牌 RPG | `card-rpg` | 抽卡、开战、服务端敌方回合、胜利领奖与重连重试 |
| 塔防 | `tower-defense` | 四人建塔准备、服务端推进三波、全员领奖与重试 |
| 生存撤离 | `survival-extraction` | 移动采集、返回撤离、封存清单、兑付与重试 |
| 合成休闲 | `merge-casual` | 移动、合成、出售经济闭环与重试 |
| 放置模拟 | `idle-sim` | 双工坊生产、推进时间、收取与订单结算重试 |
| 自走棋 | `auto-chess` | 买卖棋子、推进至终局、八席按排名领奖与重试 |
| 派对房间 | `party-room` | 抢星、期限结算、双方领奖与重试 |
| 回合 PvP | `turn-pvp` | 双人交替攻击至终局、终态与局外人拒绝、重连重试 |
| 合作 Roguelike | `coop-roguelike` | 双人投票通关三关、各自领奖、重连重放与重复领奖拒绝 |
| 异步社交经营 | `social-sim` | 种植、好友帮助、提前/越权收获拒绝、到期收获与重试 |

### 按类别接入与独立运行

- **九类状态玩法**（`slg`、`mmorpg`、`card-rpg`、`tower-defense`、`survival-extraction`、`merge-casual`、`idle-sim`、`auto-chess`、`party-room`）：在最终 `roost generate` 前通过 `python3 scripts/testdata/robot-common/install.py <repo> <project> <genre>` 安装业务 PB、Dispatcher 与 `cmd/robot`（各玩法生成脚本已自动包含）。运行方式：
  ```bash
  ROOST_ROBOT_TICKET="<token>" go run ./cmd/robot -steps steps.json -endpoint 127.0.0.1:7000
  ```
- **MOBA（帧同步）**：复用公共 `robot.LockstepBot`（`loadtest.NewBattleBot` + `BattleSink`），走 KCP 帧协议而不经过 `session.Call`；端到端测试 `TestMOBAKCPRobotMatchSettlementAndClientResult` 验证丢弃 6 帧后经可靠通道追帧、参考摘要一致以及幂等结算回执。
- **合作 Roguelike（双人整局）**：`cmd/robot` 默认拉起双客户端跑完三关与领奖，并通过 `CoopView` PB 核对权威视图与成员隔离：
  ```bash
  ROOST_ROBOT_TICKET="<t1>" ROOST_ROBOT_PEER_TICKET="<t2>" \
    go run ./cmd/robot -endpoint 127.0.0.1:7000 -room <新房号> -epoch <代际> -peer-epoch <队友代际> -timeout 30s
  ```
- **game-demo `turn` 场景**：运行 `bash scripts/test-demo-turn.sh`，依次验证 `demo`、`alliance_offline_join`、`turn` 三个登录建房场景并追加一轮独立 Gate 联调。

## 5. 真实 Gate 混合负载与本地校验

### 真实 Gate 混合负载脚本

`scripts/perf/gate-mixed.sh` 压测完整真实链路（account / Redis / NATS → TCP Gate → PB / Nest → strict WAL / Mongo → PB EntitySync + 10Hz 心跳与 5% 写修改），需先准备隔离依赖（脚本不会启停外部服务）：

```bash
export ROOST_DATAENGINE_IT_MONGO_URI="mongodb://..."
export ROOST_DATAENGINE_IT_REDIS_ADDR="127.0.0.1:6379"
export ROOST_DATAENGINE_IT_NATS_URL="nats://127.0.0.1:4222"
ROOST_GATE_LOAD_SECONDS=30 ROOST_GATE_LOAD_RATE=100 bash scripts/perf/gate-mixed.sh
```

| 环境变量 | 说明 | 默认值 |
| --- | --- | --- |
| `ROOST_GATE_LOAD_SECONDS` | 持续时长（秒，3..120） | `30` |
| `ROOST_GATE_LOAD_RATE` | 目标速率（请求/秒，1..10000） | `100` |
| `ROOST_PERF_CPU` | `GOMAXPROCS`（0 为不限） | `0` |
| `ROOST_PERF_LABEL` | 输出目录名（仅字母/数字/`_`/`-`，已存在则退出） | 时间戳 |

报告按 `drop_reasons` 拆解所有丢拍原因（优先级：`client_beat_lag` 压测端醒晚 → `deadline_expired` 请求超时 → `admission_reject` Nest 准入拒绝 → `heartbeat_skipped_beat` 心跳跳拍 → `slow_round_trip` 普通慢往返），并保留前 256 条 `drop_events` 与 `load_timers`（Nest / WAL fsync / Gate 分发均值）。当前脚本聚焦单账号与共享 World 的持久化热点诊断，非大并发 MMO 容量测试。

### 其他专项脚本与本地检查

```bash
# Sync 业务基准（验证 pusher 契约与 PB DAO 解码）
bash scripts/perf/sync-business.sh

# MMORPG 三进程真实 WAL/Mongo 崩溃恢复
ROOST_MMORPG_REAL=1 ROOST_MMORPG_KEEP=1 bash scripts/test-mmorpg-generated.sh

# Robot 包与代码生成回归
go test -race ./robot/... && go vet ./robot/...
go test ./codegen/internal/roost -run '^TestDemoTemplateGeneratesABuildableWritePath$'
```

原生 C# / C++ 客户端与真实账号、Gate、存储的联合测试见 [Gate 与 Game 接入](../networking/gateway.md)。

## 6. 读懂压测报告与门槛

| 报告段 | 核心字段 | 解读口径与注意事项 |
| --- | --- | --- |
| 场景计数 | `scheduled`、`started`、`dropped_capacity`、`dropped_schedule`、`launch_failed`、`success`/`failure`/`canceled`、`error_rate`、`drop_rate` | 排空后 `scheduled = started + 三项未启动`；过期槽不补发突发流量；`error_rate` 分母为已完成场景，`drop_rate` 分母为 `scheduled` |
| 门槛指标 | `error_rate`、`drop_rate`、`p50`/`p90`/`p95`/`p99`、`p95_excluding:<组>` | 零样本一律判失败；`quantiles_ms` 保留小数毫秒；`_excluding` 只剔除指定组耗时，组内失败仍计入 `error_rate` |
| 请求与延迟 | `requests.messages`（`started`/`sent`/`completed`/`ok`/`rejected`/`timeout`/`canceled`/`errors`/`inflight`）、`request_ok_per_second` | 延迟为全链路（含解码与业务校验），采用约 9% 步进指数桶取上界（最多 256 常规系列 + 32 条最慢样本）；`request_ok_per_second` 分母含登录与等待 |
| 流量统计 | `traffic.socket_read_bytes`、`socket_written_bytes`、`measured_connections` | 仅在默认 TCP / `player-tcp` socket 读写层累计（含 RS 头与握手，不含 TCP/IP 头）；Dual / WS / KCP 暂不计 socket 字节 |
| 步骤与分组 | `steps`（`samples`/`mean_ms`/`p95_ms`/`wait_mean_ms`/`retry_attempts_*`）、`groups`（`group_ms`/`excluding_ms`） | `wait_mean_ms` 仅计显式 `wait` 节点休眠；`steps` 上限 256 个、`groups` 上限 32 个，超出汇入 `(overflow)` |
| 环境与资源 | `config`、`environment`、`robot_resources`（CPU、RSS 高水位、1s 采样堆与 goroutine） | 不含票据与 header；`robot_resources` **仅反映压测机自身**，服务端资源须由部署监控采集 |

## 7. 使用边界

- **离线玩法验收边界**：13 类玩法默认使用内存提交器与简化鉴权验证协议、Nest、DAO 与业务闭环，不能替代真实账号、独立 Gate、Sync 推送与持久化组合的上线验收。
- **协议与统计边界**：Dual 与 MOBA KCP 帧不走 `session.Call` / TCP socket 流量统计；合作 Roguelike 使用 PB 查询核对视图而非 EntitySync 推送；压测报告的 `verified` 仅代表一致性断言通过，不能替代 P99 与吞吐门槛。
- **生产部署与兼容边界**：`scripts/perf/gate-mixed.sh` 客户端与服务端同进程，无法拆分服务端独立 CPU/RSS；磁盘满、主从切换、停机排空与目标 Linux 集群容量须在真实部署环境独立演练；框架升级不自动兼容旧协议、旧 DAO 或旧 WAL，上线前须做好迁移与备份。
