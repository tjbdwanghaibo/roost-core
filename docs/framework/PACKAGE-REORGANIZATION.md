# 包目录与职责边界

这篇说明 roost-core 的顶层目录各管什么，以及新代码该放进哪个目录。加功能、找某个机制在哪个包，或者拿不准一段代码该归 `service` 还是 `wiring` 时读它。

仓库和 Go module 都叫 roost-core。全部包的入口见 [PACKAGES](PACKAGES.md)，每个模块的契约见[框架目录](README.md)。

## 顶层目录

| 目录 | 职责 |
| --- | --- |
| framework | App、Entity、Nest、DataEngine、Sync、Remote、Saga 等服务器机制 |
| infra | 网络、存储驱动、基础数据结构与观测等基础设施 |
| gameplay | 可选玩法能力：心跳、移动、状态、技能、战斗、空间等 |
| service | account、match、session 等领域服务与正式运行实现 |
| wiring | 配置声明、依赖装配、生命周期接线和便捷接入；不拥有第二套业务状态机 |
| codegen | 工程与协议、实体、DAO、Sender 等生成工具 |
| demo | game-demo 的可读模板，复用正式模块，不另建框架实现 |
| client、robot | 客户端协议、SDK 与场景验证消费者 |

## 区分 Service 和 service 目录

`framework/app.Service` 是进程生命周期接口。`service/<领域>` 放的是领域功能。两者各管一件事，不重复。

`service/session` 里的 Run 表示一次有期限的运行，比如一次副本或一次试炼。它和网络 socket、Gate Binding、Sync Session 是不同的东西。

进入、附着资源、结束和释放都由领域契约负责。资源释放的业务实现必须幂等。

## 决定代码放进 wiring 还是所属模块

Wiring 负责把正式功能接到 App 上：读取配置、发布能力、启动和排空。

算法、并发状态机和存储实现留在它们所属的模块里，不放进 wiring。

基础设施可以按接口和 driver 拆开。Nest、DataEngine、Sync 这三大核心模块要保持局部聚集，不为每一层接口单独建包。

## 找 Gate 和 Game 的代码

Gate 是独立的接入服务，Game 是跑业务的进程。别把 Game 和 `gameplay` 目录弄混，`gameplay` 只放玩法能力。

| 部分 | 位置 |
| --- | --- |
| Gate/Game 的运行实现 | `infra/network/gateway` |
| App 接线 | `wiring/gate` |
| 协议分发代码生成 | codegen |

Gate 的用法见 [Gate](GATEWAY.md)。

## 限制

- 目录在 v1.25.0 改成现在的分类，旧的 import 路径和包名没有保留别名。从更早的版本升级时，按[历史方案](https://github.com/tjbdwanghaibo/roost-core/blob/132ed79f689df01dc8df0ea3a44e9a768ee126d9/docs/framework/PACKAGE-REORGANIZATION.md)里的旧目录对应关系改 import。那份方案只用来查旧路径，里面列的工作都已经完成。
