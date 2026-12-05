# Linux 包级弱网环境

这一目录只负责隔离 VM、Linux network namespace、包级故障和证据采集。业务压测客户端/服务端由正式 Robot / Gate / PhysX / Lockstep 驱动提供；`smoke.py` 的回声检查只证明环境有效，不是性能结果。原 `scripts/client/weak-network.py` 属于应用层代理，不能用它的 TCP 字节丢弃模拟 IP 丢包。

## 隔离范围

专用 Colima profile 固定为 `roost-dual-weaknet`：VZ、Linux arm64、4 CPU、4 GiB 内存、20 GiB 磁盘、containerd。创建时 `--activate=false`，不切换 Docker context，不启动/修复/重启原 `default`，不修改 macOS PF 或全局网络。仓库按原绝对路径挂载到 VM。

```
Linux Gate + PhysX (VM host namespace，10.237.83.1:TCP_PORT / DUAL_PORT)
  ↕ Linux 内核 TCP / 正式 Dual KCP
rdwn-host 10.237.83.1/30：下行 netem
  ↕ veth
namespace roost-dual-client
rdwn-client 10.237.83.2/30：上行 netem
  ↕ Linux 官方 Robot 进程
```

默认使用 `--server-location linux`，Room 与 Lockstep 都在专用 VM host namespace 运行；客户端仍位于隔离 namespace。两端 veth 的 TSO/GSO/GRO 被关闭，让 `tc` 按实际网络包处理，不把合并的 TCP 大段当一个丢包样本。VM default route 和 eth0 qdisc 不变；SSH 和故障注入进程不进入被测路径。

`--server-location macos` 保留作诊断：客户端仅有到 `192.168.5.2` 的 `/32` 路由，经过 VM NAT、Lima usernet 再连接 Mac 回环 Gate。12-02 包级证据与纯 Python socket 复现发现该用户态 TCP 路径会在持续写入时停止下行，不能据此评价协议可靠性。默认切到 Linux 内核路径是验收环境修正，没有修改或升级宿主共享的 Lima/gVisor；根因证据见[弱网报告](../../../docs/performance/gate-dual-weaknet.md)。

这是 VZ 虚拟机内的模拟网络，服务端与客户端共享 4 vCPU；不能描述为 Linux 裸机、真实无线网络或跨机生产容量。Mac/Linux 旧新数据不是单变量的框架性能前后对照。

## TCP / Hybrid 场景对比

`weaknet-bench` 使用正式 Robot transport 与 Gate 编解码。Lockstep 接入 Match、分块快照、FrameAssembler 和 SnapshotReceiver；Room 接入 PhysX、Nest EntityHost、每成员 Relay、AOI 和 Chunk 解码。测试认证只校验随机临时票据，业务请求本地进入领域 API，不经过账号服务、PlayerIngress、RPC 或 NATS；测的是 Gate 到客户端的承载差异。

先启动专用 VM，准备 Linux C/C++、CMake、Ninja、与 `go.mod` 匹配的 Go 工具链，再在 VM 内构建固定版本 PhysX 和服务端。`NATIVE_GO_BIN` 可指定 Go 路径；PhysX 的 Linux `.so` 与 Mac `.dylib` 共存，不覆盖另一平台。

```sh
scripts/client/weaknet/vm.sh start
# Run the following two commands inside the VM, from the mounted repository.
ROOST_PHYSICS_DEPS=/var/tmp/roost-weaknet-physics-deps bash scripts/physics/build-native.sh
bash scripts/client/weaknet/build-linux-bench.sh
# Run the remaining commands on the Mac, from the repository root.
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build \
  -o artifacts/gate-weaknet/bin/client-linux ./scripts/client/weaknet-bench
python3 scripts/client/weaknet/compare.py --suite smoke --repeats 1 \
  --duration 2 --warmup 1 --drain 2 --output artifacts/gate-weaknet/smoke-new
python3 scripts/client/weaknet/compare.py --suite full --repeats 2 \
  --duration 12 --warmup 3 --drain 8 --output artifacts/gate-weaknet/compare-new
python3 scripts/client/weaknet/summarize.py artifacts/gate-weaknet/compare-new/index.json
scripts/client/weaknet/vm.sh netem cleanup
scripts/client/weaknet/vm.sh stop
```

完整矩阵有 64 行，逐行执行，每行重建服务端和网络隔离，约 27 分钟。每行 20 个连接、各 20 次输入/秒，3 秒预热、12 秒输入计量、8 秒收包；输入按时钟持续生成，不等待上一笔 ACK。第二轮交换 TCP / Hybrid 顺序。测试期间不运行编译、race、索引刷新或其他压测。

