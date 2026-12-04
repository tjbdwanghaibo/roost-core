# 内部实现导读

本分区面向准备阅读 Roost 核心源码、定位疑难并发/持久化问题或向仓库提交 PR 的贡献者。全部 15 篇文档按子系统编号组织，每一篇均聚焦三件事：**必须守住的底层契约（不变量）**、**核心源码文件定位**以及**改动后的针对性回归测试命令**。

## 动手改源码前的检查顺序

1. 先读 [00 总览与端到端设计](00-overview.md)，确认 Nest、DataEngine、Sync 三大核心之间的依赖方向和单向边界（仓库根目录的 `dependency_boundary_test.go` 在 CI 中强制校验）。
2. 定位具体子系统对应的实现文档，在修改代码前先核对文档中的契约清单与并发/失败检查项。
3. 改动并发、锁域、WAL 恢复或同步链路后，务必结合对应文档给出的 `-race` 测试命令进行回归，并在修改生成器后执行完整工程生成验证。

## 文档目录（00 – 14）

### 核心运行时内核
| 编号 | 文档 | 覆盖范围与源码重点 |
| --- | --- | --- |
| 00 | [总览与端到端设计](00-overview.md) | 三大核心依赖边界、端到端请求路径以及并发/恢复改动检查清单 |
| 01 | [App 与生命周期](01-app-lifecycle.md) | `framework/app` 与 `infra/base/lifecycle` 的启停编排、单实例锁与 fail-stop |
| 02 | [Nest 调度与实体](02-nest-entity.md) | `framework/nest` 与 `framework/entity` 的三池调度、锁排序、伴生/对等组与回滚 |
| 03 | [DataEngine 持久化](03-dataengine.md) | `framework/dataengine`、`nestwal`、`cache` 与 Mongo/Redis 驱动的 WAL 投影与恢复 |
| 04 | [Sync、Lockstep 与客户端](04-sync.md) | `framework/sync/*`、`infra/network/gateway` 与 `client/wire` 的增量下发及帧同步 |
| 05 | [Remote Entity 与 Mirror](05-remote-mirror.md) | `framework/remoteentity`、`infra/network/bus`、`ownerroute` 的权威写入与快照复制 |
| 06 | [Saga 长事务](06-saga.md) | `framework/saga` 的 JetStream 分区日志、单写者协调器、收件箱与补偿执行 |

### 配置、玩法与领域服务
| 编号 | 文档 | 覆盖范围与源码重点 |
| --- | --- | --- |
| 07 | [配置、数据表与热更](07-config.md) | `framework/configdata`、`hotcode` 与 `featureflag` 的不可变快照、校验及回滚 |
| 08 | [游戏技能、战斗与空间](08-skill.md) | `gameplay/skill`、`attribute` 与 `infra/base/spatial` 的编译器、运行时与驱动边界 |
| 09 | [Service 领域能力](09-services.md) | `service/*`、`servicerpc` 与 `servicemetrics` 的领域实现与 RPC 生成契约 |
| 10 | [时间与定时器](10-time.md) | `infra/base/clock`、`timer`、`entitytimer`、`heartbeat`、`movement` 与时间域 |

### 运维、工具链与公共设施
| 编号 | 文档 | 覆盖范围与源码重点 |
| --- | --- | --- |
| 11 | [观测、安全与运维](11-observability.md) | `infra/observe/*`、`security`、`errcode` 与 HTTP 服务端/客户端的实现与契约 |
| 12 | [Codegen 与工程工具](12-codegen.md) | `codegen/`、`demo/`、`robot/` 与 `cmd/glsvet` 的生成器契约与黄金测试体系 |
| 13 | [Wiring 装配](13-wiring.md) | `wiring/*` 各 Mod 与运行实现的映射关系、装配不变量与配置校验测试 |
| 14 | [其他包与公共基础设施](14-foundation.md) | `gameplay/ai`、容器/索引/`safemap`、etcd/NATS 驱动及迁移注册表的契约与测试 |

如需按具体 Go 包路径反查所属文档及文件数量统计，可直接检索 [全包源码索引](../reference/packages.md)。
