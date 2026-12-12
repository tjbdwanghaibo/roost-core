# Crosscourt：本机 Gate FPS 压测

在同一台机器上启动一个 owner、一个 Gate、一个 Game、一个 TCP 玩家进程及两个私有 NATS 进程（控制、数据各一个）。两个房间共享这六个进程。默认状态帧走**有序、单向 NATS 发布**：发布成功是本地发送结果，不是 Gate 逐帧 ACK；是否送达须查真实 TCP 客户端证据。没有直连替代路径。以下命令从仓库根目录执行。

## 依赖与源码构建

- macOS 或 Linux；Python 3.11+（标准库）、`ps`、当前 `go.mod` 所需的 Go 和模块、CMake 3.16+、C++17 编译器、Make；实际负载还需 PATH 中的 `nats-server`（支持 `--ports_file_dir`）。不使用现有 NATS 实例。
- 唯一默认地图是仓库内的[共享 Crosscourt 夹具](../../testdata/fps/crosscourt/README.md)：`crosscourt.navsource.json`（碰撞/烘焙）和 `placements.json`（出生点/目标），不需要 Unity 工程、场景截图或已编译的 helper。需要对照自定义输入时才用 `--level DIR` 显式指定含同名文件的目录，勿与默认地图的结果混算。
- 两个可执行文件均从同一检出的源码构建。以下使用单配置 Makefile 生成器；Recast/Detour 源码在 `tools/navrecast/third_party` 中。Go 依赖已缓存时可加 `GOPROXY=off`，不必另建 `GOCACHE`。

```sh
umask 077
LAB=$(mktemp -d)                    # 放在仓库外，保留到复核完毕
b=scripts/fpsgatebench
cmake -S tools/navrecast -B "$LAB/native" -G 'Unix Makefiles' -DCMAKE_BUILD_TYPE=Release
cmake --build "$LAB/native" --target roost-navbake --parallel 2
CGO_ENABLED=0 GOWORK=off go build -mod=readonly -o "$LAB/bench" ./scripts/fpsgatebench
export ROOST_NAVBAKE="$LAB/native/roost-navbake"
python3 -B "$b/run.py" --help
```

也可每次传 `--helper "$LAB/native/roost-navbake"`；它优先于环境变量。启动器不会从 PATH、编辑器或以前的输出目录猜测 helper。`--binary` 总是必传。轻量单测不启动 broker，不是负载验收：

```sh
CGO_ENABLED=0 GOWORK=off go test -mod=readonly ./scripts/fpsgatebench
(cd "$b" && python3 -B -m unittest test_inputs test_window_phase test_observe_soak test_audit_window_edges)
```

Go 的 NPC 计量单测复用 `service/fpsroom/testdata/authority-lane/` 的小型静态 lane；仅该单测用它，真实压测不读它、不用它代替 Crosscourt。

## 复跑：先短窗，再独立长窗

下面两条**分别执行**。每次 `OUT` 必须是从未创建的目录；要重跑就给该次调用换名，保留之前每次尝试。短窗和长窗除了正式时长，其余条件相同：每房 100 个真实 TCP 玩家和 100 个 NPC，8 秒预热，每个 Go 角色 `GOMAXPROCS=3`，双房共享节点，1024 MiB 是每个启用节点的容量估算上限而非实测内存。`--observe-owner` 采集额外时序/运行时证据，不更换传输。

```sh
trial() {
  python3 -B "$b/run.py" "$1" --private-parent "$LAB" --binary "$LAB/bench" \
    --rooms 2 --capacity-rooms 2 --capacity-budget-mib 1024 \
    --players 100 --npcs 100 --procs 3 --warm 8 --seconds "$2" --observe-owner
}
trial "$LAB/short-01" 30
# 复核短窗、磁盘和主机负载之后，再单独运行；不要与短窗并行。
trial "$LAB/long-01" 1800
```

双房都获准进入时，默认 `--window-start auto` 预先选定两世界暖机时钟之间的窗口，按实际源时间计入 `[StartNS, EndNS)`；不在事后移动边界。严格判据仍分别检查每房每秒 60 个权威步和 30 次发布对应的全窗总数、每座源序列及实际 TCP 字节、移动和射击、清理和角色退出。CPU/RSS 约每 0.5 秒从 `ps` 采样；RSS 最大值是**采样峰值**。长窗 owner tick 以有界队列写 CSV，超过 60 秒的客户端延迟分位数使用直方图；帧计数仍是实际值。

双房自动生成 `room-verification.json`；启用观察时另有 `observation-audit.json`。也可直接重验（读该次 `OUT`，无需服务）：

```sh
OUT="$LAB/short-01"                 # 或该次长窗目录
python3 -B "$b/check_rooms.py" "$OUT"       # 严格验收；失败返回非零
python3 -B "$b/observe_soak.py" "$OUT"      # 仅说明采集证据是否完整，不等于严格 PASS
```

单房对照可不传 `--rooms`、`--observe-owner` 或容量参数：`python3 -B "$b/run.py" "$LAB/one-01" --private-parent "$LAB" --binary "$LAB/bench"`，之后**另跑** `python3 -B "$b/check.py" "$LAB/one-01"` 作单房验收。单房默认 8 秒预热、30 秒正式窗，无容量配置。

## 失败保留与安全运行

仅在获准做负载测试的空闲主机运行；监听地址是回环随机端口，不要指向生产 Gate、账号或 broker。开跑前检查文件描述符限制、磁盘和内存；长窗既有私有原件又有结果副本。保留 `run.py` 的退出码、`OUT` 和打印的不同名 `fpsgate-*` 私有目录，包括失败、提前退出和未形成完整证据的尝试。检查 `conditions.json` 中的 `runnerError`、`roleExit`、窗口和输入哈希，再查逐房报告；若初始化太早失败，报告可能缺失，不能据此记 PASS。不要缩窗、补帧、反复跑到通过再覆盖失败样本。

私有目录包含临时票据、broker 认证配置、带凭证的本机 URL 和角色日志，**禁止提交、上传或打包共享**。结果目录只从白名单复制所需报告并计算摘要，但仍有环境信息、逐座时间和本机连接元数据；对外发送前单独审查。用 Ctrl-C 让启动器清理子进程，不要强杀后假定端口已释放；意外中断后先确认该次子进程已退出。

## 可选诊断，不是运行依赖

`audit_source_delivery.py OUT` 可从完整双房观察结果对照逐座收帧与 owner 发布；`audit_window_edges.py OUT` 分析同一次的权威时间、窗口边缘和客户端尾帧。均用 `python3 -B` 调用，依赖该次保存的原始 JSON/CSV，不访问历史档案、不改严格判决。

历史逐帧 ACK/慢帧探针、输入实验 overlay 和 catch-up 事故回放不属于本基准。`--slow-trace`/`--slow-control` 仅为兼容历史专用二进制：需要匹配的旧版 bench、服务和固定版本 nats.go 的探针构建；标准二进制拒绝启用。事件回放还需要对应事故的原始数据。不要以历史脚本、旧结果、历史说明文档或已部署的服务作为短窗/长窗的先决条件。