默认 Linux 路径使用独立的 `bin/server-linux`（含 PhysX），不再把不带 CGO 的客户端二进制冒充 Room 服务端。两场景的真实链路与快照应先通过 smoke，再缩小到指定弱网档位：

```sh
python3 scripts/client/weaknet/compare.py --server-location linux --scenario all \
  --profiles baseline,rtt40,loss1,loss5,snapshot,snapshot4m --repeats 1 \
  --duration 12 --warmup 3 --drain 8 --output artifacts/gate-weaknet/linux-control-new
```

Linux 模式包含正式 PhysX Room。本机端点的黑洞由两侧 veth 的 ingress drop 注入；Mac 诊断路径保留 FORWARD 规则。Linux 服务端通过已核对二进制和 case 路径的 PID 接收 SIGTERM，等待 Go 写出最终报告，不能只终止 SSH 包装进程。

普通业务、无丢包约 40ms RTT、双向 1% / 5% 随机丢包、UDP 独立中断 4 秒、全链路中断 1.5 秒、大快照分别成行。UDP 独立中断不会损害 TCP 对照。每方向默认 20Mbit；故障命中时间以 VM `faults.log` 为准。测试保留默认 750ms Dual 切换参数，不根据测量结果临时调参。

Lockstep 快照分别为 1MiB / 4MiB，使用正式 16KiB 分块与发送节流；内容包含可验证的输入状态和确定性填充。Room 使用合法 256 刚体关卡，内容快照约 30KB，不能冒充 1MiB。仅玩家 1 请求快照，其余 19 人作为同场景对照。

`snapshot4m` 保留强制恢复语义；`download4m` 使用正式 `StartSnapshotDownload` 与独立的快照接收器，检查点完成后不安装进当前模拟。两者大小、弱网与玩家输入相同，但业务目的不同，分别报告，不能把后台下载的收帧间隔称为强制恢复耗时变短。两档都校验完整快照和状态 hash，后台下载不伪造收帧事件。 强制恢复另记录 `RecoveryResumedNS`：完整基线安装后首次重新解码到正常实时通道的帧；汇总的 `requested_to_live_ms` 与 `snapshot_to_live_ms` 分别表示请求到该帧、下载完成到该帧的时间。这是参考客户端的数据恢复口径，不是 Unity 渲染或业务允许操作的实测。恢复期间持续输入只用于观察网络，正式游戏应禁用或拒绝依赖缺失局内状态的操作，ACK 不能替代恢复完成。

原始客户端样本保留计划、入队、写出、ACK、状态应用时刻和缺失分母。ACK 是 handler 接纳回执，Applied 是客户端完成正式状态解码后看到该输入；Room 合并输入、Lockstep 每玩家每帧择一，两者都可能不会逐笔出现在状态中，不能把这种合并当成丢包。帧间隔包含领域节奏、传输与解码，不等于纯网络延迟。

`ready.json.drained` 在收包截止后写出，此时冻结样本；编排器通过服务端所在主机的回环 HTTP `/finish` 停止场景发送，再写 `ready.json.stopped` 允许客户端关闭。该控制面不进入被测网络，不会延长收包窗口；它避免测试主动退出后的继续广播产生伪故障。停止失败、客户端非零退出、缺 ACK、缺快照和真实运行错误仍留在报告中。

诊断时可加 `--diagnostic`，分别记录服务端写入、客户端部分 socket 读写、KCP 重传与关闭原因；时间只在各自进程内比较。可用 `--mode hybrid` 缩小范围，默认仍比较两种承载。诊断采样不混入正式性能数据。

### TCP 停滞定位

专用 VM 安装 `tcpdump` 后，`--diagnostic --capture` 同时抓取本 case 两个 TCP 端口：Linux 服务端用 router veth 与客户端 namespace，Mac 服务端用 VM eth0 与客户端 namespace。Mac 路径的 eth0 ingress 能看到下行 netem 丢包前的数据；Linux 本地服务端的 veth egress 抓取点可能在 qdisc 丢包之后，不能把两份 veth pcap 当作丢包前后的完整对照。128B snaplen 保留 TCP 首部/选项，不收集完整业务载荷。Linux 本地服务端在抓包档额外采集 `server-tcp-samples.txt`，用于检查发送队列、cwnd、RTT、RTO 和接收窗口；普通性能档不开启该额外采样。捕获文件、启动/退出统计放在 `network/{router,client}.pcap` 与对应 `*-tcpdump.log`。核对丢包计数、序号缺口、重传、ACK 前沿和接收窗口；时间只在各自时钟内使用。抓包与正式延迟矩阵分开运行。直接调用 `vm.sh netem run` 时可用 `PACKET_CAPTURE=1`。

