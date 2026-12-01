# 联盟服务短测

这组短测量的是 game-demo 联盟服务的三件事：路由 RPC 的延迟、起服预加载与路由续期的代价、game 经 Mirror 读联盟时对 Redis 的回源量。

结论有三条。测量时同一实例上同一方法的请求是串行处理的，加并发只增加排队时间。预加载时间约随联盟数线性增长，每个约 1.4ms。Mirror 回源量只取决于在读的不同 key 数和陈旧上限，与读取频率无关。

数据是单机、单轮、单样本，机器上同时有别的负载。延迟数字只能看量级，吞吐和回源量的规律可以参考。

## 测量环境

测量时间与版本：2026-11-04，基线 main `afd61beb`，加上本目录同一提交里的测试脚本与用例。

| 项 | 取值 |
| --- | --- |
| 机器 | macOS，Apple M5，10 核，32GB |
| 依赖 | `scripts/mirror-local.sh` 起的私有依赖，偏移 32000：Mongo 三节点副本集、NATS 三节点 JetStream、Redis 单机 |
| etcd | 测试脚本自己起 |
| 被测进程 | 生成的 game-demo 二进制，起真实进程 |
| 样本 | 单轮、单样本 |
| 机器负载 | load average 15～30，同时开着 IDE、Unity 和别的测试进程 |

因为机器上有别的负载，两轮之间的延迟可以相差 2 倍。下面路由 RPC 的表给出了两轮的数据。

## 复跑

```sh
ROOST_MIRROR_LOCAL_HOME=<私有目录> ROOST_MIRROR_LOCAL_OFFSET=32000 scripts/mirror-local.sh up
source <私有目录>/roost-dataengine-it/env.sh
ALLIANCE_E2E_PERF=1 ALLIANCE_E2E_RUN='^TestAllianceE2E(ShortPerf|MirrorRevalidation)$' scripts/test-alliance-e2e.sh
scripts/mirror-local.sh clean
```

`ALLIANCE_E2E_PERF_COUNTS` 选预加载的联盟数，缺省 `1000,10000`。

整轮约 25 分钟。其中 1 万个联盟的建盟约 9 分钟，转移约 6 分钟。

## 路由 RPC 延迟（`TestAllianceE2EShortPerf`）

四个 alliance 实例，64 个联盟分在各实例上。调用方是生成的路由 `BusClient`，带路由缓存。

| 调用 | 并发 | 第一轮 次/秒 · p50 / p99 | 第二轮 次/秒 · p50 / p99 |
| --- | --- | --- | --- |
| `Info`（读权威） | 1 | 90 · 9.3 / 35.7 ms | 51 · 17.5 / 48.3 ms |
| `Info`，联盟分在 4 个实例 | 16 | 214 · 36 / 228 ms | 149 · 69 / 306 ms |
| `Info`，同一个联盟（1 个实例） | 16 | 91 · 166 / 265 ms | 67 · 227 / 366 ms |
| `Join`（strict 写，入会） | 1 | 11 · 86 / 131 ms | 8 · 115 / 235 ms |
| `Join`，分在 4 个实例 | 16 | 24 · 317 ms / 2.2 s | 20 · 761 ms / 2.2 s |
| `Found`（建盟，队列组） | 16（4 实例） | 16～18 个/秒 | — |

测量时，总线按方法名哈希选 worker，所以同一实例上同一方法的请求是串行处理的。一个实例上 16 并发读 16 个不同联盟，也只有约 100 次/秒。同样条件下 `Join` 约 13 次/秒，`Found` 约 9 个/秒。

之后总线改成了按顺序键派发，改动前后的对照见 [rpc-dispatch-20261104](../rpc-dispatch-20261104/README.md)。总线改好以后，`Join` 分散到多个联盟仍然上不去。原因是实体锁错位和投影器的 effect 顺序，见 [alliance-join-20261105](../alliance-join-20261105/README.md)。

