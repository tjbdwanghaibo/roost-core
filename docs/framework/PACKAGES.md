# 全包源码索引

这份索引列出 roost-core 里每个含 Go 文件的目录，告诉你它归哪篇文档讲，以及有多少实现文件和测试文件。改一个包之前，或者在代码里碰到一个陌生的包，先在这里查它的主说明。

## 怎么查

按包路径的第一段找到下面对应的小节。表里“主说明”一列链到讲这个包的文档。框架机制大多链到 `impl/` 下的实现篇，独立功能链到各自的专题文档或包里的 README。

顶层目录的分工：

| 目录 | 放什么 |
| --- | --- |
| framework | App、Entity、Nest、DataEngine、Sync、Remote、Saga 等服务器机制 |
| infra | 网络、存储驱动、基础数据结构与观测 |
| gameplay | 可选玩法能力，例如心跳、移动、状态、技能、战斗、空间 |
| service | account、match、session 等领域服务的实现 |
| wiring | 配置声明、依赖装配和启动接线 |
| codegen、cmd | 工程、协议、实体、DAO 等生成工具和命令行工具 |
| client、robot | 客户端协议、SDK 和场景验证 |
| internal | 只在仓库内部使用的辅助包和契约测试 |
| demo | game-demo 的可读模板，复用正式模块 |
| modules | `roost module add` 安装的业务模块源码 |
| examples、scripts | 示例程序，以及性能和物理对照用的工具 |

领域实现都在 service 下，wiring 只负责把它们接到 App 上。旧的 kit 路径和领域别名已经移除。目录划分的完整说明见[包目录与职责边界](PACKAGE-REORGANIZATION.md)。Gate 的接入方式见 [Gate 与 Game 接入](GATEWAY.md)，实现边界见 [独立 Gate：实现契约](GATEWAY-IMPLEMENTATION.md)。

## 怎么数

“实现文件”是目录下不以 `_test.go` 结尾的 Go 文件数，“测试文件”是 `_test.go` 文件数。统计时排除 `docs`、`testdata` 和以点开头的隐藏目录，示例、工具、带 build tag 的文件都算在内。

在仓库根目录重算：

```sh
find . -name '*.go' -not -path './.*' -not -path '*/testdata/*' -not -path '*/docs/*' \
  | sed 's|^\./||' \
  | awk -F/ '{d=$0; sub(/\/?[^\/]*$/, "", d); if (d == "") d = "."; if ($NF ~ /_test\.go$/) t[d]++; else i[d]++; all[d]} END {for (d in all) printf "%s\t%d\t%d\n", d, i[d], t[d]}' \
  | sort
```

每行输出“目录、实现文件数、测试文件数”。