```sh
python3 scripts/client/weaknet/compare.py --server-location macos \
  --scenario room --mode tcp --profiles loss5 --repeats 1 \
  --diagnostic --capture --duration 12 --warmup 3 --drain 20 \
  --output artifacts/gate-weaknet/tcp-path-diagnostic-new
```

`tcp-progress.py` 是无 Roost 依赖的 Python socket 复现器：20 条连接、每秒 20 次请求与独立推送；输入持续 15s，推送默认持续 25s，客户端观察 35s。`server --out FILE` 写 `FILE.ready` 端口，`client --host IP --port PORT --out FILE` 可作为 `netem run ... loss5 --` 后的命令；服务端在 Mac 绑定回环或在 VM 用 `--host 0.0.0.0`，客户端分别连接 `192.168.5.2` / `10.237.83.1`。输出记录请求分母、回复序号和超过 1s 的接收间隔，失败不抹去结果。此探针只用于区分框架与网络栈，不作为游戏性能结果。

### Native C ABI 小包补充

默认 `--sdk go` 使用原 Go Robot。`--sdk native` 使用独立 `client-native-linux` 二进制：每笔业务请求经正式 `roost_request` 准入、payload 复制、worker 唤醒和传输，回执与推送由 `roost_poll` 交付；仍复用相同的 Go 开环生成器、Room/Lockstep 正式 observer 和收包截止。这不是 raw transport 回声，也不是游戏引擎渲染验收。

Native 保留正式默认 128 个 pending requests、256 个 events、5s 请求超时，不改生产 default；基准显式关闭应用心跳以匹配 Go 基准。准入拒绝、REQUEST_FAILED、CLOSED 和关闭时 pending / 最佳努力取消均记录，不重试业务请求。适配器收到 REQUEST_FAILED 后将它作为终止错误并销毁该测试连接，因此报告的提前结束连接不等于 SDK 一定发出了 CLOSED；原始失败类型和未完成分母同时保留。Native 写结束表示 C ABI 已准入并复制，不表示 socket 写出或服务端 ACK。默认 1ms 轮询每次排空事件，这一读取周期与 CGO/事件复制成本包含在 ACK 测量中；每连接 Native 报告保留实际参数。未导出的 native 物理/KCP 计数不冒充 Go DualStats。

在性能阶段之前，为专属 VM 准备 C/C++、CMake 和匹配 `go.mod` 的 Linux arm64 Go 工具链，然后在 VM 内执行下面构建入口。`NATIVE_GO_BIN` 可指向专属工具链，`GOMODCACHE` 可指向仅含仓库依赖的缓存；不覆盖主 Go 客户端、Mac 服务端或旧证据。

```sh
scripts/client/weaknet/vm.sh exec bash \
  "$PWD/scripts/client/weaknet/build-native-bench.sh"
# 本机适配器单测也须绑定这份从当前源码构建的库；普通 TCP 不要求 KCP 制品绑定。
export ROOST_NATIVE_LIBRARY=/absolute/path/to/current-build/libroost_client.dylib
bench_pkg=$(go list ./scripts/client/weaknet-bench)
sdk_sha=$(shasum -a 256 "$ROOST_NATIVE_LIBRARY" | awk '{print $1}')
go test -race -tags nativebench -ldflags "-X $bench_pkg.nativeKCPArtifactSHA256=$sdk_sha" \
  ./scripts/client/weaknet-bench -run '^TestNative' -count=1
python3 scripts/client/weaknet/compare.py --sdk native \
  --native-library "$PWD/artifacts/gate-weaknet/bin/native-linux/libroost_client.so" \
  --native-poll-ms 1 --profiles baseline,rtt40,loss1,loss5 --repeats 1 \
  --duration 12 --warmup 3 --drain 8 --output artifacts/gate-weaknet/native-small-new
```

该补充为 16 行（两场景 × 四网络档 × TCP/Hybrid），与 Go 主 60 行、Linux 16 行分开报告。二进制和动态库 SHA-256、SDK 选择、poll 周期保存到 environment。旧 Go 矩阵不是 native before；精确 idle admit/wake 的旧新库对照另用 `client/cpp/tests/wake_probe.py`，不与 netem 性能并行。全部失败保留，不因默认 SDK 窗口/超时差异放宽默认值。

## 启动和接入

