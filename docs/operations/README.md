# 运维与上线

本分区面向即将把 Roost 集群推向测试服与正式服的工程师和运维人员，涵盖监控指标与排障端点、在线管理（GM）命令、区服搬机/合服/玩家换服流程，以及业务 DAO 结构演进时的离线数据迁移。

## 上线前运维检查清单

1. **核对版本已知限制与验证边界**：上线前逐项确认当前版本在升级兼容、Gate Dual、Relay DL1、Lockstep、Saga 回执窗口、WorldTBS 与物理房间上的明确约束及未实测项，详见 [已知限制与验证边界](../reference/known-limits.md)。
2. **开启可观测端点**：在服务配置中启用 `ops`，接通 `/metrics`（Prometheus 抓取）、`/healthz`、`/readyz` 与受控 `/admin` 运维命令，详见 [观测、安全与运维](observability-guide.md)。
3. **配置核心告警基线**：对照框架内置指标清单，重点监控 Nest 队列积压、WAL 刷盘延迟与 Fence 事件、EntitySync 丢弃/等待空位以及 Lockstep 恢复失败（注意按 `transfer="recovery"` 区分强制恢复与后台下载），详见 [可观测性规范与指标清单](observability.md)。
4. **核对区服入口与统计**：对新部署，在同一 `account.key_prefix` 下核对 etcd 持久区服、短租约公网入口、Redis 与当前 Game 的人数。清单读错是故障，人数缺失是未知；不要把任何一个当零。见[从空工程到选服](server-state-storage.md)。
5. **演练数据与区服变更 SOP**：在发布涉及 DAO 结构调整的版本前，先在预发环境演练离线 Schema 迁移与回滚；规划合服、搬机或修改 Mongo 库名前缀时，务必先停写并确认本地 WAL 全部排空。

## 文档目录

### 可观测性与排障
| 文档 | 核心内容 |
| --- | --- |
| [观测、安全与运维](observability-guide.md) | 启用 ops 端点、接入自定义业务指标、配置健康检查、结构化日志与 GM 管理命令 |
| [可观测性规范与指标清单](observability.md) | 指标命名约定、Prometheus 导出方式以及全框架内置 Counter/Gauge/Histogram 完整清单与告警建议 |

### 数据演进与区服迁移
| 文档 | 核心内容 |
| --- | --- |
| [区服状态：新部署接入、选服与验收](server-state-storage.md) | 01–11 当前实现：etcd 区服卡与租约、静态入口、Game 去重在线、Redis 注册/建角、live/periodic、Portal 与运维 CLI；含逐项验收和替换前的历史盘点，不含旧目录导入 |
| [静态 Player 迁移](player-migration.md) | 四类运维操作全流程：整服 SID 搬机、修改 DAO 库名映射、别名合服与单个玩家跨服换服 |
| [业务 Schema 变更](schema-migration.md) | DAO 持久字段改名、拆分或改型时的离线迁移流程（`plan` / `apply` / `verify` / `rollback`） |

## 常见线上运维场景速查

| 线上现象或需求 | 优先动作 | 参考入口 |
| --- | --- | --- |
| 进程请求变慢、锁等待升高或队列拒绝 | 抓取 `/metrics` 中的 Nest 队列与耗时指标，结合结构化日志定位热点实体 | [观测、安全与运维](observability-guide.md) · [指标清单](observability.md) |
| WAL 异常触发 Fence 或磁盘故障 | 立即摘除流量，待进程退出并修复磁盘后按 WAL 恢复，切勿强删未投影日志 | [DataEngine 持久化](../core/dataengine.md) |
| Portal 空清单、无地址或人数未知 | 分别查持久卡、动态租约/静态入口、人数来源与 `known`。即使恢复人数也不会替你登记一个服 | [区服状态与故障语义](server-state-storage.md) |
| 新版本需要调整 DAO 字段结构 | 全服停写、备份数据库，按 `plan → apply → verify` 离线执行迁移 | [业务 Schema 变更](schema-migration.md) |
| 需要合服、整服搬机或单玩家转服 | 校验单实例锁与 WAL 排空状态，使用对应迁移工具按清单逐步核对 | [静态 Player 迁移](player-migration.md) |

## 配套工具与延伸参考

- **上线前必核限制与边界**：各子系统兼容性约束、运行时边界与当前版本未实测项见 [已知限制与验证边界](../reference/known-limits.md)。
- **内置运维命令行模板**：`game-demo` 提供了可直接参考的 `cmd/schemamigrate`、`cmd/sidmove`、`cmd/sidmerge` 与 `cmd/accountctl` 工具源码，详见 [game-demo 目录说明](../../demo/README.md)。
- **性能基线与容量摸底**：上线前压测基线与弱网对比数据见 [性能文档](../performance/README.md)。
- **MongoDB 库名前缀规则**：多工程共库隔离配置（`mongo.database_prefix`）与变更注意点见 [Wiring 装配](../services/wiring.md)。
- **优雅停机与单实例锁**：排查停机排空耗时或主备切换行为，见 [App 与生命周期](../core/app-lifecycle.md)。