## 根包与 framework

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [.](../..) | [其他包与公共基础设施](impl/14-foundation.md) | 0 | 17 |
| [framework/app](../../framework/app) | [App 与生命周期](impl/01-app-lifecycle.md) | 17 | 9 |
| [framework/app/buildinfo](../../framework/app/buildinfo) | [App 与生命周期](impl/01-app-lifecycle.md) | 1 | 1 |
| [framework/cache](../../framework/cache) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 12 | 8 |
| [framework/configdata](../../framework/configdata) | [配置、数据表与热更](impl/07-config.md) | 8 | 4 |
| [framework/configdata/rules](../../framework/configdata/rules) | [配置、数据表与热更](impl/07-config.md) | 1 | 1 |
| [framework/dataengine](../../framework/dataengine) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 13 | 7 |
| [framework/dataengine/engine](../../framework/dataengine/engine) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 26 | 27 |
| [framework/entity](../../framework/entity) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 39 | 21 |
| [framework/hotcode](../../framework/hotcode) | [配置、数据表与热更](impl/07-config.md) | 4 | 4 |
| [framework/hotcode/plugintest](../../framework/hotcode/plugintest) | [其他包与公共基础设施](impl/14-foundation.md) | 0 | 3 |
| [framework/internal/entitypermit](../../framework/internal/entitypermit) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 1 | 0 |
| [framework/manager](../../framework/manager) | [App 与生命周期](impl/01-app-lifecycle.md) | 2 | 3 |
| [framework/nest](../../framework/nest) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 28 | 46 |
| [framework/nest/entitytimer](../../framework/nest/entitytimer) | [时间与定时器](impl/10-time.md) | 2 | 4 |
| [framework/nest/nesttest](../../framework/nest/nesttest) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 1 | 0 |
| [framework/nestwal](../../framework/nestwal) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 12 | 14 |
| [framework/remoteentity](../../framework/remoteentity) | [Remote Entity 与 Mirror](impl/05-remote-mirror.md) | 31 | 52 |
| [framework/saga](../../framework/saga) | [Saga 长事务](impl/06-saga.md) | 22 | 29 |
| [framework/statslog](../../framework/statslog) | [观测、安全与运维](impl/11-observability.md) | 1 | 3 |
| [framework/sync/chunksync](../../framework/sync/chunksync) | [Chunk 同步与原生 PhysX](CHUNK-PHYSICS.md) | 2 | 2 |
| [framework/sync/entitysync](../../framework/sync/entitysync) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 20 | 14 |
| [framework/sync/entitysync/policy](../../framework/sync/entitysync/policy) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 19 | 21 |
| [framework/sync/frame](../../framework/sync/frame) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 3 | 3 |
| [framework/sync/lockstep](../../framework/sync/lockstep) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 10 | 9 |
| [framework/sync/nettransport](../../framework/sync/nettransport) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 9 | 3 |
| [framework/sync/syncbus](../../framework/sync/syncbus) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 4 | 3 |
| [framework/sync/syncbus/driver](../../framework/sync/syncbus/driver) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 2 | 5 |
| [framework/sync/syncbus/mirror](../../framework/sync/syncbus/mirror) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 1 | 2 |
| [framework/sync/syncstream](../../framework/sync/syncstream) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 8 | 4 |