从仓库根目录运行；macOS 上的执行权限需要允许访问专用 Colima VM 和 Go 编译缓存。

```sh
scripts/client/weaknet/vm.sh start
scripts/client/weaknet/vm.sh status
```

`start` 会先列出现有实例，再仅启动专用 profile，并写入专用 VM 标记。`netem.sh` 拒绝在没有该标记的 Linux 上运行。当前环境已经具备 `ip`、`tc`、`iptables`、`nstat`、`ethtool`、`python3`、`flock` 和 `timeout`。

手工编排时，先启动服务端，获得临时 Dual 和普通 TCP 端口后设置命名空间：

```sh
# HOST_IP is 10.237.83.1 for Linux; use host.lima.internal for the Mac diagnostic path.
# DUAL_PORT 是同号 TCP+UDP 端口；TCP_PORT 是普通 TCP 对照端口。
scripts/client/weaknet/vm.sh netem setup "$HOST_IP" "$DUAL_PORT" "$TCP_PORT"
```

重设目标前明确 `netem cleanup`。只有 Dual 端口需要 UDP；普通 TCP 端口只开放 TCP。只测一个端口时可省略第三个参数。

当前矩阵使用 `artifacts/gate-weaknet/bin/server-linux`（Linux 含 PhysX 服务端）与 `bin/client-linux`（Linux arm64 客户端）；Mac 诊断模式使用 `bin/server`。每个 case 重启所选服务端，用新端口重新 setup，并保存实际二进制与 PhysX 库哈希。客户端 `-ready CASE/ready.json` 写出 `started_unix_ns`，外部编排据此对齐黑洞。

在 Mac 把正式 Robot 客户端编译为 `GOOS=linux GOARCH=arm64 CGO_ENABLED=0`，输出到仓库 `artifacts/`；给客户端的服务端地址使用 `$HOST_IP:端口`。VM 共享同一个绝对仓库路径，客户端输出/ready JSON 也使用仓库内绝对路径。

```sh
# CLIENT_BIN 为已编译的正式客户端绝对路径，其参数由业务驱动定义。
MAX_SECONDS=120 scripts/client/weaknet/vm.sh netem run \
  "$REPO/artifacts/weaknet/CASE" loss1 -- "$CLIENT_BIN" CLIENT_ARGS...
```

`run` 用 `flock` 拒绝同 VM 并行测量。命令最长默认 90 秒，可用 `MAX_SECONDS` 设置；到期先 TERM，5 秒后 KILL。stdout/stderr、退出码和网络证据写入指定目录，驱动失败会原样返回失败退出码。测试后保持 VM 运行，是否停止由测试负责人决定。

## 弱网档位和黑洞

| 档位 | 每方向延迟 | 每方向随机丢包 | 每方向速率 |
| --- | --- | --- | --- |
| `baseline` | 无注入 | 0 | 无注入 |
| `loss0` / `delay20` | 20ms，正态 jitter 5ms | 0 | 默认 20Mbit |
| `loss1` | 同上 | 1% | 默认 20Mbit |
| `loss5` | 同上 | 5% | 默认 20Mbit |
| `rate2` / `rate5` / `rate20` | 同上 | 0 | 2 / 5 / 20Mbit |
| `rate2-loss1` / `rate5-loss1` / `rate20-loss1` | 同上 | 1% | 2 / 5 / 20Mbit |

20ms 是单程注入，往返额外延迟约 40ms，不能把 jitter 或 VM 基础延迟当成固定值。`RATE_MBIT` 可调整 `loss0/1/5` 的速率；`QUEUE_PACKETS` 是每方向 netem 队列硬上限，默认 1000。先测正常业务流量，再选大快照的 2/5/20Mbit 档，避免把正常流量超过限速造成的稳态过载混写成协议失败。

每次 `shape` 删除并重建两个专属 qdisc，清掉上一档未指定的属性与计数；不能在正在测量的 case 中调用它。`run` 启动时自动 shape，无需另调。

Mac 端点的黑洞由 namespace 外的 VM FORWARD 链丢弃真实 IP 包；Linux-local 端点不经过 FORWARD，使用两侧 veth 的 clsact ingress filter。不能改成 client OUTPUT DROP：后者会向 UDP `send` 返回 `EPERM`，成为本地 socket 故障而不是静默网络黑洞。

正式对比由负责人等待客户端 ready JSON，再按同一起点调用：

