# 2026-12-13 第二轮证据

[汇总报告](../../MAIN-REVIEW-20261213-02.md) · [全部 94 笔提交](commits.md) · [前四项探针与日志](../main-review-20261213/README.md)

本轮 Linux amd64，Go 1.27.2，Node 24.22.1，.NET SDK 10.0.402。被测 main 为 `2d708c6664a1684c75255dea7d80a7c83235b20d`，GOWORK=off。CLI、生成模板、当前 SDK、Go 模块均取自该检出。混房测试另用脚本指定的旧客户端。下文的复跑命令以被测仓库根目录为起点，证据目录另行检出。

## RV-20261213-05

将本目录的绝对路径传给 EVIDENCE。Go overlay 只增加一份同包测试，使用已有 frameTestConn、net.Pipe、enqueueClock、writeLoop 和真实共享额度计数。未替换生产函数。

```bash
export GOWORK=off
overlay=$(mktemp)
trap 'rm -f "$overlay"' EXIT
python3 - "$overlay" "${EVIDENCE:?set EVIDENCE to the evidence directory}" <<'PY'
import json, sys
from pathlib import Path
test = Path("service/relay/review_eviction_test.go").resolve()
source = (Path(sys.argv[2]) / "eviction_test.go.txt").resolve(strict=True)
assert not test.exists()
Path(sys.argv[1]).write_text(json.dumps({"Replace": {str(test): str(source)}}))
PY
go test -count=10 -run 'TestFC1.*(Queue|Full|Evict)' ./service/relay
go test -vet=off -overlay "$overlay" -run '^TestReviewWriterReleasesDuringSelection$' -count=10 -v ./service/relay
```

[探针](eviction_test.go.txt) · [四种时序的完整输出](eviction.log)。第二条在该 main 预期返回非零。空队列的请求者始终申请 1024 字节。另一个成员保留 0 或 8192 字节，其余额度都由写线程持有。读掉首字节证明写入已开始，读尽批次后等待共享计数精确下降。

- before 先完成写入，再调用入队。两组对照各 10 次保持双方连接。
- during 暂持另一成员的互斥锁，以 goroutine 堆栈确认请求已进入 evictLargerFrameQueueHolder，再读尽在途批次，等归账完成才放锁。未直接改动计数、队列或关闭状态。两组各 10 次触发断开，细节见报告。
- 固定调度点证明存在可达交错，不能据此估算线上频率。若重构后函数改名、改用无锁快照或不再逐成员等待，需相应调整同步点。超时代表未命中同步点，不能算复验通过。

## 其他运行记录

[测试摘录](tests.log) 保留包结果、定向用例、跳过项和资产测试失败摘要，省去服务启动噪声。各节前缀与执行方式如下。

| 节或日志 | 对应运行 |
|---|---|
| packages、other、seats、dual、root | 对列出的包执行 go test -count=1，root 只跑依赖边界与模块打包检查。tools/navrecast 为 C++，Go 的空匹配警告另由下方原生实测补齐。 |
| cli | go test -count=1 -v ./codegen/internal/roost -run 'Test.*(Portal\|Login\|RoomModule\|RelayLoad\|RelayRedis\|SessionRoute\|MinimumVersion)'。 |
| rounds、fc | scripts/test-fps-gate-rounds.sh 及上方四个原有 FC1 队列用例。 |
| inbox | 独占 NATS，go test -tags integration -count=5 -run '^TestRealScopedInbox' ./infra/network/nats/driver。 |
| account | integration 标签，按日志中列出的 TestRealEtcdServer、SplitPresenceReal、RedisPopulation、PopulationQuery、LivePopulation、LoadExpiry 系列运行 service/account、service/relayload。设置 ROOST_REVIEW3_BACKEND=redis 及 ROOST_REVIEW_REDIS。 |
| managed、placement、wiring | go test -tags integration -run TestRealRelay ./wiring/relay，go test -tags relayloadinterop ./wiring/integration/relayloadinterop，go test -tags integration ./wiring/integration。 |
| [short.log](short.log) | internal/relayshortinterop/run.py 的实际帧长和终态。仅将临时目录移到内存盘，并为其构建器追加 -buildvcs=false 解决临时旧模块的 Git 状态读取错误。旧客户端为 bd2c259b8。 |
| [clock.log](clock.log) | bash internal/relayclockcheck/run.sh，普通房 60 Hz 及 DL1 联合房 30 Hz。 |
| [moba.log](moba.log) | bash scripts/test-moba-ds-gate.sh，十席直连与独立 Gate 对照。保留本次摘要，临时目录与原始 JSON 未归档。 |
| genres、auto-chess、card-rpg | scripts/test-genre-priorities.sh，以及设置 ROOST_REPORT_OUT 为临时目录运行 scripts/test-auto-chess-generated.sh、scripts/test-card-rpg-generated.sh。未开启真实 Mongo 持久化。 |
| [nav.log](nav.log) | 无 CMake，按 tools/navrecast/CMakeLists.txt 的源文件和头目录用 g++ -O2 -std=c++17 构建 roost-navbake，运行 python3 tools/navrecast/protocol_test.py 和 ROOST_NAVBAKE 指向该二进制的 go test -count=1 -tags navintegration ./gameplay/navmanager ./gameplay/navbake。 |
| path、battleasset | python3 -B -m unittest discover -s tools/battleasset/tests，另以 -k relative 单跑路径用例。Blender 4.3.2 缺少 FBX 夹具需要的 Action.layers，另两例被 5.2.x 版本检查挡住。 |

真实依赖均在私有回环端口使用临时数据。NATS 2.10.27、Redis 8.0.2 单机、etcd 3.5.16。各脚本使用独立的服务或测试自行拉起的进程。跨服务测试使用 REDIS_ADDR、ROOST_WIRING_IT_ETCD、ROOST_WIRING_IT_NATS，Relay 集成另传 ROOST_DATAENGINE_IT_NATS_URL、ROOST_DATAENGINE_IT_REDIS_ADDR、ROOST_REDIS_TEST_ADDR。未连接生产系统。外部 SDK、集群、浏览器等有条件跳过的用例按日志保留，不计通过。