## infra

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [infra/base/clock](../../infra/base/clock) | [时间与定时器](impl/10-time.md) | 2 | 2 |
| [infra/base/container](../../infra/base/container) | [其他包与公共基础设施](impl/14-foundation.md) | 4 | 2 |
| [infra/base/errcode](../../infra/base/errcode) | [观测、安全与运维](impl/11-observability.md) | 1 | 1 |
| [infra/base/fctx](../../infra/base/fctx) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 3 | 2 |
| [infra/base/featureflag](../../infra/base/featureflag) | [配置、数据表与热更](impl/07-config.md) | 1 | 1 |
| [infra/base/goroutine](../../infra/base/goroutine) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 7 | 3 |
| [infra/base/index](../../infra/base/index) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 1 |
| [infra/base/lifecycle](../../infra/base/lifecycle) | [App 与生命周期](impl/01-app-lifecycle.md) | 2 | 2 |
| [infra/base/lock](../../infra/base/lock) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 3 | 4 |
| [infra/base/misc](../../infra/base/misc) | [其他包与公共基础设施](impl/14-foundation.md) | 2 | 1 |
| [infra/base/safemap](../../infra/base/safemap) | [其他包与公共基础设施](impl/14-foundation.md) | 5 | 3 |
| [infra/base/security](../../infra/base/security) | [观测、安全与运维](impl/11-observability.md) | 3 | 2 |
| [infra/base/spatial](../../infra/base/spatial) | [游戏技能、战斗与空间](impl/08-skill.md) | 5 | 1 |
| [infra/base/timer](../../infra/base/timer) | [时间与定时器](impl/10-time.md) | 1 | 4 |
| [infra/base/worker](../../infra/base/worker) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 3 | 3 |
| [infra/network/bus](../../infra/network/bus) | [Remote Entity 与 Mirror](impl/05-remote-mirror.md) | 10 | 10 |
| [infra/network/etcd](../../infra/network/etcd) | [其他包与公共基础设施](impl/14-foundation.md) | 8 | 2 |
| [infra/network/etcd/driver](../../infra/network/etcd/driver) | [其他包与公共基础设施](impl/14-foundation.md) | 7 | 8 |
| [infra/network/gateway](../../infra/network/gateway) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 22 | 7 |
| [infra/network/httpclient](../../infra/network/httpclient) | [观测、安全与运维](impl/11-observability.md) | 1 | 1 |
| [infra/network/httpserver](../../infra/network/httpserver) | [观测、安全与运维](impl/11-observability.md) | 3 | 3 |
| [infra/network/nats](../../infra/network/nats) | [其他包与公共基础设施](impl/14-foundation.md) | 9 | 1 |
| [infra/network/nats/driver](../../infra/network/nats/driver) | [其他包与公共基础设施](impl/14-foundation.md) | 9 | 9 |
| [infra/network/ownerroute](../../infra/network/ownerroute) | [Remote Entity 与 Mirror](impl/05-remote-mirror.md) | 2 | 1 |
| [infra/network/playeraccess](../../infra/network/playeraccess) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 1 | 1 |
| [infra/network/servicerpc](../../infra/network/servicerpc) | [次核心：Service 领域能力](impl/09-services.md) | 4 | 3 |
| [infra/network/webroute](../../infra/network/webroute) | [观测、安全与运维](impl/11-observability.md) | 1 | 2 |
| [infra/network/wsconn](../../infra/network/wsconn) | [Gate 与 Game 接入](GATEWAY.md) | 1 | 1 |
| [infra/observe/admin](../../infra/observe/admin) | [观测、安全与运维](impl/11-observability.md) | 1 | 2 |
| [infra/observe/failurelog](../../infra/observe/failurelog) | [观测、安全与运维](impl/11-observability.md) | 1 | 2 |
| [infra/observe/health](../../infra/observe/health) | [观测、安全与运维](impl/11-observability.md) | 1 | 1 |
| [infra/observe/log](../../infra/observe/log) | [观测、安全与运维](impl/11-observability.md) | 4 | 1 |
| [infra/observe/metrics](../../infra/observe/metrics) | [观测、安全与运维](impl/11-observability.md) | 2 | 1 |
| [infra/observe/ops](../../infra/observe/ops) | [观测、安全与运维](impl/11-observability.md) | 1 | 3 |
| [infra/observe/servicemetrics](../../infra/observe/servicemetrics) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 1 |
| [infra/physics/physx](../../infra/physics/physx) | [Chunk 同步与原生 PhysX](CHUNK-PHYSICS.md) | 3 | 1 |
| [infra/storage/migration](../../infra/storage/migration) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 1 |
| [infra/storage/mongo](../../infra/storage/mongo) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 8 | 0 |
| [infra/storage/mongo/driver](../../infra/storage/mongo/driver) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 4 | 5 |
| [infra/storage/mongo/mongotest](../../infra/storage/mongo/mongotest) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 2 | 4 |
| [infra/storage/redis](../../infra/storage/redis) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 7 | 1 |
| [infra/storage/redis/driver](../../infra/storage/redis/driver) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 7 | 6 |
| [infra/storage/redis/redistest](../../infra/storage/redis/redistest) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 1 | 1 |
| [infra/storage/versionstore](../../infra/storage/versionstore) | [核心：DataEngine 持久化](impl/03-dataengine.md) | 6 | 7 |