```sh
scripts/client/weaknet/vm.sh netem blackhole on      # 只丢 Dual UDP，双向
# 在 ready 之后按实验时钟保持 1.5 秒或 4 秒；普通 TCP 同场景不受此故障影响。
scripts/client/weaknet/vm.sh netem blackhole off

scripts/client/weaknet/vm.sh netem blackhole all-on  # 全部测试 IP 包，双向对照
# 按实验时钟保持指定时长。
scripts/client/weaknet/vm.sh netem blackhole off
```

UDP-only 黑洞对 TCP 和 Hybrid 的损害不同，报告必须明确这一点；可用全包黑洞提供同等损害对照。规则只匹配本工具 veth 和目标服务端，不会命中 SSH。`off` 先保存规则命中计数再删除；故障时间与计数收进每次运行的 `after/faults.log`。`stats` 可即时查看两个 qdisc、故障链和客户端 TCP 统计。

另保留 `blackhole1500` / `blackhole4000` 两个便利档：无其他弱网注入，在命令启动后 `BLACKHOLE_AFTER` 秒自动故障，默认 2 秒。它们不读取业务 ready JSON；正式对齐业务时刻的实验应使用上面的外部注入方式。

## 证据与可重复性

每个输出目录包括：

- `environment.txt`：Linux、tc、路由、TCP 拥塞控制、档位、队列上限与完整客户端命令。
- `before/`、`after/`：上/下行 qdisc JSON、namespace `/proc/net/snmp` 与 `netstat`、FORWARD 规则计数、故障记录。
- `transport-counters.json`：同一 namespace 的前后差值，重点看 `Tcp:RetransSegs`，不能只看应用超时。
- `tcp-samples.txt`：每 250ms 的 `ss -tin`，保留连接仍存活时的重传和拥塞窗口信息。
- `client.stdout`、`client.stderr`、`exit-status.txt`：业务驱动原始结果。

证据会随文档提交到公开仓库，所以不记录本机信息：内核只记 `uname -srm`，不带主机名；`compare.py` / `summarize.py` 写进 JSON 的路径在仓库内写相对路径，仓库外只写文件名；服务端位置记成 `server_host`（`linux-vm` 或 `local`）。命令执行本身仍使用绝对路径。

丢包证据需要 qdisc 的 `drops` 或故障链的包命中数，同时结合 TCP `RetransSegs` / `ss` 与业务正确性；只配置 1%/5% 不证明发生了丢包。tc 统计中的 rate 通常以字节/秒输出，20Mbit 对应 2500000 bytes/s。

本机 VM 的 `iproute2-6.1.0` 不支持 netem `seed`（实测 `seed 42` 返回 `What is "seed"?`）。脚本允许未来在支持的 tc 上通过 `NETEM_SEED` 传入，但不静默忽略不支持的 seed。当前概率轨迹不保证可重放；正式结果应重复多次并保留每次实际掉包/重传数。

### 2026-12-01 环境验收

macOS 宿主，Ubuntu 24.04.4 arm64 / Linux 6.8.0-117，TCP `cubic`。未跑正式业务压测。

- Mac 仅绑定 `127.0.0.1` 的临时 TCP/UDP 服务，经 namespace → `192.168.5.2` 均可达。
- baseline：4 条 1080-byte TCP 回声与 UDP 回声逐字节一致，TCP 重传为 0。
- 双向 20ms±5ms、5% loss、20Mbit：128 条 1080-byte TCP 回声和 UDP 回声逐字节一致；下行 qdisc drop 17、上行 drop 13；namespace `Tcp:RetransSegs` 增 13。这是少量环境检查，不是吞吐/延迟基准。
- UDP-only 中间链路黑洞：3 次本地 UDP send 都成功，FORWARD drop 命中 3；同场 TCP 回声成功。
- cleanup 后 namespace/veth、专属过滤/NAT 链消失，VM default route 不变，`ip_forward` 恢复原值 0；专用 VM 保留运行。

可重新用 `smoke.py serve --state FILE` 在 Mac 开临时回声服务，读取其 JSON 端口，然后把 `smoke.py client --host HOST_IP --port PORT` 作为 `netem run` 的命令。原始环境证据在忽略目录 `artifacts/dual-weaknet-env/`；复跑不依赖这些本机文件。

## 清理

```sh
scripts/client/weaknet/vm.sh netem cleanup
# 明确结束所有本任务实验后，由负责人选择停止专用 VM：
scripts/client/weaknet/vm.sh stop
```

cleanup 仅终止专属 namespace 中的进程，删除本工具的 veth、路由和具名 iptables 链，并恢复记录的 VM IPv4 forwarding 值。它不操作 Mac 网络、不删除 Colima 镜像/磁盘，也不停止 default profile。