## 预加载与续期（`TestAllianceE2EShortPerf`）

测法：

1. 四个实例并发建盟。
2. 用 `alliance.transfer {count}` 把这些联盟全部转给 3000。
3. 3000 正常停机，再用同一个 sid 拉起。
4. 续期量取拉起后 30s 内 `remote_entity.route_renew_total{result="renewed"}` 的增量，折算成每 10s。

转移时 `ops.admin_timeout` 放宽到了 600s。测量时，它的缺省值 10s 在上万个实体时会超时。现在 `alliance.transfer` 按 owner 分页、按命令期限分批，答复带 `more: true` 时再调一次，缺省的 10s 就够用。

| owner 是 3000 的联盟数 | 预加载 | 起服到 ready | 常驻内存（预加载完 / 30s 后） | 续期 / 10s |
| --- | --- | --- | --- | --- |
| 1 000 | 1.7 s | 2.2 s | 65 / 45 MiB | 1 000 |
| 2 000（`TestAllianceE2EPreloadOrder`） | 2.0 s | 2.6 s | 71 MiB | — |
| 10 000 | 13.7 s | 14.0 s | 123 / 40 MiB | 10 000 |

预加载时间约随联盟数线性增长，每个约 1.4ms，并发上限 16。

常驻内存是 `ps` 看到的 RSS。30s 后比预加载刚完成时低，因为 GC 已经把内存还回去了。每个演示联盟只有几个成员，文档很小，这里的内存数字推不到大联盟上。

拉起后，只有预加载的联盟登记路由。守卫按需加载以后，每个同样每 10s 续一次。

转移本身约 25ms 一个：1882 个用了 46s，15447 个用了 5 分 57 秒。

## Mirror 回源（`TestAllianceE2EMirrorRevalidation`）

测法：起全栈，包括九个托管服务、alliance 两个实例、game 两个进程。20 个玩家在 game 1000 上每 250ms 读一次“我的公会”，持续 60s。每次读经过守卫和联盟两个 Mirror，读模式是 Monotonic。

Mirror 没有按来源区分的计数，所以回源量取的是 Redis `INFO commandstats` 里 `HGET` 的增量。L2 读取用的就是 `HGET`。再减去同样长度、没有读取的窗口里的底噪。两轮的底噪都是 0。

| `cached_max_staleness` | 读取次数 | 不同 key | HGET（回源） | 回源 / 秒 | guild_info p50 / p99 |
| --- | --- | --- | --- | --- | --- |
| 30s | 4780 | 21 | 42 | 0.7 | 0.30 / 1.7 ms |
| 5s | 4780 | 21 | 252 | 4.2 | 0.29 / 3.6 ms |

回源量正好等于“在读的不同 key 数 × 窗口 / 陈旧上限”：21 × 60 / 30 = 42，21 × 60 / 5 = 252。它和读取频率无关。推送正常时，读一直命中 L1。

所以 5s 的代价是：每个在读的 key 每 5 秒做一次 Redis `HGET`。10 万人在线、每人读自己的守卫和公会时，约 2 万次/秒。30s 时约 3 千多次/秒。单个 Redis 承受得住，但会占去可观的份额。

### 怎么选陈旧上限

game 读者推荐用 5s。这样推送中断时，读到的数据最多陈旧 5s，而不是 30s。Redis 和别的业务共用、余量紧时，留 30s。

game-demo 生成的 game 进程配置里，`remote_entity.cached_max_staleness` 现在是 5s。

## 限制

- 机器上同时有别的负载，两轮之间延迟可以相差 2 倍。延迟只作量级参考。
- 路由 RPC 的吞吐是在总线按方法名哈希派发时测的。总线现在按顺序键派发，同实例并发的数字要看 [rpc-dispatch-20261104](../rpc-dispatch-20261104/README.md)。
- 预加载的内存数字来自每个只有几个成员的演示联盟。大联盟的内存要另外测。