## gameplay

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [gameplay/actionflow](../../gameplay/actionflow) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 8 | 6 |
| [gameplay/ai](../../gameplay/ai) | [其他包与公共基础设施](impl/14-foundation.md) | 9 | 6 |
| [gameplay/ai/decision](../../gameplay/ai/decision) | [配置驱动的实体 AI](AI-DECISIONS.md) | 5 | 2 |
| [gameplay/attribute](../../gameplay/attribute) | [游戏技能、战斗与空间](impl/08-skill.md) | 2 | 1 |
| [gameplay/cellworld](../../gameplay/cellworld) | [CellWorld](../../gameplay/cellworld/README.md) | 23 | 23 |
| [gameplay/heartbeat](../../gameplay/heartbeat) | [时间与定时器](impl/10-time.md) | 5 | 6 |
| [gameplay/heartbeat/internal/bench](../../gameplay/heartbeat/internal/bench) | [时间与定时器](impl/10-time.md) | 6 | 5 |
| [gameplay/level](../../gameplay/level) | [通用关卡组件](LEVEL-COMPONENT.md) | 7 | 7 |
| [gameplay/movement](../../gameplay/movement) | [时间与定时器](impl/10-time.md) | 4 | 11 |
| [gameplay/physics](../../gameplay/physics) | [Chunk 同步与原生 PhysX](CHUNK-PHYSICS.md) | 10 | 10 |
| [gameplay/regionsummary](../../gameplay/regionsummary) | [普通地图的区域层](REGION-SUMMARY.md) | 1 | 1 |
| [gameplay/skill](../../gameplay/skill) | [游戏技能、战斗与空间](impl/08-skill.md) | 157 | 56 |
| [gameplay/skill/combat](../../gameplay/skill/combat) | [游戏技能、战斗与空间](impl/08-skill.md) | 5 | 1 |
| [gameplay/skill/combatcomponent](../../gameplay/skill/combatcomponent) | [游戏技能、战斗与空间](impl/08-skill.md) | 7 | 11 |
| [gameplay/skill/examples/combat](../../gameplay/skill/examples/combat) | [游戏技能、战斗与空间](impl/08-skill.md) | 1 | 0 |
| [gameplay/skill/examples/fireball](../../gameplay/skill/examples/fireball) | [游戏技能、战斗与空间](impl/08-skill.md) | 1 | 0 |
| [gameplay/skill/examples/statusbridge](../../gameplay/skill/examples/statusbridge) | [游戏技能、战斗与空间](impl/08-skill.md) | 1 | 0 |
| [gameplay/skill/integration/sync-e2e](../../gameplay/skill/integration/sync-e2e) | [其他包与公共基础设施](impl/14-foundation.md) | 0 | 2 |
| [gameplay/skill/skillcompose](../../gameplay/skill/skillcompose) | [游戏技能、战斗与空间](impl/08-skill.md) | 15 | 4 |
| [gameplay/skill/skillsync](../../gameplay/skill/skillsync) | [游戏技能、战斗与空间](impl/08-skill.md) | 10 | 8 |
| [gameplay/state](../../gameplay/state) | [时间与定时器](impl/10-time.md) | 4 | 2 |
| [gameplay/terrain](../../gameplay/terrain) | [可编辑地形底座](../../gameplay/terrain/README.md) | 10 | 10 |
| [gameplay/timedomain](../../gameplay/timedomain) | [时间与定时器](impl/10-time.md) | 1 | 2 |
| [gameplay/worldtbs](../../gameplay/worldtbs) | [WorldTBS 区域并行回合战斗](WORLD-TBS.md) | 15 | 15 |
| [gameplay/worldtbs/examples/fieldbattle](../../gameplay/worldtbs/examples/fieldbattle) | [WorldTBS 参考战斗回放](WORLD-TBS-FIELD-REPLAY.md) | 4 | 2 |

## service

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [service/account](../../service/account) | [次核心：Service 领域能力](impl/09-services.md) | 22 | 15 |
| [service/activity](../../service/activity) | [次核心：Service 领域能力](impl/09-services.md) | 10 | 8 |
| [service/chat](../../service/chat) | [次核心：Service 领域能力](impl/09-services.md) | 8 | 5 |
| [service/directory](../../service/directory) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 2 |
| [service/global](../../service/global) | [次核心：Service 领域能力](impl/09-services.md) | 7 | 2 |
| [service/lobby](../../service/lobby) | [大厅服 lobby](LOBBY.md) | 7 | 3 |
| [service/mail](../../service/mail) | [次核心：Service 领域能力](impl/09-services.md) | 11 | 15 |
| [service/match](../../service/match) | [次核心：Service 领域能力](impl/09-services.md) | 9 | 4 |
| [service/physicsroom](../../service/physicsroom) | [物理房间 service](PHYSICS-ROOM-SERVICE.md) | 9 | 5 |
| [service/platform](../../service/platform) | [次核心：Service 领域能力](impl/09-services.md) | 9 | 7 |
| [service/rank](../../service/rank) | [次核心：Service 领域能力](impl/09-services.md) | 8 | 5 |
| [service/relay](../../service/relay) | [转发服 relay](RELAY.md) | 4 | 2 |
| [service/relay/token](../../service/relay/token) | [转发服 relay](RELAY.md) | 1 | 1 |
| [service/session](../../service/session) | [次核心：Service 领域能力](impl/09-services.md) | 9 | 5 |

