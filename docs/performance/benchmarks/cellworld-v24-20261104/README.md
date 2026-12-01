# cellworld v2.4：战斗面板放在 Cell

这个目录存放 cellworld 把战斗面板（最大 HP、攻击、战力）和当前 HP 的权威放到 Cell 上的 Real 之后，修改前后的测试输出。修改前，新加的单测和端到端的 `panel_level_up` 步骤都是红的。修改后，端到端演练 12 步全部通过。

面板怎么用见 [cellworld 说明](../../../../gameplay/cellworld/README.md)里的“更新战斗面板”一节。

## 测量时间与版本

2026-11-04 在同一台 macOS 机器（Apple M5）上跑，设了 `GOWORK=off`。

## 文件

| 文件 | 内容 |
| --- | --- |
| `unit-red-before.txt` | cellworld 新用例在只有类型与 API 骨架时的输出（全部红） |
| `unit-red-stage2.txt` | 只做了“Enter 带面板”之后：面板命令、伤害、确认各自的红 |
| `demo-unit-red-before.txt` | 生成 game-demo 的单测：DAO 字段已加、映射与 mirror 打包未改时的输出 |
| `e2e-red-before.txt` | `scripts/test-seamless-demo.sh` 在修改前的代码 `dfbd77a6` 加新演练客户端上的输出（只有 `panel_level_up` 红） |
| `e2e-green.txt`、`e2e-green-evidence.json` | 修改后代码的端到端输出（12 步全部通过） |

## 运行环境

依赖是 `scripts/mirror-local.sh` 起的私有实例，端口偏移 34000。etcd 由 `scripts/test-seamless-demo.sh` 自己在 58379 端口起。

## 复跑端到端演练

把私有 Mongo 副本集、NATS 和 Redis 的地址填进环境变量，再指定一个绝对路径的输出目录：

```sh
ROOST_DATAENGINE_IT_MONGO_URI=… ROOST_DATAENGINE_IT_NATS_URL=… ROOST_DATAENGINE_IT_REDIS_ADDR=… \
ROOST_SEAMLESS_ETCD_PORT=58379 ROOST_SEAMLESS_OUT=/abs/dir scripts/test-seamless-demo.sh
```

演练输出和 `evidence.json` 会留在 `ROOST_SEAMLESS_OUT` 里。

## 限制

各进程的日志没有提交。端到端部分只有演练客户端的输出和 `e2e-green-evidence.json`。
