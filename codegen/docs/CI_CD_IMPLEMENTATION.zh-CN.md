# Roost CI/CD 实施方案

本文讲两条流水线：roost-core 仓库自己的框架验收与发布，以及生成器给业务项目生成的流水线。想知道一次提交要过哪些检查、一次发布怎么产出制品、制品怎么用 Shell、Docker 或 Kubernetes 交付，就读这篇。

两条流水线的目标：

- 一次提交只用固定的依赖图。
- 一次发布只构建一组不可变制品。
- 制品能通过 Shell、Docker 和 Kubernetes 三种方式安全交付。

## 分工

roost-core 仓库负责这些检查：单元测试、race、fuzz、静态检查、生成器质量、已发布框架的兼容、生成场景验收、历史项目升级验收，以及模块发布。

业务项目负责自己的业务测试、配置验证、制品发布和环境部署。

普通 CI 只用仓库里已经提交的 `go.mod` 和 `go.sum`。追踪 `latest` 只放在独立的依赖升级流水线里做，结果通过 PR 合入。

## 发布框架

框架是一个 Go 模块。core、wiring、skill、框架服务和生成器随同一个 tag 发布，没有多仓之间的发布顺序。

本地发版用一条命令：

```bash
scripts/release.sh vX.Y.Z
```

它依次做前置检查、写版本号并归档 CHANGELOG、运行 `scripts/pretag.sh`、push 并核对 tag，最后在 tag 之后验证 game-demo 能消费新版本。

## roost-core 仓库的工作流

工作流放在仓库根目录的 `.github/workflows/` 下。

| 工作流 | 做什么 |
| --- | --- |
| `ci.yml` | Linux 质量检查（vet、关键包 race、模块整洁）、已提交生成代码的重生成比对、Linux 测试、C# 客户端 SDK 测试、Redis 服务套件、Windows 编译兼容、发布卫生检查 |
| `framework-compat.yml` | 生成物兼容矩阵，见下一节；另有需要网络的 codegen 测试 |
| `upgrade-compat.yml` | 历史项目升级验收，见“验证历史项目能升级”一节 |
| `release.yml`（name `framework-release`） | 手动触发的发布列车，见“发布列车”一节 |
| `nightly.yml` | 深度质量检查与故障矩阵 |
| `nightly-gapmap.yml` | 每日承诺回退采样，只出报告，不阻塞任何流程 |
| `security.yml` | Dependency Review 与 CodeQL |
| `demo-publish.yml` | main 每次推送后，用源码 HEAD 生成 game-demo 工程，推到 `demo-generated` 分支供浏览 |

### 生成物兼容矩阵

`framework-compat.yml` 把三种依赖集合和三种场景两两组合：

- 依赖集合：minimum、released、source-head。
- 场景：minimal、full、demo。

每个组合都生成两次，第二次必须零差异，然后编译并测试。

三种依赖集合的含义：

| 依赖集合 | 含义 |
| --- | --- |
| minimum | 生成器声明的最低 core 版本，即 `codegen/internal/roost/manifest.go` 里的 `minimumVersions.Core`。工作流里 `-roost-core-version` 那一行是它唯一的副本，由测试逐字比对 |
| released | 生成时解析并锁定的最新已发布版本 |
| source-head | 工作区指向本 checkout，验证当前源码和生成器是同一代 |

source-head 和 released 是两道独立的门禁。source-head 证明当前代码和生成器同代。released 必须在 `GOWORK=off` 下运行，并且只解析已发布的 tag。研发流程里不靠往 module 写临时 replace 来做 source-head。

### 验证历史项目能升级

`upgrade-compat.yml` 先用已发布的上一版生成器生成项目，再用当前生成器执行 `project upgrade`。它验证四件事：

- 不覆盖业务文件。
- 升级失败时不留下半提交的状态。
- 第二次升级是 no-op。
- 升级后的项目能编译、能通过测试。

它有两条 lane。

`previous-project` 的矩阵是若干个使用当前包布局的已发布版本，从 v1.25.0 开始，具体列表看工作流里的 `core: [...]`。每次发功能版本时，`scripts/release.sh` 会把上一版追加进去。v1.29.0 之前生成的工程没有 `roost.yaml` 的 `port_block`，升级会补上这个必填字段。

`player-access-project` 用 v1.26.1 生成启用了玩家接入的 game-demo，再手工把 `game/player_agent` 迁移成 `game/playeraccess`：移动目录，并把 Go 文件里的 `player_agent` 全部改成 `playeraccess`，业务自己放进这个目录的文件一起迁走。迁移后的工程先经 v1.27.0 生成器 `project sync`，再和 v1.27.0 生成器新生成的 game-demo 比较。除 `go.mod`、`go.sum`、`go.work`、`go.work.sum` 和业务自己加的文件外，两边必须逐字节一致。之后再用当前生成器升级、编译和测试。

## 发布列车

`codegen/ci/framework-release.yaml` 声明本次发布的版本和消费端 Go 版本：

```yaml
schema: 3
release: v1.25.0     # 必须等于要发的 tag
consumer_go:
  - 1.27.x
```

用这份清单校验已发布的框架：

```bash
roost framework verify \
  --manifest codegen/ci/framework-release.yaml \
  --expected-release v1.25.0 \
  --lock framework-lock.json
```

verify 从 Go module proxy 下载已发布模块，检查 module path、checksum、replace 和伪版本依赖。任何一项不满足就拒绝。