## wiring

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [wiring](../../wiring) | [其他包与公共基础设施](impl/14-foundation.md) | 0 | 2 |
| [wiring/account](../../wiring/account) | [次核心：Service 领域能力](impl/09-services.md) | 5 | 3 |
| [wiring/activity](../../wiring/activity) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 3 |
| [wiring/chat](../../wiring/chat) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 2 |
| [wiring/configdata](../../wiring/configdata) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 1 |
| [wiring/dataengine](../../wiring/dataengine) | [次核心：Wiring 装配](impl/13-wiring.md) | 5 | 11 |
| [wiring/directory](../../wiring/directory) | [次核心：Service 领域能力](impl/09-services.md) | 1 | 1 |
| [wiring/entitylifecycle](../../wiring/entitylifecycle) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 0 |
| [wiring/entitytimer](../../wiring/entitytimer) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 1 |
| [wiring/etcd](../../wiring/etcd) | [次核心：Wiring 装配](impl/13-wiring.md) | 2 | 4 |
| [wiring/examples/split](../../wiring/examples/split) | [次核心：Service 领域能力](impl/09-services.md) | 4 | 3 |
| [wiring/gate](../../wiring/gate) | [Gate 与 Game 接入](GATEWAY.md) | 5 | 9 |
| [wiring/global](../../wiring/global) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 1 |
| [wiring/heartbeat](../../wiring/heartbeat) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 1 |
| [wiring/integration](../../wiring/integration) | [次核心：Service 领域能力](impl/09-services.md) | 1 | 4 |
| [wiring/internal/configschemagen](../../wiring/internal/configschemagen) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 0 |
| [wiring/lobby](../../wiring/lobby) | [大厅服 lobby](LOBBY.md) | 2 | 1 |
| [wiring/lock](../../wiring/lock) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 1 |
| [wiring/mail](../../wiring/mail) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 5 |
| [wiring/manager](../../wiring/manager) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 2 |
| [wiring/match](../../wiring/match) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 1 |
| [wiring/mods](../../wiring/mods) | [次核心：Wiring 装配](impl/13-wiring.md) | 8 | 1 |
| [wiring/modulehost](../../wiring/modulehost) | [次核心：Wiring 装配](impl/13-wiring.md) | 2 | 2 |
| [wiring/mongo](../../wiring/mongo) | [次核心：Wiring 装配](impl/13-wiring.md) | 2 | 6 |
| [wiring/nats](../../wiring/nats) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 5 |
| [wiring/nest](../../wiring/nest) | [次核心：Wiring 装配](impl/13-wiring.md) | 2 | 4 |
| [wiring/ops](../../wiring/ops) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 3 |
| [wiring/physicsroom](../../wiring/physicsroom) | [物理房间 service](PHYSICS-ROOM-SERVICE.md) | 7 | 6 |
| [wiring/physicsroom/cmd/physicsroom-local](../../wiring/physicsroom/cmd/physicsroom-local) | [物理房间 service](PHYSICS-ROOM-SERVICE.md) | 1 | 1 |
| [wiring/platform](../../wiring/platform) | [次核心：Service 领域能力](impl/09-services.md) | 4 | 3 |
| [wiring/rank](../../wiring/rank) | [次核心：Service 领域能力](impl/09-services.md) | 3 | 1 |
| [wiring/redis](../../wiring/redis) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 3 |
| [wiring/relay](../../wiring/relay) | [转发服 relay](RELAY.md) | 2 | 4 |
| [wiring/remoteentity](../../wiring/remoteentity) | [次核心：Wiring 装配](impl/13-wiring.md) | 5 | 5 |
| [wiring/saga](../../wiring/saga) | [次核心：Wiring 装配](impl/13-wiring.md) | 4 | 3 |
| [wiring/selfsync](../../wiring/selfsync) | [次核心：Wiring 装配](impl/13-wiring.md) | 2 | 4 |
| [wiring/session](../../wiring/session) | [次核心：Service 领域能力](impl/09-services.md) | 4 | 2 |
| [wiring/sidmerge](../../wiring/sidmerge) | [Player 跨机迁移与合服](PLAYER-MIGRATION.md) | 5 | 3 |
| [wiring/statslog](../../wiring/statslog) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 1 |
| [wiring/syncbus](../../wiring/syncbus) | [次核心：Wiring 装配](impl/13-wiring.md) | 1 | 5 |
| [wiring/web](../../wiring/web) | [次核心：Wiring 装配](impl/13-wiring.md) | 2 | 1 |

