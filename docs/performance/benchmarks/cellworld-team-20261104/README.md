# cellworld 跨 Base 队伍面板的测试输出

这个目录保存 cellworld 队伍面板的修前和修后测试输出。**队伍面板**让连在不同 Base 上的队员互相看见。最终的端到端演练 14 步全部通过，包括跨 Base 读写同一支队伍。这里只有功能测试的输出，没有性能数字。

## 测量时间与环境

所有输出都在 2026-11-04 产生，同一台 macOS 机器（Apple M5），`GOWORK=off`。端到端输出用 [scripts/test-seamless-demo.sh](../../../../scripts/test-seamless-demo.sh) 跑，私有依赖由 `scripts/mirror-local.sh` 提供。`e2e-red-before.txt`、`e2e-green.txt`、`e2e-after-remote-fix.txt` 开头的注释写了当时的端口偏移和 etcd 端口。

## 文件

| 文件 | 内容 |
| --- | --- |
| `mirror-hold-red-before.txt` | `policy.MirrorItem.Hold` 字段已加、`Expire` 还按 TTL 时 `TestMirrorHoldOverridesTTLPerItem` 的输出 |
| `unit-red-before.txt` | cellworld 队伍面板用例在只有类型、线上消息与 API 骨架时的输出（全部红） |
| `unit-red-stage2.txt` | 快照、保留时间、组关系视野做了，通知与重读还没做时：通知、重读、重启后重读各自的红 |
| `demo-unit-red-before.txt` | 生成 game-demo 的单测：Team 成员表方法不做事、Player 只记队伍 ID、队伍面板字段没映射、`scene.partition.team` 不校验时的输出 |
| `e2e-first-run-fenced.txt` | 第一次端到端：建队后没有切 Remote 共享模式，p6 在另一个 Base 上接受邀请被 fence 拒绝 |
| `e2e-red-before.txt` | 修前端到端：组队协议、Team、共享模式都在，但服务里不配 `GroupView`，队伍面板关闭。`team_panel` 红，p1 看不到 p6。同一次 `base_restart` 也红，这是误报，见下面的限制 |
| `e2e-cross-base-write-conflict.txt` | 全部实现后的端到端：队伍面板断言都通过，最后 p1（sid 1000）在 p6（sid 1004）写过 Team 之后读同一支队伍，得到 `state version conflict`。这个问题已由 main 上的 `e12e3dc8` 修复 |
| `e2e-green.txt`、`e2e-green-evidence.json` | 合入 main 前的端到端输出：13 步通过，`team_roster_cross_base` 标为已知失败（EXPECTED-FAIL） |
| `e2e-after-remote-fix.txt`、`e2e-after-remote-fix-evidence.json` | 合入含 Remote 修复 `e12e3dc8` 的 main、去掉 `-expect-fail` 之后的端到端：14 步全部通过，`team_roster_cross_base` ok |

## 复跑

cellworld 的队伍面板用例：

```sh
GOWORK=off go test -count=1 -run TestGroup ./gameplay/cellworld/
```

mirror 的保留时间用例：

```sh
GOWORK=off go test -count=1 -run TestMirrorHoldOverridesTTLPerItem ./framework/sync/entitysync/policy/
```

端到端演练需要你自己给出私有的 Mongo 副本集、NATS JetStream 和 Redis，etcd 由脚本在私有端口上自己起：

```sh
ROOST_DATAENGINE_IT_MONGO_URI=… ROOST_DATAENGINE_IT_NATS_URL=… ROOST_DATAENGINE_IT_REDIS_ADDR=… \
ROOST_SEAMLESS_ETCD_PORT=58379 ROOST_SEAMLESS_OUT=/abs/dir scripts/test-seamless-demo.sh
```

脚本开头的注释说明了各个进程的分工和其他环境变量。

## 限制

- 修前的几份输出跑在未提交的骨架代码上，检出某个提交复现不出来。
- `demo-unit-red-before.txt` 来自当时生成的 game-demo。之后 Team 实体和队伍面板的两个 `scene.partition` 配置键已迁进 `modules/team`，现在生成的工程里没有 `game/entities/team` 包，这份输出无法照原样复跑。
- 现在的 `scripts/test-seamless-demo.sh` 比当时多了几步，复跑得到的步数和这里的 14 步对不上。
- `e2e-red-before.txt` 里 `base_restart` 的失败是误报：那一步原有的断言按字面 1200 比较位置，而 walkTo 会越过 40。
- `e2e-first-run-fenced.txt` 和 `e2e-cross-base-write-conflict.txt` 是修复前的中间结果。跨 Base 写同一支队伍的版本冲突要在包含 `e12e3dc8` 的代码上才会消失。
- 端到端各进程的日志没有随仓库发布，这里只有演练输出和对应的 JSON 汇总。