`consumer_go` 只从这份清单读取，转换成 GitHub Actions 矩阵。`release:` 会被比对两次：`scripts/pretag.sh` 在打 tag 之前比一次，release 工作流在 tag 之后再比一次。

`release.yml` 手动触发，按顺序执行：

1. `roost framework verify`。
2. 按清单里的 `consumer_go` 生成真实的消费项目并验证。
3. Linux、Windows、macOS 上的 CLI smoke。
4. publish job 进入受保护的 `framework-release` Environment 发布。

publish job 产出这些文件，并创建不可变的 GitHub Release：

- CLI 压缩包，平台为 linux-amd64、linux-arm64、darwin-amd64、darwin-arm64、windows-amd64。
- SHA256SUMS。
- SBOM 和 provenance。
- `framework-lock.json`。

已有的 tag 不会移动。发布失败时，用新的版本号修复。

## 生成项目的流水线

生成器给业务项目生成这几条工作流：

| 工作流 | 做什么 |
| --- | --- |
| `ci.yml` | 不更新依赖，只校验已提交的依赖锁、生成代码、配置和部署描述：Linux / Windows、race、生成幂等、全 Service 配置、ShellCheck、Compose、Kustomize 和镜像构建 |
| `dependency-update.yml` | 定时或手动依次运行 `go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest project upgrade --root . -core latest`、`make roost-up` 和 `make ci`，检查通过后由机器人创建 PR，不直接推 main |
| `release.yml` | 在 `v*` tag 上构建 Linux amd64/arm64 二进制包、校验和、SBOM、provenance 和多架构 OCI 镜像。只有发布 job 有写权限 |
| `security.yml` | govulncheck、Dependency Review 和 CodeQL |
| `deploy-shell.yml`、`deploy-docker.yml`、`deploy-k8s.yml` | 用 GitHub Environment 晋级同一份不可变制品。production 要求仓库侧审批 |

所有第三方 GitHub Action 都固定到完整的 commit SHA，由 Dependabot 提交升级 PR。

提交前可以在本地检查业务代码和三套部署模板：

```bash
make cicd-check
```

整条链路如下：

```text
pull request
  -> ci: format/vet/test/race/generated/config/security/deploy validate

schedule/manual
  -> dependency update -> full ci -> dependency upgrade PR

tag vX.Y.Z
  -> release-check
  -> build binary packages once
  -> build image once and record digest
  -> staging shell/docker/k8s deploy
  -> smoke and observation
  -> protected production promotion
```

### 用 Shell/systemd 部署

- Release 提供带版本号的压缩包和 SHA256SUMS。
- 安装到不可变的 release 目录，再原子切换 `current`。每个 release 的 unit 一起记录，回滚时 unit 一起回退。
- 每个 Service/SID 使用独立的用户、配置、状态和 WAL 目录。
- readiness 失败时自动切回上一个 release。首次发布就失败时停服。
- 多台主机按 canary 和批次部署。任何一批失败，后续批次都停止。

### 用 Docker/Compose 部署

- CI 构建镜像。Release 构建并推送不可变的 tag 和 digest。
- Compose 用同一个镜像运行不同的 Service，分别配置 SID、配置文件和 WAL volume。
- 默认 non-root、只读根文件系统、丢弃 capability，并带资源限制和健康检查。
- 部署时记录前一个 digest，失败时恢复到原 digest。

### 用 Kubernetes/Kustomize 部署

- `base` 保存稳定的资源，`overlays/staging` 和 `overlays/production` 保存各环境的差异。
- PR 阶段先 render 并做 schema 校验。部署前执行 server-side dry-run。
- 发布使用镜像 digest。production 不允许使用 `latest`。
- 有持久 WAL 的实例使用 StatefulSet 和独占的 RWO PVC。
- rollout 失败时回滚 workload。

各部署生成物的具体默认值，比如停机宽限期公式、单实例锁和启动等待，见[项目生成器](PROJECT_GENERATOR.zh-CN.md)的“生产部署生成物”一节。

## 生成项目流水线的保证

- PR CI 不执行 `go get -u`、`deps-update`，也不做任何隐式的 latest 解析。
- `go mod tidy`、生成器的第二次运行和 Kustomize render 都不会产生未提交的差异。
- Shell 脚本通过语法检查和 ShellCheck。Compose 能完成 `docker compose config`。K8s 资源通过严格的 schema 校验。
- Release 的二进制和镜像都带版本、commit、构建时间、checksum、SBOM 和 provenance。
- staging 和 production 晋级同一份制品，不重新构建。
- 每种部署方式都有 readiness、超时、审计和明确的回滚入口。
- `project upgrade` 能把上一版生成的项目安全升级到当前的 CI/CD 模板。

## 限制

- 生成代码用到了还没发布的新 API 时，released 和 minimum 两组兼容检查会一直失败，直到新版本发布、minimum 也升上去。
- v1.25.0 之前的生成器产出的工程用的是旧包布局，不在升级矩阵里，也不能用当前生成器升级。
- `player-access-project` 的逐字节对照固定在 v1.27.0 生成器。之后 demo 模板还在变，而 upgrade 不改写业务文件，所以迁移后的工程和当前生成器的新 game-demo 不会逐字节相同。
- 有持久 WAL 的 StatefulSet 不能直接调大 replicas，否则多个副本会共享同一个 writer 身份。
- 持久化格式、WAL、wire 或 schema 不兼容的变更不能靠回滚恢复，只能前滚，或者先执行显式迁移。
- Shell/systemd 部署的首次发布如果 readiness 失败，没有上一个 release 可以切回，服务会停止。