## codegen 与 cmd

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [cmd/glsvet](../../cmd/glsvet) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 5 | 5 |
| [cmd/mongocheck](../../cmd/mongocheck) | [其他包与公共基础设施](impl/14-foundation.md) | 2 | 1 |
| [cmd/walinspect](../../cmd/walinspect) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [cmd/worldtbs-replay](../../cmd/worldtbs-replay) | [WorldTBS 参考战斗回放](WORLD-TBS-FIELD-REPLAY.md) | 1 | 2 |
| [codegen/cmd/attribute](../../codegen/cmd/attribute) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/cfggen](../../codegen/cmd/cfggen) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/dao](../../codegen/cmd/dao) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/entity](../../codegen/cmd/entity) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/errcode](../../codegen/cmd/errcode) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/nest](../../codegen/cmd/nest) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/project](../../codegen/cmd/project) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/protocol](../../codegen/cmd/protocol) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/roost](../../codegen/cmd/roost) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/servicerpc](../../codegen/cmd/servicerpc) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/tablegen](../../codegen/cmd/tablegen) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/cmd/webroute](../../codegen/cmd/webroute) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/internal/attribute](../../codegen/internal/attribute) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 5 | 3 |
| [codegen/internal/cfggen](../../codegen/internal/cfggen) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 3 |
| [codegen/internal/dao](../../codegen/internal/dao) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 15 | 10 |
| [codegen/internal/entity](../../codegen/internal/entity) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 15 | 12 |
| [codegen/internal/entityowner](../../codegen/internal/entityowner) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/internal/errcode](../../codegen/internal/errcode) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 3 | 4 |
| [codegen/internal/genutil](../../codegen/internal/genutil) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 2 | 0 |
| [codegen/internal/marker](../../codegen/internal/marker) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 2 | 2 |
| [codegen/internal/nest](../../codegen/internal/nest) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 8 | 8 |
| [codegen/internal/project](../../codegen/internal/project) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 1 |
| [codegen/internal/protocol](../../codegen/internal/protocol) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 13 | 7 |
| [codegen/internal/registry](../../codegen/internal/registry) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 4 | 2 |
| [codegen/internal/roost](../../codegen/internal/roost) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 83 | 88 |
| [codegen/internal/roost/cmd/attributeruntime](../../codegen/internal/roost/cmd/attributeruntime) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [codegen/internal/servicerpc](../../codegen/internal/servicerpc) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 6 | 4 |
| [codegen/internal/tablegen](../../codegen/internal/tablegen) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 5 | 8 |
| [codegen/internal/webroute](../../codegen/internal/webroute) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 3 | 2 |

## client 与 robot

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [client/dotnet/Roost.Client.Terrain.Tests/Fixtures](../../client/dotnet/Roost.Client.Terrain.Tests/Fixtures) | [可编辑地形底座](../../gameplay/terrain/README.md) | 0 | 1 |
| [client/relay](../../client/relay) | [开房间场景的 Go SDK](../../client/relay/README.md) | 3 | 5 |
| [client/wire](../../client/wire) | [核心：Sync、Lockstep 与客户端](impl/04-sync.md) | 3 | 4 |
| [robot](../../robot) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 5 | 5 |
| [robot/action](../../robot/action) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 4 | 2 |
| [robot/loadtest](../../robot/loadtest) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 5 | 2 |
| [robot/protocol](../../robot/protocol) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 1 |
| [robot/runner](../../robot/runner) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 3 |
| [robot/scenario](../../robot/scenario) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 2 | 1 |
| [robot/session](../../robot/session) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 2 | 2 |
| [robot/transport](../../robot/transport) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 3 | 2 |

