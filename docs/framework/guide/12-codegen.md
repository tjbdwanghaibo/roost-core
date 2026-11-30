# Codegen 与工程工具

Codegen 根据业务定义生成重复的连接代码，让你少写 DAO、消息调用和协议注册这类样板。你只改手写的定义，然后重新生成。不要直接改生成文件，下一次生成会把修改覆盖掉。

这一篇讲各个生成器共同遵守的契约，以及从建工程到上线前检查的流程。每个命令的参数和标记语法在[命令与标记参考](../../../codegen/docs/CODEGEN_REFERENCE.zh-CN.md)，`roost.yaml` 字段和项目目录在[项目生成器](../../../codegen/docs/PROJECT_GENERATOR.zh-CN.md)，安装和快速上手在 [codegen README](../../../codegen/README.md)。要改生成器本身，读[实现篇](../impl/12-codegen.md)。名词不熟的话先读[入门与术语](../../GETTING-STARTED.md)，其他模块见[模块总目录](../README.md)。

## 最短用法

```sh
go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest
roost project new planet -module github.com/your-account/planet
# 进入输出里 "project ready:" 后面的目录
roost project next        # 按当前进度给出下一步
roost generate            # 改完定义后重新生成
roost project doctor
```

## 工具一览

`codegen/cmd/roost` 是统一的 CLI。它内部的生成器分别负责 DAO、Entity、Nest、Protocol、ServiceRPC、配置表（tablegen / cfggen）、属性、WebRoute、错误码和项目模板。

生成器只产出适配代码。运行时的锁、持久化和身份校验仍由框架负责，生成物不会替代它们。

`demo` 是嵌入在 CLI 里的 game-demo 模板，源码就是仓库里的 [demo](../../../demo/README.md)，没有另外维护的第二份。

工具输出里还会出现 roost-codegen 这个名字。它只是生成器的称呼，生成器已经是 roost-core 的一部分，不再是独立模块。

## 从建工程到启动

1. 用固定版本的 `roost` 创建工程。
2. 在 `roost.yaml` 里声明模块、版本策略、能力和生成目标。
3. 添加业务模型和 handler。
4. 执行生成。
5. 编译、测试。
6. 运行 doctor 和配置检查。
7. 启动。

升级了生成器或框架 API 之后，要重新生成业务工程。不要只手改生成物让当前这次编译通过。

### 版本要求

`roost.yaml` 只有 `versions.core` 一个版本策略。

生成物要求的最低 core 版本只写在一处：`codegen/internal/roost/manifest.go` 的 `minimumVersions.Core`。每次提高的原因写在它的注释里，比如某一版起生成物开始调用新的 webroute API，或者开始用 `gameplay/heartbeat`、`wiring/sidmerge` 这些包。

只改文档的补丁版不引入新的运行时 API，所以不会因此提高最低版本。

## 生成器、业务模块和业务文件

这三样各管一件事，不要混在一起：

| 类别 | 怎么来 | 之后归谁 |
| --- | --- | --- |
| 生成器输出 | `roost generate`、`roost add` | 带 `_gen` 的文件每次重写。`roost add` 建的骨架只建一次，之后归业务 |
| **业务模块** | `roost module add` 安装提前写好并验收过的业务代码，源码在 [modules](../../../modules/README.md) | 安装时写进工程，之后归工程所有。生成器和 `project sync` / `upgrade` 都不改写它 |
| 业务文件 | 工程自己写的代码，包括装进来的模块文件 | 工程 |

模块的状态是嵌套结构体，追加在所挂实体的主 DAO 末尾。它用到的号从 `roost.yaml` 的 `ids` 段分配，归属记在 `modules` 段。

模块不是另一套生成器。安装器只写入模块模板里的代码，装完之后的修改都是普通的业务开发。模块库里没有的需求，照着已装模块的写法手写。

模块命令和契约见命令与标记参考的“业务模块：roost module”一节。按需求查有哪些能力，见[能力清单](../CAPABILITIES.md)。

## 生成物的契约

### 各生成器产出什么

| 生成器 | 契约 |
| --- | --- |
| DAO | setter 把修改登记到当前事务。`RestorePersisted` 先比对 schema 版本，不一致时返回 `dataengine.ErrSchemaMismatch`。存储里有当前定义没声明的键时，每个键报一次告警，值不读入，下一次整文档写入时丢掉这个键 |
| Entity | 生成 `subjectPacker` / `PrepareViews` 需要的能力和注册代码 |
| Nest | marker 支持明确指定持久策略 |
| Protocol | `ProtocolRegistry` 区分 PB、Sync、Lockstep 三类，并检查端点的载荷类别 |
| ServiceRPC | 传输代码和 Mod 装配代码分开生成 |

