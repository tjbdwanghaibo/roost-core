# 集成测试环境脚本

这个目录里的脚本在本机起真实的 Mongo、NATS、Redis 等依赖，给需要真实依赖的 integration 用例使用。它们直接用 brew 装的二进制，不用 docker，也不碰开发机自带的 27017、4222、6379 端口。

主入口是 `dataengine-env.sh`。它起一套共享的**隔离环境**：Mongo 三副本 `roost-it`、三节点 NATS JetStream、一个 Redis。装了 `toxiproxy-server` 时，它还会给每个 NATS 节点和 Redis 各加一层代理，用来注入网络故障。需要 Redis Cluster 或开了鉴权的实例的用例，另有两个脚本负责。

## 快速开始

```bash
bash wiring/scripts/integration/dataengine-env.sh up        # 起环境并初始化，最后打印 status
source /tmp/roost-dataengine-it/env.sh                      # 导出连接地址，内容不要打印出来
go test -tags integration -count=1 -run 'TestToxicNATSLatencyKeepsTheCommitOnTheDurablePath' ./wiring/dataengine/
bash wiring/scripts/integration/dataengine-env.sh down      # 停进程，保留数据
```

macOS 上 `/tmp` 会解析成 `/private/tmp`，所以根目录实际在 `/private/tmp/roost-dataengine-it`。要长期使用的环境请换个目录，见[选择根目录和端口](#选择根目录和端口)。

## 命令

用法是 `bash wiring/scripts/integration/dataengine-env.sh <命令>`。

| 命令 | 作用 |
| --- | --- |
| `up` | 起所有节点并初始化，写出 `env.sh`，最后打印 status |
| `status` | 查看 Mongo、NATS、Redis 和 toxiproxy 的状态。只读，不取锁 |
| `test` | 起环境，跑全部 integration 套件，再跑生成工程里需要真实依赖的用例 |
| `fault mongo-primary` | 停掉当前的 Mongo 主节点 |
| `fault nats-leader STREAM` | 停掉某个 JetStream 流的 leader 节点 |
| `fault nats-all` | 停掉全部 NATS 节点 |
| `heal` | 拉起缺失的节点，清掉所有代理上的故障，等环境完全恢复，最后打印 status |
| `down` | 停所有进程，保留数据 |
| `reset` | 停所有进程，并删除根目录 |

除 `status` 外，每个命令运行期间都持有验收锁，见[验收锁](#验收锁)。

### `test` 跑了什么

`test` 先对整套 integration 包串行执行 `go test -tags=integration -p 1`。包清单写在脚本里，根包测试 `TestFaultMatrixScriptNamesEveryFullEnvironmentSuite` 会核对它和磁盘上以 `ROOST_DATAENGINE_IT` 准入的测试文件一致。

之后依次运行生成工程里需要真实依赖的用例。这些用例只存在于复制或新生成的工程里，`go test ./...` 看不到：

| 脚本 | 覆盖的用例 |
| --- | --- |
| `scripts/test-dataengine-generated.sh` | `codegen/internal/entity/testdata` 的 `dataengine` |
| `scripts/test-remote-generated.sh` | `codegen/internal/entity/testdata` 的 `remoteflow` |
| `scripts/test-demo-generated.sh` | game-demo 模板 `demo/**/*_test.go.tmpl` 里读真实依赖变量的用例，以及 `codegen/internal/roost` 写进新生成 game-demo 的 `TestGateGeneratedBusinessConsumer` |
| `codegen/scripts/dao-golden-runtime.sh` | DAO 生成器 golden 的运行时用例，对当前检出编译 |

## 选择根目录和端口

| 变量 | 缺省 | 含义 |
| --- | --- | --- |
| `ROOST_IT_HOME` | `/tmp` | 根目录的父目录，必须是已存在的绝对路径，不能含空白。根目录是 `$ROOST_IT_HOME/roost-dataengine-it`，按物理路径解析 |
| `ROOST_IT_PORT_OFFSET` | `0` | 十进制非负整数，所有端口统一加上它。上限是 `65535 - 27119 = 38416` |
| `ROOST_IT_MONGO_CACHE_GB` | `1` | 每个 mongod 的 `--wiredTigerCacheSizeGB`。只在 `up` 启动 mongod 时生效 |
| `ROOST_IT_TOXIPROXY` | 不设 | 设成 `1` 时 toxiproxy 变成必需：`up` 找不到 `toxiproxy-server` 会报错，`wiring/dataengine`、`wiring/nats` 的网络故障用例找不到代理会失败而不是 skip |

`ROOST_IT_MONGO_CACHE_GB` 缺省压到 1 GB，是因为三个副本跑在同一台机器上。mongod 的缺省缓存是物理内存的一半，三份加起来会超过内存，长跑时宿主机换页，被测进程会停顿数秒。

端口表：

| 用途 | 偏移 0 | 偏移 1000 |
| --- | --- | --- |
| Mongo `roost-it` 成员 | 27117-27119 | 28117-28119 |
| NATS 客户端 | 14222-14224 | 15222-15224 |
| NATS 路由 | 16222-16224 | 17222-17224 |
| NATS 监控 | 18222-18224 | 19222-19224 |
| Redis | 16379 | 17379 |
| toxiproxy API | 18474 | 19474 |
| toxiproxy NATS 代理 | 24222-24224 | 25222-25224 |
| toxiproxy Redis 代理 | 26379 | 27379 |

### 长期使用的环境

要跑几十分钟的压测、要跨天复用的环境，放在 `/tmp` 以外的目录，并换一组端口：

```bash
mkdir -p "$HOME/.roost-it"
lsof -nP -iTCP -sTCP:LISTEN          # 先确认偏移后的端口全部空闲
ROOST_IT_HOME="$HOME/.roost-it" ROOST_IT_PORT_OFFSET=1000 \
  bash wiring/scripts/integration/dataengine-env.sh up
source "$HOME/.roost-it/roost-dataengine-it/env.sh"
```

### env.sh 导出的变量

`up` 和 `heal` 都会重写 `<根目录>/env.sh`：

| 变量 | 内容 |
| --- | --- |
| `ROOST_DATAENGINE_IT` | `1`，integration 用例据此判断环境可用 |
| `ROOST_DATAENGINE_IT_ROOT` | 根目录 |
| `ROOST_IT_HOME`、`ROOST_IT_PORT_OFFSET` | 这套环境的父目录和端口偏移 |
| `ROOST_DATAENGINE_IT_MONGO_URI` | Mongo 副本集地址 |
| `ROOST_DATAENGINE_IT_NATS_URL` | 三个 NATS 节点的客户端地址 |
| `ROOST_DATAENGINE_IT_REDIS_ADDR` | Redis 地址 |
| `ROOST_DATAENGINE_IT_TOXIPROXY_URL` | toxiproxy API 地址。只在 toxiproxy 运行时导出 |
| `ROOST_DATAENGINE_IT_NATS_PROXIED_URL` | 经代理的 NATS 地址。只在 toxiproxy 运行时导出 |
| `ROOST_DATAENGINE_IT_REDIS_PROXIED_ADDR` | 经代理的 Redis 地址。只在 toxiproxy 运行时导出 |

source 过 `env.sh` 的 shell 再调用 `heal`、`fault`、`status`，或者 `scripts/remote-fault.sh`、`scripts/test-remote-matrix.sh`、`scripts/perf/remote.sh`，操作的就是这一套环境。另开的 shell 要先 source `env.sh`，或者每条命令都带上 `ROOST_IT_HOME` 和 `ROOST_IT_PORT_OFFSET`。

## 和别人共用环境

这套隔离环境是共享的。多个会话，人或 agent，可以同时对它跑测试。为了互不干扰：

1. 跑 integration 一律加 `-run`，只跑自己的用例。不加会把别人的故障用例一起跑起来。要跑整套故障矩阵，用 `dataengine-env.sh test`，它会持锁。
2. 网络故障在 `ROOST_DATAENGINE_IT_TOXIPROXY_URL` 上自建代理：名字唯一，`listen: 127.0.0.1:0`，只删自己的毒，清理时删掉代理。不要给共享代理 `redis`、`nats-1`..`nats-3` 加毒，也不要 `POST /reset`。
3. 要杀进程就自己起一个再杀，比如 `framework/remoteentity` 的 lease 子进程、Redis Cluster 用例自起的节点。不要停共享节点。
4. Mongo 库和集合、NATS 流和 durable、Redis 键都带本会话唯一的前缀，用完删除。生成工程的 DAO 库名是编译期常量，跑真实依赖前要改成唯一的名字。
5. 看到 `<根目录>/remote-acceptance.lock` 存在，说明故障矩阵、长稳或别人的全局命令正在改环境。等它结束再跑真实依赖用例。

`infra/storage/redis/driver`、`wiring/nats`、`wiring/dataengine`、`infra/storage/versionstore`、`infra/storage/mongo/driver`、`framework/remoteentity` 的 toxic 用例都是按第 2 条写的，可以照着抄。

### 验收锁

**验收锁**是 `<根目录>/remote-acceptance.lock` 这个目录，目录存在就表示有人持有。会改动整套环境的全局入口都要在运行期间持有它：

- `dataengine-env.sh` 的 `up`、`down`、`heal`、`reset`、`fault`、`test`
- `scripts/remote-fault.sh`
- 故障矩阵 `scripts/test-remote-matrix.sh`
- 长稳 `scripts/perf/remote.sh`
- 带 `ROOST_REMOTE_FAULT` 的 `scripts/test-remote-generated.sh`
- 调用 `dataengine-env.sh fault` / `heal` 的 Go 用例。`wiring/dataengine` 的三个 failover 用例通过 `holdAcceptanceLock(t)` 从 fault 到 heal 整段持锁

锁被别人持有时，这些入口以退出码 2 拒绝。取得锁的进程会导出 `ROOST_REMOTE_ACCEPTANCE_LOCK_HELD`，它自己调起的 `heal`、`fault`、`remote-fault.sh` 沿用这把锁，不会自己把自己挡住。

新增全局入口时照这个方式实现。根包的 `TestGlobalEnvironmentOperationsHoldTheAcceptanceLock` 和 `dataengine_env_test.sh` 会检查。

## 脚本会拒绝的情况

`fault`、`down`、`reset` 按根目录下的 pid 文件杀进程，`reset` 还会 `rm -rf` 根目录。为了不误伤，脚本在这些情况下拒绝执行：

| 情况 | 结果 |
| --- | --- |
| `ROOST_IT_HOME` 不是已存在的绝对路径，或含空白 | 报错退出 |
| 根目录的 basename 不是 `roost-dataengine-it`，或者是 `/`、`$HOME` 本身 | `refuse unsafe root` |
| `ROOST_DATAENGINE_IT_ROOT` 不等于按 `ROOST_IT_HOME` 算出的根目录 | 所有命令都以 `refuse unsafe root` 拒绝 |
| 已有根目录换了端口偏移 | `refuse port offset`，退出码 2 |
| pid 文件指向的进程命令行里没有 `" <根目录>/"` 参数 | `refuse foreign pid`，不杀它 |
| 端口被根目录之外的进程占着 | `up` 拒绝启动，不复用别人的服务 |
| toxiproxy 的 API 端口被别的进程占着 | `up` 拒绝启动 |
| 验收锁被别人持有 | 退出码 2 |

根目录和偏移是绑定的。首次 `up` 把偏移写进 `<根目录>/port-offset`，防止新端口上的进程去抢同一个数据目录。toxiproxy 的命令行里没有根目录，脚本改按 `toxiproxy-server … -port <本环境 API 端口>` 认领它。

## 新增测试时要登记的地方

根包里有一组测试，把各脚本的包清单和磁盘上的测试文件对齐。新增一个读下列变量的测试文件时，要把所在的包加进对应入口，否则这些测试会变红：

| 测试读的变量 | 要登记的入口 | 检查它的根包测试 |
| --- | --- | --- |
| `ROOST_DATAENGINE_IT`（integration 标签） | `dataengine-env.sh test` 的包清单 | `TestFaultMatrixScriptNamesEveryFullEnvironmentSuite` |
| `ROOST_REVIEW_CLUSTER`（带不带标签都算） | `redis-cluster-suites.sh` | `TestRedisClusterScriptNamesEveryClusterKeyedSuite` |
| `REDIS_ADDR`（integration 标签）或 `ROOST_REDIS_TEST_ADDR` | ci.yml 的 Redis job | `TestCIRedisJobRunsEveryRedisTestAddressPackage` |
| `ROOST_IT_AUTH_*`（integration 标签） | `auth-credentials.sh` | `TestAuthCredentialsScriptNamesEverySuite` |
| 只在显式变量下运行的大负载用例 | 负责它的专门脚本 | `TestOptInRealDependencySuitesHaveAnEntry` |
| 生成工程里需要真实依赖的用例 | 被某个 `test-*-generated.sh` 的 `-run` 选中，或写明专门入口 | `TestGeneratedProjectRealDependencyTestsHaveAnEntry` |

读 `ROOST_REDIS_TEST_ADDR` 的包多数不带 integration 标签，例如 `infra/storage/redis/...`、`infra/storage/versionstore`、`framework/cache`。

DataEngine 大积压恢复用例（`ROOST_DATAENGINE_IT_BACKLOG`）不进 `dataengine-env.sh test`，在 `scripts/mirror-local.sh test-core` 的私有环境里跑。它会持续写入 10 万条记录，放在共享环境里会干扰别人的用例。

## 跑 Redis Cluster 套件

以 `ROOST_REVIEW_CLUSTER` 准入的用例需要真实的 Redis Cluster。CI 的 Redis job 只有单实例，`dataengine-env.sh` 也不起集群，所以这些用例在 CI 里一律 skip。在本机对着一个 3 主 3 从的测试集群跑：

```bash
ROOST_REVIEW_CLUSTER=127.0.0.1:7000,127.0.0.1:7001,127.0.0.1:7002,127.0.0.1:7003,127.0.0.1:7004,127.0.0.1:7005 \
  bash wiring/scripts/integration/redis-cluster-suites.sh
```

脚本用 `-tags=integration -p 1` 串行跑这些包，带标签和不带标签的用例一起覆盖：`infra/storage/redis/redistest`、`wiring/mail`、`infra/storage/redis/driver`、`framework/remoteentity`、`service/mail`、`wiring/activity`、`wiring/platform`、`wiring/rank`、`service/activity`、`infra/storage/versionstore`、`service/match`、`wiring/integration`、`service/account`。

运行前脚本会清掉 `ROOST_DATAENGINE_IT` 和 `REDIS_ADDR`。所以在 source 过 `env.sh` 的 shell 里运行也没关系，同包里的全环境故障用例会照常 skip，不会跑到隔离环境上。

## 跑鉴权实例上的凭据套件

`wiring/mongo`、`wiring/redis`、`wiring/nats`、`wiring/etcd` 里有一组用例，验证连接 Mod 从环境变量读地址和凭据，也就是 `<键>_env` 这种写法，说明见 [Wiring 装配](../../../docs/framework/guide/13-wiring.md)的“连接与凭据的环境变量”一节。它们以 `ROOST_IT_AUTH_*` 准入，需要开了鉴权的实例。CI 和隔离环境都不开鉴权，所以由这个脚本自己起一套：

```bash
bash wiring/scripts/integration/auth-credentials.sh            # 端口 39717 / 39779 / 39722 / 39731-39732
ROOST_AUTH_IT_PORT_BASE=41700 bash wiring/scripts/integration/auth-credentials.sh
```

| 实例 | 鉴权方式 | 端口 |
| --- | --- | --- |
| mongod | `--auth` | `ROOST_AUTH_IT_PORT_BASE + 17` |
| redis-server | ACL 用户，关掉 default | `ROOST_AUTH_IT_PORT_BASE + 79` |
| nats-server | `--user` / `--pass` | `ROOST_AUTH_IT_PORT_BASE + 22` |
| etcd | `auth enable` | 客户端 `+ 31`，对等 `+ 32` |

`ROOST_AUTH_IT_PORT_BASE` 缺省是 `39700`。口令每次随机生成，只存在于脚本进程的环境里。跑完后脚本停掉所有实例并删除临时根目录。

每个用例先确认不带账号时连接被拒，以证明实例确实开了鉴权。然后确认账号只从变量来时能连上并写入，变量里口令错时会失败，而且错误信息里不带口令。

## 检查脚本本身

```bash
bash wiring/scripts/integration/dataengine_env_test.sh
```

它只 source 库、只写临时目录，不启动进程。开头会跑一次只读的 `status`，指向当前变量选中的那套环境。

## 限制

- macOS 会清理 `/tmp` 下几天没被访问的文件。进程还在跑，数据文件、pid 文件、`env.sh`、`nats.conf` 却会被删掉，Mongo 节点可能丢数据文件并持续报错。长期使用的环境请把 `ROOST_IT_HOME` 设到 `/tmp` 以外。
- 一个根目录只认它第一次 `up` 时的端口偏移。要换偏移，先用原来的偏移 `reset`，再用新偏移 `up`，或者换一个 `ROOST_IT_HOME`。
- 早期建的根目录没有 `port-offset` 文件，脚本只按偏移 0 处理它。
- `ROOST_IT_MONGO_CACHE_GB` 只在 mongod 启动时生效。已经在跑的节点要先 `down` 再 `up`。
- `up` 和 `heal` 会对 toxiproxy `POST /reset`，清掉所有代理上的毒，自建代理上的也一样。它们持锁运行时不要跑自己的故障用例。
- 没装 `toxiproxy-server` 时，多数网络故障用例会 skip。要让 `wiring/dataengine`、`wiring/nats` 的这类用例必跑，装上 toxiproxy 并设 `ROOST_IT_TOXIPROXY=1`。
- 进程被强杀后，验收锁目录可能残留，之后的全局命令都会以 2 拒绝。先用锁目录的修改时间和 `pgrep -fl 'test-remote-matrix|perf/remote.sh|dataengine-env.sh test'` 查清持有者，确认已经不在了，再手工 `rmdir`。
- Redis Cluster 套件和凭据套件在 CI 里都不会运行，只能在本机按上面的命令跑。
- `redis-cluster-suites.sh` 会往集群写键。键带每次运行的随机前缀，跑完会清理，但不要指向别人在用的集群。