## internal

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [internal/companioncontract](../../internal/companioncontract) | [Entity 伴生](ENTITY-COMPANIONS.md) | 0 | 3 |
| [internal/configfile](../../internal/configfile) | [配置、数据表与热更](impl/07-config.md) | 1 | 1 |
| [internal/configschema](../../internal/configschema) | [配置、数据表与热更](impl/07-config.md) | 5 | 1 |
| [internal/hoptrace](../../internal/hoptrace) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 1 |
| [internal/nativelockcontract](../../internal/nativelockcontract) | [核心：Nest 调度与实体](impl/02-nest-entity.md) | 0 | 1 |
| [internal/operation](../../internal/operation) | [其他包与公共基础设施](impl/14-foundation.md) | 2 | 2 |
| [internal/peergroupcontract](../../internal/peergroupcontract) | [对等实体组](ENTITY-PEER-GROUPS.md) | 0 | 5 |
| [internal/rangecontract](../../internal/rangecontract) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [internal/stopcontract](../../internal/stopcontract) | [App 与生命周期](impl/01-app-lifecycle.md) | 1 | 1 |

## demo、modules、examples 与 scripts

| 包路径 | 主说明 | 实现文件 | 测试文件 |
| --- | --- | ---: | ---: |
| [demo](../../demo) | [次核心：Codegen 与工程工具](impl/12-codegen.md) | 1 | 0 |
| [examples/configgen](../../examples/configgen) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [examples/configgen/cfg](../../examples/configgen/cfg) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [examples/lubanreal](../../examples/lubanreal) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [examples/lubanreal/gen](../../examples/lubanreal/gen) | [其他包与公共基础设施](impl/14-foundation.md) | 3 | 0 |
| [examples/robotdemo](../../examples/robotdemo) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [modules](../../modules) | [业务模块](../../modules/README.md) | 1 | 0 |
| [scripts/perf/mongo-ceiling](../../scripts/perf/mongo-ceiling) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [scripts/perf/nest-msg](../../scripts/perf/nest-msg) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 1 |
| [scripts/perf/sync-aoi](../../scripts/perf/sync-aoi) | [其他包与公共基础设施](impl/14-foundation.md) | 7 | 3 |
| [scripts/perf/tailtrace](../../scripts/perf/tailtrace) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 1 |
| [scripts/perf/tailtrace/burst](../../scripts/perf/tailtrace/burst) | [其他包与公共基础设施](impl/14-foundation.md) | 1 | 0 |
| [scripts/perf/worldtbs/ab](../../scripts/perf/worldtbs/ab) | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) | 1 | 0 |
| [scripts/perf/worldtbs/soak](../../scripts/perf/worldtbs/soak) | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) | 3 | 0 |
| [scripts/perf/worldtbs/sweep](../../scripts/perf/worldtbs/sweep) | [WorldTBS 性能工具](../../scripts/perf/worldtbs/README.md) | 1 | 0 |
| [scripts/physics/comparison-host](../../scripts/physics/comparison-host) | [物理房间 service](PHYSICS-ROOM-SERVICE.md) | 1 | 0 |
| [scripts/physics/level-drill](../../scripts/physics/level-drill) | [物理房间 service](PHYSICS-ROOM-SERVICE.md) | 1 | 0 |

## 限制

- 表里的数字是某一时刻的统计，代码变了就会过时。要准确数字，用上面的命令重算。
- 这里按目录计数，和 `go list ./...` 列出的构建包数量对不上：示例、工具、平台文件和带 build tag 的文件都算在内。
- `examples`、`gameplay/skill/examples`、`gameplay/skill/integration/sync-e2e`、`scripts/perf/tailtrace` 各有自己的 `go.mod`，在仓库根目录跑 `go list ./...` 不会列出它们，表里照样计入。
- 测试文件数是文件个数，不是测试用例数。