### 读方法不交出内部存储

生成的读方法不会把可修改的内部存储交给调用方。

DAO 的字节切片字段（`[]byte`，常用来整段存序列化好的 JSON）除了按下标读的 slice 方法，还有整体读取的 `Get<Field>All()`。它返回副本。修改必须经 setter，这样才会进脏标记，也才能回滚。存储和同步格式不变，仍是 BSON binary。

### WebRoute 的可选项

`//roost:web` 必须写 `method`、`path`、`body` 三项，另外有四个可选项：

| 选项 | 作用 |
| --- | --- |
| `headers=Header-Name:Field,...` | 只用于 `body=json`。JSON 解码之后，把请求头赋给请求结构里的 string 字段。请求头优先；头缺失时为空串；多值取第一个。写法有误在生成期就拒绝 |
| `compress=gzip` | 成功响应按 `Accept-Encoding` 协商 gzip，不小于 1 KiB 才压缩。错误响应不压缩。所有响应都带 `Vary: Accept-Encoding` |
| `errors=<本包的 ErrorMapper>` | 错误响应改用业务自己的映射，生成代码调用 `WriteResultWithMapper` |
| `status=<2xx>\|response` | 写 2xx 时成功状态固定为这个值。写 `response` 时由响应的 `HTTPSuccessStatus()` 决定，返回值不在 2xx 范围就退回 200 |

四项都不写时，生成代码和没有这些选项时逐字相同。raw 路由的 `webroute.RawRequest` 带 `Query` 字段。

完整语法和逐条语义见命令与标记参考的“11. webroute”一节。

### 拒绝的旧写法

生成器不读取、不迁移旧写法。遇到下面这些会报错，并说明原因和手工改法，不会静默忽略：

| 旧写法 | 处理 |
| --- | --- |
| `//cube:` 标记 | 只认 `//roost:`。`roost generate` 失败并点出文件 |
| `roost.yaml` 的 `versions.kit` / `skill` / `service` / `codegen` | 加载时点名拒绝，需要手工删掉这一行 |
| 旧 mod 名 `sync`、`room` | 按未知名字拒绝 |
| 旧 feature 名 `replication-*` 和已删除的 `event` | 按未知名字拒绝 |
| cfggen meta | 全局单例只有 `globals` 这一种写法 |
| tablegen `_manifest.json` | 只读 v2 |

三仓合一时用的 import 改写工具已经删除。

旧格式的停机块和 `deploy/k8s/` 顶层的旧 base 按应用自己的文件对待，`project sync` 不改写也不删除。

### 写入目标目录

生成器只覆盖它自己拥有的文件。生成标记只用来识别产物，用户文件里出现同样的文字，也不会因此被生成器接管。

项目生成先在临时目录里跑完所有阶段，全部成功后才一次性写回项目。中途失败会留下能诊断的错误，不会留下一个看起来成功的半成品工程。

重复生成不产生漂移。CI 用 `roost generate --check` 确认生成物已提交并且是最新的。

## 发版前检查

框架自己发版前跑 `scripts/pretag.sh <版本 tag>`，在打 tag 之前就把问题拦下来，不靠 tag 推上去之后的 CI。它检查这些：

| 检查项 | 内容 |
| --- | --- |
| tag | 本地和远端都还不存在这个 tag |
| 模块 major | tag 的 major 版本和模块路径后缀一致 |
| replace | `go.mod` 里没有 `replace` |
| 工作树 | 干净，没有未提交的改动 |
| 发布清单 | `codegen/ci/framework-release.yaml` 的 `release` 等于本次要打的 tag |
| 生成漂移 | `go generate ./...` 之后工作树不变 |
| 编译和测试 | build、vet、`go mod tidy`、test |

用真实 tag 做消费测试时不使用本地 `replace`。实现细节见[实现篇](../impl/12-codegen.md)。

## robot 与 glsvet

robot 用正式协议做会话、动作、场景和负载。错误数、拒绝数、重连次数和成功吞吐分开统计。用法见 [Robot](../ROBOT.md)。

glsvet 是静态检查器，检查业务池里的违规等待、上下文用法和部分时钟用法。

## 限制

- glsvet 只做静态检查，查不出运行时的并发问题。并发行为仍要靠运行测试。
- minimum / released 这两条兼容测试线和部分运行脚本需要已发布的模块，要能联网解析。离线的本地测试代替不了代理解析和真实下载。
- CLI 生成的工程接线正确，不等于服务容量达标。容量要单独压测。
