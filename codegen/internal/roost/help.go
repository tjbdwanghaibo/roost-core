package roost

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

type helpTopic struct {
	Name          string
	Aliases       []string
	Summary       string
	Usage         string
	Configuration string
	Example       string
}

var helpTopics = []helpTopic{
	{
		Name: "environment", Aliases: []string{"env", "install", "version"},
		Summary:       "检查本机工具、PATH 与当前 roost-codegen 版本",
		Usage:         "roost version\nroost env doctor",
		Configuration: "go 和 git 是必需项；make 和 docker 在使用生成 Makefile、开发依赖或容器部署时需要。检查失败会直接指出缺少的 PATH 工具。",
		Example:       "go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest\nroost version\nroost env doctor",
	},
	{
		Name: "beginner", Aliases: []string{"start", "quickstart", "newbie"},
		Summary: "从空目录到第一条玩家协议、Nest 与 Entity 业务链",
		Usage: `roost project new hello_roost -module example.com/hello_roost -mods configdata
cd hello_roost
roost project next
roost add access player --service game
roost add entity Player
roost add component Profile --entity Player
roost add dao Player --entity Player
roost add handler RenamePlayer --entity Player --component Profile
roost add protocol RenamePlayer --group game --handler player
# 编辑 Request 字段和 handler 参数后：
roost add endpoint RenamePlayer --handler player
roost generate
roost project doctor --workflow first-business
# 每完成一步都可重新运行：roost project next
# 需要框架自带 TCP 时，首条业务完成后：
roost add transport tcp
# 实现 auth.go 后：roost config enable player-tcp
make dev-up
make run SERVICE=game`,
		Configuration: `不需要先记住全部命令：每完成一步运行 roost project next，它只显示当前一步、原因、复查命令和对应文档。access player 生成传输无关的协议边界；Entity 是锁与生命周期边界；Component 写玩法方法（roost add component 生成组件包 game/components/<包>/ 与 game/view 接口，实体包只挂字段）；持久化字段放 DAO 并只通过生成 mutator 修改。完整逐步说明见 docs/BEGINNER_WORKBOOK.zh-CN.md。`,
		Example: `// game/components/profile/profile.go（roost add component 生成的组件包，业务写在组件里）
func (component *Component) Rename(name string) error {
    component.owner.Dao().SetName(name)
    return nil
}

// game/view/component_profile.go：handler 要调用的方法也写进 view.Profile
type Profile interface{ Rename(name string) error }

// game/handler/rename_player.go：参数是 roost generate 写的窄接口 view.IProfileEntity，经访问器调组件；
// 不写 durability（缺省 async）
//roost:nest rollback=undo
func handlerRenamePlayer(target view.IProfileEntity, name string) error {
    return target.Profile().Rename(name)
}`,
	},
	{
		Name: "project", Aliases: []string{"project-new", "project-sync", "project-diff", "project-doctor", "project-next", "project-upgrade", "upgrade-project"},
		Summary: "创建、同步、检查和升级完整 Roost 工程",
		Usage: `roost project new <name> -module <go-module> [-out dir] [-services a,b] [-mods a,b] [-features a,b] [-template game|game-demo] [-framework all|a,b]
roost project sync|diff|doctor|next [--root dir]
roost project next [--workflow first-business|player-tcp]
roost project doctor --workflow first-business
roost project upgrade [--root dir] [--dry-run] [--skip-deps] [-core version]
make project-upgrade`,
		Configuration: `-module 必填，防止项目意外使用框架作者的仓库命名空间。默认 -out=<name>、-services=game、features=protocol,config,entity,nest,dao,errcode；不传 -mods 时启用除 saga 外的生产基础 Mod，新手建议显式使用 -mods configdata。-template game 是可选的起步形态：只有第一个业务 Service，带 nest 运行时、Player 与 World 两个 Entity 及其 lifecycle（Player 在 entity.EntityCategoryPlayer，World 在 entity.EntityCategoryWorld，分类写进 EntityID、登记后不能改）；World 是进程内单例（game/entities/world/singleton.go 的 EnsureWorld，Service.Init 里确保存在；每个实体包的 lifecycle_gen.go 由 roost generate 产出）。它缺省不托管任何框架服务：roost module add 装的模块用到哪个（chat、rank、mail、account……）就在同一个安装事务里声明哪个（services.<name>.framework 并加进业务 Service 的 uses），-recipe 也只带它的模块用到的。-framework 让 -template game 一开始就托管指定的框架服务：all 是 account、activity、chat、global、mail、match、platform、rank、session 九个全部，或逗号分隔列出其中几个；每个作为独立子命令托管，第一个业务 Service 通过 services.<name>.uses 拿到它们的 ClientMod 与类型化访问器。托管服务的协作者（身份校验、投递、频道策略……）在 services/<name>/collaborators.go 里，默认全部拒绝，需要项目自己实现（接管它的模块会替换掉）。-framework 只对 -template game（含 -recipe）有效。-template lobby 不带业务服务，只托管 account、lobby、relay 与独立的 rank（开房间联机，roost help lobby）。-template game-demo 托管全部九个框架服务（demo 都在用），并在 game 之上再生成一套可运行的完整游戏 demo：登录、背包与经验、升级发奖励邮件、匹配、聊天、副本、送礼 saga、地图与服务端权威同步、lockstep 战斗、GM 运维面和机器人压测（逐项说明见本仓 demo/WALKTHROUGH.md）；最小的写入链路是 Player 的 Profile / Bag 组件与 PlayerDao 持久化字段、一个 //roost:nest rollback=undo 的加道具 Nest 事务和 player TCP 接入与对应协议 / 端点。组件方法、DAO 字段、handler、协议定义和 auth.go 都是业务文件：生成一次，之后 sync / upgrade 不再改写，直接在上面改。其中 game-demo 的 auth.go 只认 session:<id>:<token> 并通过 account 校验，普通接入骨架默认拒绝；上线前须实现身份协作者。demo 源码在本仓 demo/ 目录，按生成后的路径原样存放。project next 根据项目真实文件计算进度，只给一个当前动作，不会替业务决定字段或生成 preset；默认先完成 first-business，再进入可选 player-tcp。项目声明位于 roost.yaml。sync 在同级临时副本完成全部生成和所有权预检后提交；失败回滚已写文件，并拒绝覆盖提交期间发生的并发修改。upgrade 只覆盖 codegen 受控文件，以及应用配置里未手改、随 Mod 计划刷新的生成 shutdown: 块；project diff 与 upgrade --dry-run 会列出这些文件（生成器输出用 roost generate --check 检查）。`,
		Example: `roost project new planet -module example.com/planet
cd planet
roost project next

# 两个业务服务（-services 只声明普通业务服务；独立 Gate 用 roost add gate，见 roost help gate）：
roost project new planet -module example.com/planet -services game,lobby

# 想先看一条跑通的写入链路，再照着改：
roost project new planet -module example.com/planet -mods configdata,mongo,nats,dataengine,nest -template game-demo

# game 底座，一开始就托管排行与聊天（缺省一个都不托管，装模块时按需补上）：
roost project new planet -module example.com/planet -template game -framework rank,chat

# 旧项目执行一次，升级后即可使用 make project-upgrade
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest project upgrade --root . --dry-run -core latest
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest project upgrade --root . -core latest`,
	},
	{
		Name: "versions", Aliases: []string{"deps", "dependency", "dependencies", "project-deps", "roost-up", "codegen-up"},
		Summary: "持续跟随 roost-core 最新发布版本（wiring、skill、生成器都在其中）",
		Usage: `roost project deps [--root dir]
make deps-update
make roost-up
make codegen-up
roost project upgrade -core latest`,
		Configuration: fmt.Sprintf(`roost.yaml 的 versions.* 默认是 latest。deps-update 在临时项目解析 roost-core，只提交最终 go.mod/go.sum；失败或并发变化不会覆盖原文件。roost-up 执行 GOWORK=off go get -u ./... 与 go mod tidy，更新所有被项目引用的依赖；codegen-up 执行 go install github.com/tjbdwanghaibo/roost-core/codegen/cmd/roost@latest，更新本机 CLI。go.mod 保存具体版本，roost.yaml 保存更新策略。生成器是 roost-core 的一部分，Makefile 按 versions.core 运行它（versions.codegen 已退役，写了会被拒绝）。兼容下限：core %s；versions.kit / skill / service / codegen 已退役，写了会被拒绝。明确版本表示 MVS 下限，不是上限。`, minimumVersions.Core),
		Example: `versions:
  core: latest

make deps-update
make roost-up
make codegen-up`,
	},
	{
		Name: "framework-release", Aliases: []string{"framework", "release-train", "framework-lock"},
		Summary: "校验 roost-core 发布版本并生成不可变框架锁",
		Usage: `roost framework verify --manifest codegen/ci/framework-release.yaml --expected-release v1.16.0 --lock framework-lock.json
roost framework verify --github-output "$GITHUB_OUTPUT"
roost framework verify-dao-sync --previous previous-release/dao_sync.proto --current shared/protocol/proto/dao_sync.proto`,
		Configuration: `codegen/ci/framework-release.yaml 只能使用 vMAJOR.MINOR.PATCH，不能使用 latest 或伪版本。它只有一行 release：一个模块一个版本。verify 从 Go module proxy 获取那一个已发布模块，校验 module path、checksum、replace 和框架内部伪版本依赖，然后生成 framework-lock.json；scripts/pretag.sh 在打 tag 之前先比对清单与要发的版本。release workflow 只有在完整生成项目兼容矩阵通过后才进入受保护 framework-release Environment。`,
		Example: `schema: 3
release: v1.16.0
consumer_go: [1.27.x]

roost framework verify --expected-release v1.16.0`,
	},
	{
		Name: "generate", Aliases: []string{"gen"},
		Summary:       "按依赖顺序运行项目启用的全部生成器",
		Usage:         `roost generate [--changed] [--dry-run] [--check] [--force] [--root dir]`,
		Configuration: `执行顺序为 DAO → Event → Errcode → Protocol → Entity → Nest → Attribute → Config → WebRoute。普通生成在同级临时项目完成全部生成器和 GOWORK=off go mod tidy，全部成功后才以可回滚批次提交生成物与 go.mod/go.sum；不会主动升级框架，也不会因后置生成器失败留下前置生成物。--check 在临时副本生成并检查差异；--changed 根据原项目 git 变更缩小范围。roost.yaml 声明了 client_export 时最后再整份写出前后端公共协议目录与配置表导出目录（client_export.config，见 roost help client），--check 同样覆盖它们。`,
		Example: `roost generate --dry-run
roost generate
roost generate --check`,
	},
	{
		Name: "add", Aliases: []string{"scaffold"},
		Summary:       "生成业务骨架并分配需要的 ID",
		Usage:         `roost add <service|mod|access|transport|gate|lobby|relay|protocol|entity|component|handler|endpoint|skill|table|dao|webroute|errcode|saga|effect|rpc|timer|heartbeat|behavior|timedomain|attribute> <name> [flags]`,
		Configuration: `通用参数：--root、--service、--mods、--steps、--native、--consumer、--group、--id；saga 用 --steps 按执行顺序列步骤、--native 选出业务是 Nest 事务的步骤（见 roost help saga）；effect 用 --consumer 选消费服务（见 roost help effect）；Component/DAO 可用 --entity 自动接入所属 Entity；protocol 用 --handler 选择 controller domain；endpoint 用 --handler、--protocol、--nest-handler 接线；handler 使用 --entity 和 --component 生成正确 Nest 锁目标。骨架文件归业务所有，不会被 project sync 覆盖；创建后运行 roost generate。`,
		Example: `roost add entity player
roost add component profile --entity player
roost add dao player --entity player
roost add mod nest -service game
roost add handler rename_player --entity player --component profile
roost add access player --service game
roost add protocol rename_player -group game --handler player
roost add endpoint rename_player --handler player
roost add skill fireball
roost add timer --entity player
roost add saga gift -service game -steps debit,credit -native debit,credit -entity player -component wallet
roost add effect player.level_up -consumer game`,
	},
	{
		Name: "module", Aliases: []string{"modules", "business-module", "compose"},
		Summary: "安装现成的业务模块（货币、签到……）：按需求组合出自己的服务逻辑",
		Usage: `roost module list [--json]
roost module plan <name> [<name> ...] [--json] [--service <service>]
roost module add  <name> [<name> ...] [--json] [--service <service>]
roost module verify [<name> ...] [--json]`,
		Configuration: `业务模块是一个现成的业务单元：自带状态结构体、组件、Nest handler、协议、错误码与场景测试。它不是生成器输出——安装时把源码写进工程，之后归工程所有，project sync / upgrade 不改写，直接在上面改。list 列出内置模块（在工程里执行时标出已安装的）；plan 只预览，不改动工程：依赖的安装顺序、会先执行的 roost add（实体的主 DAO、玩家接入）、会新声明的托管框架服务（模块的 needs.uses 与 runtime.framework 用到、工程还没有的：在安装事务里写进 services.<name>.framework 并加进业务服务的 uses，它的配置、部署与协作者文件随安装生成；同名的是业务服务时拒绝安装）、追加的 DAO 字段、分配的号、写入的文件；add 按这份计划安装并运行生成器，已安装的模块不再处理，重复执行没有变化；verify 跑已装模块自带的场景（通过数必须等于清单里的数、零跳过），再跑 go build、go vet、roost id check 与 roost generate --check。--json 给 agent 用，plan 与 add 输出同一个结构（applied 区分）。约定：模块的状态是嵌套结构体，作为顶层字段追加到所挂实体主 DAO 的末尾（字段名与存储键带模块名）；同步与否按顶层字段决定，所以既有客户端可见状态又有服务端账本的模块写两个字段。协议号、错误码、组件号从 roost.yaml 的 ids 段分配并记入 roost.yaml 的 modules.<name>——那是这个模块在本工程里的归属清单（文件、字段、号、service、requires 与可选 runtime）；runtime 声明服务启动入口，安装器生成 modules_gen.go 并让 bootstrap 调 NewWithModules，不改业务 Service；模块按依赖在业务 Init 前启动，业务先停、模块逆序停，失败保留未停完的依赖；分配过的号与存储键不回收，没有卸载命令。两个模块之间可以有联动文件（例如聊天在玩家进入游戏时把他加进在线名单）：两个都装着时才写进工程，不论先装哪个，在第二个装上的那一次写，plan 与 add 输出 glue <模块> with <另一个模块>，verify 把它的场景单独列为 <模块>+<另一个模块>。模板的落点已被业务文件占用时拒绝安装、不覆盖；任何一步失败时模块写过的业务文件与 roost.yaml 恢复原样。模块库里没有的需求用 roost add entity / component / dao / handler / protocol / endpoint 手写，可以照着已装模块的文件写。模块目录与写法见 roost-core 仓库的 modules/README.md，能力清单见 docs/reference/capabilities.md。`,
		Example: `roost project new shop -module example.com/shop -template game
cd shop
roost module list
roost module plan checkin          # checkin 依赖 wallet：两个都会装
roost module add checkin
roost module verify
# 之后在 game/components/checkin/checkin.go 里改奖励规则，改完再 roost module verify`,
	},
	{
		Name: "access", Aliases: []string{"player-access", "gateway-access"},
		Summary: "生成已认证玩家协议边界并装配到指定 Service",
		Usage: `roost add access player --service <service>
roost generate`,
		Configuration: `当前 access 名仅支持 player。它写入 roost.yaml access.player.service，启用 protocol/nest，并给目标 Service 补 Nest 运行依赖；生成并发安全的 ProtocolRegistry、typed binding 聚合和 access.player Mod。用 add transport tcp 生成生产约束的应用接入适配器。玩家要收到自己 Player 的状态变化（金币、道具等 sync 字段）时，在 roost.yaml 打开 access.player.self_sync: true（需要 tcp 传输），再 roost project sync，给客户端要看的 DAO 字段写 dao:"persist,sync" 即可：Player 标记缺省按 sync=true，没写 subjectPacker= 时生成器写默认 packer game/entities/player/player_sync_packer_gen.go（视图 self 包含 DAO 全部 sync 字段，即标了 sync 的字段默认全部对玩家本人可见）；要裁剪字段或别的视图时自己写 packer 并在标记写 subjectPacker=。用法与自定义 packer 样例见 ` + selfSyncDocumentURL + `。房间、队伍这类实体要推给组里的成员时，在 access.player.sync_groups 列出实体包名（如 party_room，需要 self_sync），roost project sync 在实体包里创建一次 sync_group.go（SyncGroup，视图键由业务改成 packer 认识的那个），业务 handler 调 SyncGroup.Join / Leave / Disband；与自身视图共用同一条连接与推送编号，见 ` + syncGroupDocumentURL + `。`,
		Example: `roost add access player --service game
roost add protocol RenamePlayer --group game --handler player
roost add endpoint RenamePlayer --handler player`,
	},
	{
		Name: "transport", Aliases: []string{"tcp", "player-tcp", "gateway-tcp"},
		Summary: "为 player access 生成有界 TCP listener、帧协议和 fail-closed 鉴权边界",
		Usage: `roost add transport tcp [--service <service>]
roost add transport websocket
roost project doctor --workflow player-tcp`,
		Configuration: `要求先 add access player。生成代码提供 16 字节有界帧、全局/单 IP 连接上限、独立 handshake 并发与字节上限、handshake/idle/write timeout、sequence 防重放、每连接有界出站队列（停读客户端积压超过上限或写超时即断开，不拖住其他连接）、TCP keepalive、优雅关停，以及 PushPlayer/PushSession 主动发布；auth.go 归应用所有且默认拒绝。完整 disabled 配置会自动写入，完成鉴权后用 config enable player-tcp 开启。ROOST_PLAYER_TOKEN 环境变量可供 cmd/playerprobe 做最小鉴权验收；生产鉴权仍需安全评审。Docker/Kubernetes 模板会发布 7000，Kubernetes 仅允许带 player-access 标签的来源 namespace。add transport websocket（要求已有 tcp）给同一套会话加浏览器用的 WebSocket 监听：嵌入 TCP 读 player_access.tcp.websocket.{addr,path,allowed_origins}，独立 Gate 读 player_access.gate.websocket.*；addr 不写就不开，每条二进制消息装一个 RS v2 帧，握手、票据、限额与 TCP 相同，allowed_origins 为空时拒绝所有带 Origin 的浏览器请求；部署模板按约定的 7080 发布这个端口（k8s 的 player-ws、生产 compose 的 ports、docker 示例），开 WebSocket 时把 addr 写成 0.0.0.0:7080；addr 参与 doctor 的端口冲突检查，没声明 websocket 却写了这些键时 config check 与 doctor 报失败。见 docs/networking/gateway.md §6。`,
		Example: `roost add access player --service game
roost add transport tcp
# 实现 internal/access/player/tcp/auth.go
roost config enable player-tcp
roost project doctor --workflow player-tcp
# 安全地设置 ROOST_PLAYER_TOKEN 后：go run ./cmd/playerprobe -addr 127.0.0.1:7000`,
	},
	{
		Name: "gate", Aliases: []string{"standalone-gate", "gate-ingress", "game-ingress"},
		Summary: "把嵌入 Game 的玩家 TCP 改成独立 Gate 进程：玩家连 Gate，Game 只开 Game Ingress",
		Usage: `roost add gate [<name>] [--service <player service>]
roost project doctor`,
		Configuration: `前提：已有玩家 TCP（roost add access player、roost add transport tcp）与托管的 account，且玩家服务 uses account——roost module add login 一并做好，并写下 Game Ingress 用的认证器（internal/access/player/tcp 的 NewAuthenticator）。命令一次完成：roost.yaml 声明 Gate 服务（缺省名 gate；mods: etcd、nats，uses: account；它是普通业务服务，配置、端口块、部署模板、deploy/dev/run.sh 随之生成，internal/service/<gate>/service.go 只等停机）并写 access.player.gate；玩家服务补 etcd。生成物：Gate 服务的 bootstrap 装不自动登记的 etcd、account 的 ClientMod 与生成的 accessplayertcp.NewGateMod()（监听 player_access.gate.addr，握手票据经 account 校验，按 etcd 里 Game Ingress 的候选转发）；玩家服务的 bootstrap.New() 走 Game Ingress（认证器有 NewAuthenticator 时用它，否则用 account 的 ValidateSession；登记发现；Ready 恒真），生成的 IngressMod 从 player_access.gate 读 namespace 与 advertise_addr。配置：Gate 服务写 player_access.gate（namespace = <工程>.access，addr 0.0.0.0:7000，advertise_addr 127.0.0.1:7000，生产示例 CHANGE_ME:7000）并打开 singleton；玩家服务 player_access.tcp.enabled 设为 false、加 player_access.gate（同一 namespace 与 advertise_addr），装了登录模块时没写 login.presence.addr 就写成 Gate 的地址。Gate 接过玩家服务原来的 7000，所以已有的 portal.servers 地址不用改；k8s 模板的 7000 端口跟到 Gate。已经是同名 Gate 时什么都不改；已有别的 Gate、Gate 名与已有服务重名、没有 account 时拒绝并说明原因。doctor 的 gate:* 检查：声明 Gate ⇔ 玩家服务走 Game Ingress、玩家服务嵌入 TCP 关闭、两端 namespace 相同、两端 etcd 与 singleton、给客户端的地址（login.presence.addr、portal.servers、玩家服务的 advertise_addr）等于 Gate 的 advertise_addr。Gate 的 TCP 资源上限与内部限额取 wiring/gate 的 DefaultOptions，配置只开放地址与命名空间。跨机部署（多个 Gate、Gate 与 Game 在不同机器）没有经这条命令验收，见 roost-core 的 docs/networking/gateway.md。`,
		Example: `roost project new planet -module example.com/planet -template game
cd planet
roost module add login enter portal
roost add gate
roost project doctor
make dev-run      # gate 与 game、account 一起起；玩家连 127.0.0.1:7000（Gate）`,
	},
	{
		Name: "lifecycle", Aliases: []string{"entity-lifecycle"},
		Summary:       "Entity 登录加载、首次创建和销毁边界（roost generate 在每个实体包产出 lifecycle_gen.go）",
		Usage:         `roost generate   # game/entities/<entity>/lifecycle_gen.go`,
		Configuration: `v1.47.0 起不再有 roost add lifecycle：实现是 core 的泛型 wiring/entitylifecycle，每个实体包由 roost generate 产出 lifecycle_gen.go，给出 Lifecycle、NewLifecycle、LifecycleFromRegistry 与 ErrNotFound（一个包里有几个实体时带实体名，如 PlayerLifecycleFromRegistry）。Get/Create/GetOrCreate/Destroy 通过实例级 entity.runtime 与 Data Engine loader 工作；普通玩法读写仍走 Nest Sender。GetOrCreate 只把确切的未找到视为可创建，不吞数据库或解码错误；删过档的实体不再新建。World 单例的 EnsureWorld / WorldUniqueID 在 game/entities/world/singleton.go。`,
		Example: `players, err := player.LifecycleFromRegistry(registry)
value, created, err := players.GetOrCreate(ctx, playerID)`,
	},
	{
		Name: "endpoint", Aliases: []string{"protocol-endpoint", "protocol-to-nest"},
		Summary:       "把 typed 玩家协议映射到生成的 Nest Sender",
		Usage:         `roost add endpoint <name> --handler <controller-domain> [--protocol <name>] [--nest-handler <name>] [--target <entity>] | [--lifecycle <entity>]`,
		Configuration: `要求 access.player、已有 protocol 和 Nest handler。第一个 Nest 参数是由 context.PlayerID 定位的 Entity；参数是组件窄接口 view.I<X>Entity 且组件挂在多个实体上时，用 --target <实体> 指定寻址哪个（写进 //roost:endpoint target=，与 //roost:nest target= 同一认法），没写则生成失败；其余命名参数按名称映射到 Request 字段，或直接传当前协议的 PB 请求指针。无业务返回值 / 唯一 PB 响应的 endpoint 分为手写 Handle 方法与自动转交 *_endpoint_gen.go，//roost:endpoint nest=<Handler> 记录对应关系，generate 持续更新转交、保留手写授权。领域结果转换仍由业务维护；业务时间由服务器决定、不从请求取：参数名 nowUnix / nowUnixMilli（int64）不在 Sync_ 的参数里，由生成的 Nest 分发包装在 handler 执行时填这条消息冻结的业务时间（fctx.Now，含 time.logic_offset）。controller 从 Registry 注入 nest.Client，不直接访问 EntityManager。--lifecycle <entity> 生成登录边界：不走 Nest，改为对 context.PlayerID 调实体包的 LifecycleFromRegistry(...).GetOrCreate（lifecycle_gen.go 由 roost generate 生成），要求 controller 的 Registry()；首登前的玩法请求会收到 errcode.CodeEntityNotFound（entity_not_found）。roost generate 为还没有 endpoint 的协议写的“未实现”占位（Handle<Protocol> 只返回 not implemented）在未改动时由 add endpoint 直接替换；改过的文件不覆盖，报错说明删掉或改名后重跑。`,
		Example: `roost add endpoint RenamePlayer --handler player
roost add endpoint EquipItem --handler inventory --protocol EquipItem --nest-handler Equip
roost add endpoint EnterGame --handler player --lifecycle Player`,
	},
	{
		Name: "timer", Aliases: []string{"timers", "entity-timer"},
		Summary:       "给实体加持久定时器：到点由驱动投递 Tick，在实体的 Nest 锁内触发",
		Usage:         `roost add timer --entity <Entity> [--component Timer] [--service <service>] [--id <component-id>]`,
		Configuration: `要求实体已有 DAO（roost add dao <Entity> --entity <Entity>）、工程有 nest 运行时；Remote 托管（remote=managed）与 noPersist 的实体拒绝。写入 roost.yaml timers.<entity>，在实体 DAO 定义里加节点 map 与种子两个字段、实体加组件字段（这两处之后归业务）；生成部分 <component>_component_gen.go、db/def/<entity>_<component>_node_gen.go、game/handler/tick_<entity>_<component>_gen.go 与 bootstrap 里的 wiring/entitytimer 驱动由 project sync 重写；定时器类型与回调写在 game/entities/<entity>/<component>_handlers.go（业务文件，只建一次）。驱动按已加载实体的最早期限只给到期的那一个实体投递 Tick，不按在线人数轮询，时间取 App 业务时钟。离线语义：框架不追帧，实体不在内存期间到期的节点加载后只触发一次，回调参数 entitytimer.Fire 带原定期限 Deadline、触发时刻 Now、加载时刻 LoadedAt、补触发标志 Overdue 与间隔 Interval，补算错过的周期由业务做；回调返回正值为下次间隔（从 Now 起算）。说明见 ` + entityTimerDocURL + `。`,
		Example: `roost add timer --entity Player
# game/entities/player/timer_handlers.go：定义 TimerTypeBuffExpire 与回调（回调一句，把节点交给组件的导出方法）
# 组件要建定时节点时：实体包 game/entities/player/buff.go 写宿主方法
#   func (e *Player) ArmBuffExpire(at time.Time) int64 { return e.TimerComp().NewTimerAt(at, TimerTypeBuffExpire, 0, 0, nil) }
# 列进 view.BuffHolder，组件里 component.owner.ArmBuffExpire(at)；handler 直接用时收 view.PlayerEntity，player.TimerOf(target)
roost generate`,
	},
	{
		Name: "heartbeat", Aliases: []string{"heartbeats", "entity-heartbeat"},
		Summary:       "给实体加心跳宿主：在线周期推进（回复、冷却、场景逻辑帧）跑在实体自己的 Nest 锁内",
		Usage:         `roost add heartbeat --entity <Entity> [--service <service>] [--id <component-id>]`,
		Configuration: `要求工程有 entity 与 nest；全部实体都支持（Remote 托管实体只在拥有方跳，共享模式下不允许挂载）。写入 roost.yaml heartbeats.<entity>，服务的 mods 加 heartbeat（依赖 nest；按需装配：空转的驱动也每 10ms 走一格、多一个 Mod 让 shutdown.total_timeout 多 3s），实体加组件字段（之后归业务）；生成部分 game/modules/heartbeat/driver_gen.go（工程唯一的驱动）、game/entities/<entity>/heartbeat_component_gen.go 与 bootstrap 里的 wiring/heartbeat 由 project sync 重写；本实体自己的心跳登记写在 heartbeat_beats.go（业务文件，只建一次，示例登记是停止状态）。档位只有 50ms～60s 十个；每个登记至多一拍在途，不追帧，回调按 Beat.Elapsed 推进，只做内存计算与入队。心跳不持久，加载后按 DAO 状态重新登记 / 启动。服务 Init / Shutdown 不用改。说明见 ` + heartbeatDocURL + `。`,
		Example: `roost add heartbeat --entity Scene
# game/entities/scene/heartbeat_beats.go：component.Register("frame", 100*time.Millisecond, component.onFrame)
# Nest handler（参数 view.SceneEntity）里：scene.HeartbeatOf(target).Beat("frame").Start()
roost generate`,
	},
	{
		Name: "behavior", Aliases: []string{"behaviors", "actionflow", "ai"},
		Summary:       "给实体加行为组件：actionflow.Behavior 挂在心跳上，可选 AI 心跳与 gameplay/state 目录",
		Usage:         `roost add behavior --entity <Entity> [--ai] [--state] [--service <service>] [--id <component-id>]`,
		Configuration: `没有心跳宿主时一并加上（同 roost add heartbeat）。写入 roost.yaml heartbeats.<entity>.behavior；生成部分 behavior_component_gen.go（Behavior 接实体的心跳宿主，--ai 时再构造 ai.NewBeatController 作观察者）由 project sync 重写；业务文件只建一次：behavior_actions.go（动作种类、组、注册表、跨组冲突、时间域钩子 timeDomain、onBehaviorReady、示例动作 ExampleAction）、game/handler/<entity>_behavior.go（发起示例动作、--ai 时设定示例策略的 Nest handler）、--ai 的 behavior_strategy.go（示例策略）、--state 的 states.go（Catalog 声明；Set / Gate 接线由业务写）。所有控制实体行为的逻辑都经动作；runner 不随事务回滚，handler 最后一步才发起动作。服务 Init / Shutdown 不用改。说明见 ` + behaviorDocURL + `。`,
		Example: `roost add behavior --entity Monster --ai --state
roost generate
# Nest：handlerStartExampleMonsterAction(monsterID, 500) 发起 500ms 的示例动作，主组心跳 100ms 一拍推进`,
	},
	{
		Name: "timedomain", Aliases: []string{"time-domain", "time_domains"},
		Summary:       "给场景实体加时间域：倍速、慢放、时停（只做场景级）",
		Usage:         `roost add timedomain --entity <Scene> [--id <component-id>]`,
		Configuration: `要求实体有 DAO。在 DAO 定义里加 TimeAnchorBusiness / TimeAnchorDomain / TimeRate 三个 nopersist,sync 字段（随同步下发、不落库；要持久的场景改成 persist），实体加组件字段（两处之后归业务）；生成部分 timedomain_component_gen.go（加载时 timedomain.New 并发布、DAO 适配）由 project sync 重写；倍率范围写在 timedomain_config.go（业务文件，只建一次，缺省 [0, 4]）。SetRate 只在场景自己的锁内调用，提交后才发布给成员；成员的行为组件在 behavior_actions.go 的 timeDomain 里返回场景的域。说明见 ` + timeDomainDocURL + `。`,
		Example: `roost add timedomain --entity Scene
# 场景的 Nest handler（参数 view.SceneEntity）：scene.TimeDomainOf(target).Domain().SetRate(2)`,
	},
	{
		Name: "skill", Aliases: []string{"skills", "ability"},
		Summary:       "生成稳定 roost-core/skill JSON 骨架和启动期编译目录",
		Usage:         `roost add skill <name>`,
		Configuration: `创建 game/modules/skills/<name>.json；首次创建同时生成 catalog.go 与 catalog_test.go（已有目录缺测试时补上，两者都归业务、只建一次）。空骨架只 finish，不预设伤害、目标或资源规则。CompileAll 使用稳定 /skill import，对所有嵌入定义严格 Parse/Compile，重复 ID 或 error diagnostic 返回错误。catalog_test.go 的 TestSkillCatalogCompiles 用同一路径编译全部 JSON，go test ./game/modules/skills/ 与 roost project doctor 的 skills:catalog 项拦住写坏的定义；服务启动时也调用一次 CompileAll，失败拒绝启动（Init 归业务，需自己接上）。工程用自定义 CompileEnvironment 时把测试里的环境换成同一个。`,
		Example: `roost add skill Fireball
# 编辑 game/modules/skills/fireball.json
go test ./game/modules/skills/          # TestSkillCatalogCompiles 编译全部定义
# 服务 Init：skills.CompileAll(skill.DefaultCompileEnvironment())，失败返回错误`,
	},
	{
		Name: "mods", Aliases: []string{"mod", "kit-mods"},
		Summary: "配置并自动补齐 Wiring Mod 依赖",
		Usage: `roost add mod <name> -service <service>
roost project new <name> -module <go-module> -mods <comma-separated-mods>`,
		Configuration: `可用 Mod：lock、ops、statslog、configdata、etcd、redis、mongo、nats、sync、remote_entity、remote_mirror（只读进程的 Remote 快照，与 remote_entity 互斥）、dataengine、nest、heartbeat、saga。Data Engine 是唯一持久化引擎；添加 nest 或 saga 时自动补齐 dataengine、mongo 和 nats。`,
		Example: `roost add mod saga -service game
# roost.yaml
services:
  game:
    mods: [configdata, etcd, redis, mongo, nats, dataengine, nest, saga]`,
	},
	{
		Name: "lobby", Aliases: []string{"relay", "room", "rooms"},
		Summary: "开房间联机：托管大厅 lobby 与转发 relay，可以不带 game（房主客户端做 host）",
		Usage: `roost add lobby [<name>]
roost add relay [<name>]
roost project new <name> -module <go-module> -template lobby
roost project doctor`,
		Configuration: `lobby（HTTP 建房 / 列房 / 加入）与 relay（TCP / WebSocket 转发，只看帧头、不解析载荷）是 roost-core 的托管服务（services.<name>.framework: lobby / relay），直接面向客户端：不在总线上应答，业务服务不能 uses 它们。roost add lobby / roost add relay 声明托管服务（缺省名与命令同名；工程没有托管 account 时一并声明 account），sync 写出配置、部署与 bootstrap（lobby 进程装 redis、nats、etcd 与 account 的 ClientMod，经 account 的 ValidateGameToken 认游戏账号 token；relay 装 redis、nats、etcd，没有协作者文件；同一池共用 Redis 库或 Cluster，etcd 租约只登记实例地址与能力，负载样本按 registry 前缀在 Redis 中单独过期），再补 account 配置：account.services 列出工程里的每个 lobby、relay 与玩家服务（kind 分别是 lobby、relay、game），account.games 加上 lobby.games 的游戏（token_ttl 2h）。生成的配置：lobby.listen 0.0.0.0:(8080+端口块)，lobby.games 一个以工程名命名的游戏（max_members 8）；relay.listen 0.0.0.0:(7100+端口块)、advertise_addr 127.0.0.1:(7100+端口块)（生产示例 CHANGE_ME），WebSocket 7200+端口块；两边 token_key_env 都是 ROOST_RELAY_TOKEN_KEY（make dev-run 没设时用开发密钥，部署时自己设置，至少 16 字节），subject、registry 前缀按工程名派生、两边相同。-template lobby 是不带 game 的起点：托管 account、lobby、relay 和独立的 rank。roost add lobby [<name>] 同样给这个大厅声明 rank owner（复用已有 framework: rank，包括别名），将 owner 名写入 services.<大厅名>.uses。Lobby 只装 rank.NewClientMod()，业务经 app.Lookup[rank.Rank](registry, rank.CapabilityName) 取能力；relay 和其他玩家进程不因此安装。旧大厅普通 sync 不加 rank；在旧工程根运行 roost add lobby（已有别名如 hall 则 roost add lobby hall）显式升级，可重复执行。只加 relay 不会添加 rank。生成器只出框架骨架，客户端的登录与换游戏账号 token（gt2）是模块：roost module add portal 一条命令装上 account_auth（account 的协作者：开发登录 login.dev_token、渠道入口、玩家号计数器，替换生成的拒绝桩，doctor 的 collaborators:account 随之通过）与 portal（挂在 account 进程上的 HTTP 入口，web Mod 安装时代办）；客户端 POST /portal/login 带 game（或 /portal/game-token）拿 gt2，再以 Authorization: Bearer <gt2> 调大厅。这种工程没有区服：/portal/servers 的区服清单为空，/portal/enter 带 account 的 server_invalid 拒绝。doctor 的 lobby-relay:* 检查：account.services 列全了 lobby、relay、玩家服务；lobby 与 relay 的 token_key_env 是同一个变量；relay 的生产示例 advertise_addr 不是回环地址；同池负载样本的 Redis 逻辑库一致（地址别名、环境或种子不同提示核实）；lobby.games 的每个游戏都在 account.games 里。部署模板发布 lobby 的 HTTP 端口与 relay 的 TCP、WebSocket 端口（k8s 容器与 Service 端口、NetworkPolicy 只放行带 player-access 标签的命名空间，生产 compose 的 ports），并注入 relay 令牌密钥：k8s 引用 Secret <app>-relay-token（secret.relay-token.example.yaml），compose 与 shell（install.sh 写进 release 的环境文件）用环境变量。接口与契约见 roost-core 的 docs/networking/lobby.md、docs/networking/relay.md。`,
		Example: `roost project new party -module example.com/party -template lobby
cd party
roost module add portal   # account_auth + portal：开发登录与 POST /portal/login 带 game 拿 gt2
# configs/service/config.account.yaml 末尾加 login.dev_token: dev-<随便什么>
roost project doctor
make dev-run      # account（portal :8080）、lobby（:8081）、relay（:7102，WebSocket :7202）、rank（内部总线）
# 已有 game 工程或旧大厅（已有大厅别名 hall 时用 roost add lobby hall）：
roost add lobby
roost add relay`,
	},
	{
		Name: "services", Aliases: []string{"framework-services", "hosted-services", "uses"},
		Summary: "把托管框架服务（排行、邮件、聊天……）接进工程：services.<name>.framework 与 uses",
		Usage: `# roost.yaml 里加一个托管服务进程，并让业务服务 uses 它，然后
roost project sync`,
		Configuration: `托管框架服务是 roost-core service/ 里现成的服务。总线上的共九个：account、chat、mail、match、session、activity、global、platform、rank，业务服务经 uses 调用；另有两个直接面向客户端的 lobby（大厅，HTTP）与 relay（转发，TCP / WebSocket），业务服务不能 uses 它们，用 roost add lobby / roost add relay 加（roost help lobby）。services.<name>.framework: <服务> 把一个进程声明为该托管服务（没有业务 Service，redis、nats 自动补齐，match、activity 另补 etcd）；它的协作者（身份校验、投递、频道策略……）在 services/<name>/collaborators.go（v1.47.0 起；早先生成的工程在 internal/service/<name>/），只生成一次、默认全部拒绝，doctor 的 collaborators:<name> 提示还没实现的。业务服务的 services.<svc>.uses: [<name>] 装配对应 ClientMod，并在 internal/service/<svc>/framework_clients_gen.go 生成类型化访问器（例如 Rank(registry) 返回 rank.Rank），在 Init 里取一次保存。已有工程接入一个：按下面改 roost.yaml 后 roost project sync（新服务的配置、部署与协作者文件随之生成），再 roost project doctor；用模块（roost module add chat / leaderboard / mailbox / login……）时不用手改，安装器声明模块用到的托管服务。roost project new -template game 缺省一个都不托管，-framework all 一次生成全部九个（或 -framework rank,chat 列出几个）并接到第一个业务服务；-template game-demo 托管全部九个。说明见生成工程的 docs/ROOST_YAML.zh-CN.md 与 docs/SERVICES.zh-CN.md。`,
		Example: `# roost.yaml：把排行接进已有的 game 服务
services:
  game:
    mods: [configdata, nest]
    uses: [rank]
  rank:
    framework: rank
# 然后
roost project sync
# game 的 Init 里
ranks, err := Rank(registry) // internal/service/game/framework_clients_gen.go`,
	},
	{
		Name: "dao", Aliases: []string{"database"},
		Summary: "生成私有存储、getter/mutator、dirty、patch、undo 和持久化代码",
		Usage: `roost add dao <name> --entity <owner>
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/dao@latest -def ./db/def -out ./db -pkg db [-force]`,
		Configuration: `--entity 会自动把 DAO import、DaoManager、dao tag 和接口 getter 接入 Entity；省略时只创建独立 DAO。定义使用 //roost:dao coll=<collection> db=<logical database> [dbscope=sid|global|boot]，db= 是逻辑库名（小写字母开头，小写字母、数字、下划线），add dao 骨架写 db=main；带 --entity 且实体不是 remote=managed 时骨架还写 dbscope=sid（本地实体按服分库，物理库 <库>_<sid>，换服 / 合服按 sid 库搬；起服预加载 preload=startup 要求实体的每个 DAO 都是 dbscope=sid），各服共享的数据改成 dbscope=global；同一个 DAO 按部署归属不同（例如地形按地图归属）时写 dbscope=boot，缺省按服分库，起服装配在第一次读写之前调用生成的 Set<Dao>DbScope 选定；物理 Mongo 库由服务配置 dataengine.databases（逻辑名 → 物理名，生成配置把 main 映射到按工程名派生的库）或 kitdataengine.WithDatabaseResolver 决定，启动时冻结，db/gen_databases.go 为每个逻辑库生成一个常量（DatabaseMain）并登记；改映射要先排空 WAL 并迁移数据。文档 _id 是完整 EntityID，用 roost id entity 换算；只给 noPersist 实体用、全字段 nopersist 的内存 DAO 写 //roost:dao nocoll（不编造集合名，不生成持久化路径）。每个生成字段（包括 nocoll 与嵌套类型）必须写 store:"稳定键"，推荐数字短键；缺失、重复或使用 bson tag 报错，变更 tag 对照上次生成物打印 WARN。字段一旦写 dao tag 就必须声明 persist/sync 意图；支持 persist、sync、nopersist、nosync、map=fast、map=sharded 和 -。不要声明 ID/id/tracker 保留字段。字段与 tracker 均为私有，业务通过生成方法访问。`,
		Example: `//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name  string          ` + "`store:\"1\" dao:\"persist,sync\"`" + `
    Items map[int64]int32 ` + "`store:\"2\" dao:\"persist,sync,map=fast\"`" + `
}

dao.SetName("alice")
dao.SetItems(1001, 3)
name := dao.GetName()`,
	},
	{
		Name: "entity", Aliases: []string{"entities"},
		Summary: "生成 Entity 工厂、组件/DAO 装配、Snapshot 和生命周期 hook",
		Usage: `roost add entity <name> [-category world|player_scoped|player|other|remote] [-remote managed]
roost add component <name> --entity <owner>
roost add dao <name> --entity <owner>
roost generate`,
		Configuration: `高层 add 命令自动分配 ID，并更新 Entity 的 ComponentManager/DaoManager 与字段 tag。实体的分类（-category，缺省 other）和托管方式（-remote managed）写进它的每个 EntityID，roost generate 登记后不能改，在 add entity 时就定；之后要改走 roost id reassign。add component 按组件包写法（compose 附录 A2）生成 game/components/<包>/<包>.go（类型号常量与工厂登记、Component、宿主接口 Owner、NewComponent）与 game/view/component_<包>.go（组件接口 <X> 与 <X>Holder），实体结构体只挂 ` + "`<x> *<包>.Component` comp:\"<包>.CompType<X>\"" + `，实体包里不写组件文件与 I<X>Entity；组件包已存在时只挂字段（挂到第二个实体）。roost generate 生成 Entity wire 的 getter、view 访问器 <X>()、实体接口 view.<E>Entity 与 handler 用的窄接口 view.I<X>Entity。只有一个 Entity 时 Component 可省略 --entity；多个时拒绝猜测。底层 Entity marker 使用 //roost:entity id=<n>：id 就是实体的 Kind，只写在标记上，roost generate 按它在接线文件里声明常量 EntityKind<类型>，代码里引用这个常量、不自己声明。标记上还可配置 category=、businessPool=short|long、remote=managed、sync=true、syncNamespace、subjectPacker；service=<服务名> 声明归属服务（只在那个服务注册锁住它的 handler，别的服务经 rpc 写；未声明时任何带 Nest 的服务都能写），改了之后先 roost project sync 再 roost generate。`,
		Example: `//roost:entity id=1
type Player struct {
    *entity.EntityBase
    entity.ComponentManager
    entity.DaoManager
    bag *bag.Component ` + "`comp:\"bag.CompTypeBag\"`" + `
    dao *db.PlayerDao  ` + "`dao:\"players\"`" + `
}`,
	},
	{
		Name: "companion", Aliases: []string{"companions", "companion-entity", "companionof", "dao-companion"},
		Summary: "给主 Entity 声明伴生 Entity：DAO 上声明自动装配，或手写实体用 companionOf",
		Usage: `# DAO 声明：在父 DAO 上写 entity:"companion" 或 entity:"companion,remote=managed"
roost generate
# 手写实体：在子实体的 //roost:entity 标记上写 companionOf=<主实体>
roost generate`,
		Configuration: `DAO 声明（优先）：父 DAO 字段写 entity:"companion"（普通伴生）或 entity:"companion,remote=managed"（managed 伴生），字段类型指向另一个有独立集合的 //roost:dao。关系字段不是父 DAO 的数据，不写 store、dao、bson、remoteview。一个被引用的 DAO 对应一个伴生 Entity；生成 game/entities/<包>/entity_declared.go（不要改），业务方法写在同包 business.go；类型名是 DAO 名去掉末尾 Dao/DAO。伴生沿用主体的 UniqueID，Kind 不同，完整 ID 用 entity.CompanionID(principalID, childKind) 算；Kind 保存在 db/companion_manifest.json，必须提交，删掉声明也保留占号。普通伴生随主体创建、恢复并挂接；managed 伴生在进入 Nest handler 前由 I/O 阶段准备；业务不调用 Create / Attach，也不能 Detach。父 DAO 必须挂在唯一的主 Entity 上；不能重复归属、成链或成环；managed 主体的伴生也必须 managed；ownership=shared 不参加伴生。手写实体（companionOf=<主实体>）：生成 Create<子>ForPrincipal(access, principal.ID())；两端都是普通本地 kind 时一步新建并挂接，任一端是 remote=managed 时要在已拿到写许可的 Nest handler 里调用 entity.AttachCompanion(child.ID())。两种方式在 handler 里都用 entity.GetCompanion[*<包>.<类型>]() 取已挂接的伴生，不加载也不创建。说明见 docs/core/dao-entity-relations.md 与 docs/core/entity-companions.md。`,
		Example: `//roost:dao coll=players db=main dbscope=sid
type PlayerDao struct {
    Name      string          ` + "`store:\"1\"`" + `
    Inventory *PlayerInventory ` + "`entity:\"companion\"`" + `
}

//roost:dao coll=player_inventory db=main dbscope=sid
type PlayerInventory struct {
    Items []int64 ` + "`store:\"1\"`" + `
}

// handler 里
inv, err := entity.GetCompanion[*playerinventory.PlayerInventory]()
if err != nil { return err }`,
	},
	{
		Name: "remoteview", Aliases: []string{"remote-view", "mirror", "snapshot-view"},
		Summary: "从 DAO 字段生成只读跨服视图（Mirror），handler 用 Remote 引用读取",
		Usage: `# 在持久 Mongo DAO 的顶层字段上写 remoteview:"<视图>[,<视图>]"
roost generate
# 请求 struct 里用 remote tag 声明要预取的视图
roost generate`,
		Configuration: `remoteview 写在持久 Mongo DAO 的导出顶层字段上，视图名用小写 snake_case；nocoll、nopersist、dao:"-"、Redis DAO 字段不能写，嵌套字段内部不能再写。roost generate 在 DAO 输出包生成 gen_remote_views.go：<类型><视图>Snapshot 值类型、深拷贝投影、scope/schema 与解码器。普通本地 Entity、普通伴生和 managed Entity 都能声明：本地实体的视图随 DataEngine 的 WAL 和 outbox 发布，managed 的随 Remote 提交发布；只有相关字段变化才发布，删除实体使全部视图失效。Mirror 沿用被观察实体的完整 EntityID，不分配新 ID；读伴生的视图用 entity.CompanionID 算出的伴生 ID。请求字段写 entity.RemoteViewRef 加 remote:"db.<Snapshot>,required"，Nest 在 I/O 阶段预取，handler 经生成的访问器读取，不取得写许可。RemoteViewRef.Version 填该视图已知的最低版本，首读填 0。生成工程按声明推导模块：普通视图给 Nest 业务服务装 remote_mirror，managed 宿主装 remote_entity；只读进程不注册权威 Entity 时，启动时调用 entity.RegisterRemoteDAOViews 登记解码器。视图载荷是完整 BSON，不改变客户端 EntitySync；视图名不是权限系统。要读完整的 DAO 镜像而不是字段视图，用手写 DTO 上的 //roost:mirror entityKind=... coll=...。说明见 docs/core/remote-mirror.md。`,
		Example: `//roost:dao coll=alliances db=game dbscope=global
type AllianceDao struct {
    Name     string ` + "`store:\"name\" remoteview:\"public,member\"`" + `
    Bonus    int64  ` + "`store:\"bonus\" remoteview:\"member\"`" + `
    Treasury int64  ` + "`store:\"treasury\"`" + `
}

// game/requests/alliance.go
type AllianceRequest struct {
    AllianceViewRef entity.RemoteViewRef ` + "`remote:\"db.AllianceMemberSnapshot,required\"`" + `
}`,
	},
	{
		Name: "nest", Aliases: []string{"handler", "sender"},
		Summary:       "生成 Entity 加锁调度、Sender、回滚和 durability 接入",
		Usage:         `go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/nest@latest -dir ./game [-sender=true] [-force]`,
		Configuration: `handler 使用 //roost:nest；rollback=state|undo，durability=memory|async|strict（不写时 async；生成的骨架都不写，按缺省 async），可加 sync。锁目标是开头的 Entity 参数：类型名含 Entity（如 view.IBagEntity、view.PlayerEntity）或用 target= / targets= 指明，两者都没有时 generate 报错；多个目标按全局顺序加锁。Remote read 放在带 remote tag 的 RemoteViewRef 字段。`,
		Example: `//roost:nest rollback=undo
func handlerTransfer(from view.IBagEntity, to view.IBagEntity, itemID int64) error {
    return nil
}`,
	},
	{
		Name: "protocol", Aliases: []string{"proto", "protobuf"},
		Summary:       "生成 Proto、PB Go、消息 ID、binding、handler、robot registry 和 manifest",
		Usage:         `go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/protocol@latest -def ./protocol/def -proto ./protocol/proto -pb ./protocol/pb -msgid ./protocol/msgid -bind ./protocol/player_bind -handlers ./internal/access/player/protocols_gen.go`,
		Configuration: `文件使用 //roost:proto package=<proto-package> go_package=<go-import;alias>；接口使用 //roost:protocol group=<group> handler=<name>；方法使用 //roost:msg id=<id>。支持 request/response、client push、server notify 和反向 proto 导入。Gate 会话路由的协议另用 //roost:protocol 的 session_route / owner / first_frame 与 //roost:msg 的 phase / format / min_body / max_body 声明，生成 msgid.FreezeSessionRoutes 和 manifest 里的 session_route 段，写法见 https://github.com/tjbdwanghaibo/roost-core/blob/main/codegen/docs/TAGS.zh-CN.md#会话路由协议 。`,
		Example: `//roost:protocol group=game handler=player
type GameProtocol interface {
    //roost:msg id=10001
    Ping(PingRequest) PingResponse
}`,
	},
	{
		Name: "client", Aliases: []string{"client-sync", "client-export", "client_export", "unity"},
		Summary: "前后端公共目录（client_export：协议与配置表）与客户端同步",
		Usage: `roost generate                      # 声明了 client_export 时整份写出导出目录（协议 shared/protocol、配置 shared/config）
roost generate --check              # 导出目录过期时失败
roost project doctor                # client-export:fresh、config-export:fresh
roost client sync --from <服务端工程> --to <客户端目录> [--lang csharp|ts] [--dry-run]
roost client sync --from <服务端工程> --config-code-to <代码目录> --config-data-to <数据目录> [--dry-run]`,
		Configuration: `roost.yaml 的 client_export 不默认开启；没声明的工程生成结果不变。dir 相对工程根，缺省 shared/protocol，产物提交进仓库；languages 可写 csharp、ts（可以都写；不写时只导出 proto 副本与 manifest.json）；csharp.namespace 可选：缺省协议在 Roost.Protocol、DAO 同步在 Roost.Dao.Sync、消息号与错误码在 Roost.Generated，写了则协议、消息号、错误码都在 <namespace>，DAO 同步在 <namespace>.DaoSync。导出目录：proto/protocol.proto、proto/dao_sync.proto、csharp/Protocol.cs 与 DaoSync.cs（protoc 生成）、csharp/DaoSyncApply.cs、MessageIds.cs、ErrorCodes.cs（Go 生成）；声明 ts 时另有 ts/protocol_pb.ts 与 dao_sync_pb.ts（protoc + protoc-gen-es 生成，target=ts、import_extension=js，64 位整数是 bigint）、ts/message_ids.ts（MessageIds 常量对象）、ts/error_codes.ts（ErrorCodes 常量对象与 errorCodeName / errorCodeMessage）；manifest.json（core / 生成器 / protoc / Google.Protobuf / protoc-gen-es / protobuf-es 版本，protocol/def 与同步字段的哈希，每个导出文件的哈希，消息号与错误码清单）。csharp 与 ts 都要 protoc 31.1（与 C# SDK 锁定的 Google.Protobuf 3.31.1 同版本）：依次找 client_export.protoc（顶层，相对路径按工程根；2026-11-18 起从 csharp.protoc 挪到这里，旧写法读 roost.yaml 时报错）、环境变量 ROOST_PROTOC、PATH，版本不对时 generate 报错并给出安装方法；生成器不下载 protoc。ts 另要 protoc-gen-es，版本必须等于 TS SDK（@roost/client）锁定的 @bufbuild/protobuf（现为 2.17.0）：依次找 client_export.ts.protoc_gen_es、环境变量 ROOST_PROTOC_GEN_ES、PATH，通常是在一个装了 @bufbuild/protoc-gen-es 的 node 工程里 npm ci 后的 node_modules/.bin/protoc-gen-es（要 node 22 以上），所以声明 ts 的服务端开发机要装 node。doctor 的 client-export:fresh 不跑 protoc，只核对导出文件哈希、protocol/def 与同步字段的哈希和错误码。client sync 先核对服务端导出目录的哈希，把 --lang 那种语言的目录（csharp/ 或 ts/）平铺拷进客户端目录并另存 manifest.json（服务端只声明一种语言时 --lang 可省，两种都声明时必须写；--lang ts 还提示客户端工程要装同版本的 @bufbuild/protobuf；--lang ts 暂不同步配置表，配置导出只有 C#），对比上次的 manifest 报告新增 / 变化 / 删除的消息号与错误码；上次同步写过、这次没有的文件删除；目录里不是上次同步写的同名文件拒绝覆盖；不生成 Unity 的 .meta。Unity 缺省走托管路线（GameClient + RoostClientDriver），直接编译导出的 csharp/；原生 RoostNativeDriver 是可选路线，见 client/unity/README.md。网页（TS / JS）客户端用 @roost/client 的 gate 与 protobuf 子路径（只走 WebSocket），直接编译导出的 ts/，见 client/ts/README.md。

配置表导出（client_export.config，不写就不导出；没声明的工程生成结果不变）：要 config feature，配置导出本身不要 protoc。协议导出只看显式开关 client_export.protocol：不写照常导出（client_export 下只写 config 时协议也照常用缺省值导出）；只要配置、不要协议的工程写 protocol: false，这时不导出协议、不找 protoc、doctor 不查 client-export:fresh；protocol: false 与 dir、languages、csharp 同时出现，或者 protocol: false 而没有 config，读 roost.yaml 时报错。config.dir 缺省 shared/config，不能在 configs/、game/ 等服务端目录下，也不能与协议目录重叠；config.tables 可选，列出的表必须存在且带客户端字段（side=s 的不行），空表示全部带客户端字段的表；config.csharp.namespace 缺省 Roost.Config。导出目录：data/<表>.json（只含客户端字段，只给服务端的字段与 side=s 的表绝不出现；普通表 {"rows":[...]}，object / kv 单个对象）、csharp/ConfigTables.cs（读取入口）、ConfigJson.cs（自带 JSON 解析器与规则检查）、ConfigTables.<类型>.cs（每张表一个：[Serializable] 行类型、表类型 Get / TryGet / All / By<index>，object / kv 是单例类型，kv 的 note 写成 XML 注释）、manifest.json（kind roost-config-export、core / 生成器版本、data_version 与 12 位短值、每张表的 schema 哈希 / 数据哈希 / 行数、每个文件的哈希）；data/ 下的 .json 与 csharp/ 下的 .cs 归生成器所有。generate 打印 omitted N tables / M fields 与数据版本。C# 是 netstandard2.1 纯 C#（不依赖 JsonUtility、不调用 UnityEngine、不用反射）：ConfigTables.Load(readText) 返回一个实例（没有静态可变状态），readText 收到 "monster.json" 这样的数据文件名；加载时核对每个文件的数据哈希（CRLF 统一成 LF），不一致抛出带表名的 ConfigLoadException，再检查 required / unique / min / enum / ref，报出表、行、字段。只给客户端数据；带 parser 的字段在客户端是 CSV 原文字符串；数据版本 ConfigTables.DataVersion 只记录、可显示或上报，没有运行时版本核对。doctor 的 config-export:fresh 不重新生成，只核对导出文件哈希、configs/schema 与 configs/table 算出的每张表 schema / 数据哈希与数据版本，并打印版本号。client sync 的 --config-code-to 与 --config-data-to 一起给：先核对导出哈希，csharp/ 拷进代码目录、data/ 拷进数据目录，服务端清单另存为代码目录里的 config-manifest.json（同步记录，含数据版本）；规则与协议同步相同（上次写过这次没有的删、不是上次同步写的同名文件拒绝覆盖、不生成 .meta），报告数据版本“旧 → 新”、表的增删、字段的增删与改类型、行数变化。`,
		Example: `client_export:
  dir: shared/protocol
  languages: [csharp, ts]
  protoc: tools/protoc-31.1/bin/protoc   # 可选（2026-11-18 前写在 csharp.protoc，已不认）
  csharp:
    namespace: Game.Protocol   # 可选
  ts:
    protoc_gen_es: web/node_modules/.bin/protoc-gen-es   # 可选，否则 ROOST_PROTOC_GEN_ES / PATH

ROOST_PROTOC=$HOME/tools/protoc-31.1/bin/protoc roost generate
roost client sync --from ../server --lang csharp --to ../client/Assets/Scripts/Protocol
roost client sync --from ../server --lang ts --to ../web/src/protocol

# 只导出配置表（不导出协议，不要 protoc）
client_export:
  protocol: false
  config:
    tables: [item, monster]   # 可选，缺省全部带客户端字段的表
    csharp:
      namespace: Game.Config  # 可选，缺省 Roost.Config

roost client sync --from ../server --config-code-to ../client/Assets/Scripts/Config --config-data-to ../client/Assets/StreamingAssets/Config
// C#：var tables = ConfigTables.Load(name => File.ReadAllText(Path.Combine(dir, name)));`,
	},
	{
		Name: "cfggen", Aliases: []string{"configgen", "config-data"},
		Summary:       "从 YAML schema 生成强类型配置表、对象、bean、索引和引用校验",
		Usage:         `go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/cfggen@latest -meta ./configs/schema/cfg.yaml -out ./configs/cfg -pkg cfg`,
		Configuration: `schema 支持 package、beans、tables、globals；表字段支持 type、key、index、skipempty 与规则 required（键必须出现且不为 null）、unique、min、enum、ref。规则生成为 cfg 标签，由 roost-core/configdata 在每次加载 / reload 时检查（与 tablegen 同一个检查器），违反即整次拒绝并点名表 / 行 / 字段 / 规则。运行时通过 RegisterGeneratedConfigData 注册到 roost-core/configdata。`,
		Example: `package: cfg
tables:
  - name: monster
    key: id
    fields:
      - {name: id, type: int32}
      - {name: scene_id, type: int32, index: true}`,
	},
	{
		Name: "tablegen", Aliases: []string{"table", "csv"},
		Summary:       "从 Go metadata 生成配置类型、CSV 模板并转换/校验 JSON",
		Usage:         `go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/tablegen@latest -meta ./configs/schema [-out dir] [-csv-template dir] [-csv dir -json dir] [-check] [-force]`,
		Configuration: `类型使用 //roost:table name=<name> file=<csv> json=<json> key=<field> 或 //roost:object。字段通过 csv/json/title 与规则 tag required/unique/min/enum（enum:"a|b"）/ref 描述。规则只有一份：生成的 loader 把它们交给 roost-core/configdata，在每次加载 / reload 时对 JSON 检查（required 能分清缺列与零值；ref 的非零值必须是目标表的主键），违反即整次拒绝、旧快照保持，错误点名表 / 行 / 字段 / 规则；CSV 转 JSON 与 -json ./configs/data -check 用同一个检查器提前反馈。生成的代码需要包含 configdata 规则的 roost-core。`,
		Example: `//roost:table name=monster file=monster.csv json=monster.json key=ID
type Monster struct {
    ID   int32  ` + "`csv:\"id\" json:\"id\" required:\"true\" unique:\"true\"`" + `
    Name string ` + "`csv:\"name\" json:\"name\"`" + `
}`,
	},
	{
		Name: "attribute", Aliases: []string{"attr", "attributes"},
		Summary: "生成属性 ID、mask、setter、派生公式、snapshot 和容器访问器",
		Usage: `roost add attribute <Profile> [--root dir]
roost generate
# 单独运行生成器（roost generate 读的就是这个目录）：
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/attribute@latest -dir ./game/modules/gameplay/attribute [-output file] [-force]`,
		Configuration: `roost add attribute 开启 attribute feature（project sync 写出 game/modules/gameplay/attribute/doc.go 与受控的 runtime.go，生成代码引用的 AttrID、AttributeProfile 等在那里）、写带 dirtyMask 的 profile 骨架并立即生成。手改 roost.yaml 的 features 开启时要先 roost project sync，否则 roost generate 报错指出缺 runtime.go。profile 使用 //roost:attribute index=<start> max=<count>（写在 type 上一行），必须带未导出的 dirtyMask uint64 字段（生成的 setter 写它）；导出字段都是属性且必须是整数，可用 attr:"name" 或 attr:"-"。_Field 方法定义派生公式，参数名必须匹配输入字段；循环依赖、未知字段和类型不一致会失败。`,
		Example: `//roost:attribute index=1 max=64
type PlayerProfile struct {
    HP        int64
    Attack    int64
    Power     int64
    dirtyMask uint64
}

func (p *PlayerProfile) _Power(Attack int64, HP int64) int64 {
    return Attack*2 + HP/10
}`,
	},
	{
		Name: "webroute", Aliases: []string{"web", "http"},
		Summary: "生成类型化 HTTP route 注册、请求解码和响应映射",
		Usage: `roost add webroute <name> [-service <svc>] [--root dir]
roost generate
# 单独运行生成器：
go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/webroute@latest -dir ./service/web [-force]`,
		Configuration: `add webroute 写 service/web/<name>.go 路由骨架、开启 webroute feature（doc.go 定义路由收到的 Service）、给宿主服务装 web Mod（wiring/web，配置 web.enabled / web.addr 缺省 127.0.0.1:8080 / web.allow_public_addr，以及 web.read_header_timeout 5s / web.read_timeout 15s / web.write_timeout 15s / web.idle_timeout 60s / web.max_body_bytes 1048576，超限回 413）并立即生成。服务 Init 里加一行 kitweb.RegisterRoutes(registry, &web.Service{}) 后路由可达：web Mod 在 Start 时 bind，service.started 时冻结路由表并开始 Serve，service.stopping 时停止接新请求；doctor 的 webroute:serve 在没人登记时 WARN。web Mod 不做鉴权，生产环境绑非回环地址要显式 web.allow_public_addr: true。handler 使用 //roost:web method=<HTTP method> path=<path> body=json|raw [headers=Header-Name:Field,...] [compress=gzip] [errors=<本包 ErrorMapper>] [status=<2xx>|response]。JSON 接受一个完整文档；headers= 只用于 body=json，解码后把 r.Header.Get(名) 赋给请求结构的 string 字段（头优先、缺失为空串、多值取第一个）；raw 使用 webroute.RawRequest（含 Header 与 Query）；compress=gzip 让不小于 1 KiB 的成功响应按 Accept-Encoding 协商 gzip，不接受的客户端照常拿明文，响应带 Vary: Accept-Encoding；errors= 让错误响应改用路由包里声明的 webroute.ErrorMapper（生成 WriteResultWithMapper）；status= 覆盖成功状态（2xx 固定值，或 response 由响应的 HTTPSuccessStatus() 决定、非 2xx 退回 200）；不写时行为不变。返回的错误按框架错误码映射：errcode 定义的错误回 400 {"ok":false,"code":<码>,"reason":<message>}，其余回 500 {"ok":false,"code":1,"reason":"server error"}（原文只进服务端日志）；要别的错误映射用 errors=，要别的成功状态用 status=。handler panic 回 500 并记带路由模板的日志；指标 web.request.total / web.request.duration 按路由模板计。重复 method/path、非法模式和错误签名会失败。`,
		Example: `//roost:web method=POST path=/gm/player body=json
func queryPlayer(ctx context.Context, svc *Service, req QueryRequest) (QueryResponse, error) {
    return QueryResponse{}, nil
}`,
	},
	{
		Name: "errcode", Aliases: []string{"error", "errors"},
		Summary:       "扫描错误码定义、检查冲突并导出 CSV",
		Usage:         `go run github.com/tjbdwanghaibo/roost-core/codegen/cmd/errcode@latest -root . -out docs/generated/errcode.csv`,
		Configuration: `扫描 errcode.Define(code, name, message) 常量调用；code/name 重复或非常量参数会失败。编号空间由 roost.yaml 的 ids.errcode 管理。`,
		Example: `var ErrItemNotFound = errcode.Define(100001, "item_not_found", "item not found")

roost id next errcode
roost generate`,
	},
	{
		Name: "saga", Aliases: []string{"transaction", "cross-service"},
		Summary: "生成跨服务 Saga 定义、步骤运行时（原生步骤 / Mongo 步骤）与原生步骤的 Nest handler 骨架",
		Usage:   `roost add saga <name> -service <service> -steps <step1,step2,...> [-native <step,...> -entity <Entity> -component <Component>]`,
		Configuration: `目标 Service 自动加上 saga Mod（补齐 dataengine、nats、mongo）。-steps 按执行顺序书写：生成的 Definition 原样保留这个顺序，Saga 按它推进、按它的倒序补偿；步骤名不能重复。-native 列出哪些步骤的业务是一笔 Nest 事务（必须是 -steps 的子集，不能重复），这些步骤走原生路径：改实体与实体里的回执同一条 WAL 记录，至多生效一次，不需要自己的幂等，落盘后结果直接发回协调器；-entity / -component 与 add handler 相同（工程只有一个 Entity 时 -entity 可省），-entity 的 DAO 生成回执字段 SagaReceipts 与 game/entities/<entity>/saga_receipts.go，服务要有 nest Mod。其余步骤是 Mongo 步骤：在 Mongo 事务里运行，调用别的服务要按 Command.IdempotencyKey 幂等。
生成物都是业务文件、只建一次：saga/<name>/definition.go（定义、步骤主题常量、EmitStart / Start、按业务键查结果的 Lookup）；saga/<name>/steps.go（State 与 EncodeState / DecodeState、每步正向与补偿的步骤体、按主题常量登记的 RegisterSteps、StartSteps；durable 为 <service>-<name>-<步骤>）；每个原生步骤两个 Nest handler：game/handler/<name>_<step>.go 与 <name>_<step>_compensation.go（参数带 saga.NativeStep，事务里调用 step.Complete，业务拒绝也提交）。骨架默认拒绝（"... is not implemented"），写完业务前 saga 不会报告成功。
服务的 Init / Shutdown 归业务、不改写：Init 里 steps, err := <name>.StartSteps(context.Background(), registry, <name>.StepDeps{})，Shutdown 里 if err := steps.Drain(ctx); err != nil { steps.Stop() }；roost project doctor 的 saga-steps:<name> 在没人调用 StartSteps 时 WARN。Nest handler 里启动一笔 saga：state, _ := <name>.EncodeState(<name>.State{...})；<name>.EmitStart(businessKey, state, deadline)。一个 (Type, businessKey) 在运行期间与结束后 saga.terminal_retention（缺省 1h）内只有一笔 saga，ID 由二者派生（saga.IDOf）：业务键取发起方能交还给客户端的值（例如请求号），之后在装了 saga Mod 的进程里 <name>.Lookup(ctx, engine, businessKey) 查结果（engine 是 app.Lookup[*saga.Engine](registry, mods.ModSaga)；saga.ErrNotFound 表示还没开始或结束超过保留期（开启 saga.cold_copy 时保留期外的终态从 Mongo 冷副本读，只读、不参与唯一性），终态 Completed / Compensated / Failed 即结果，ManualRequired 常驻等运维）。saga.coordinators 写跑协调器的 sid（生成配置写本服务的 sid）；超时、重试与回执参数在 saga 配置段（saga.step_defaults、saga.steps.<type>.<step>、saga.receipt_retention）。
容量：步骤的 durable 由服务的全部副本共用，每个副本同时处理至多 32 条命令；原生步骤的结果在 Nest 事务落盘（WAL fsync，WAL 放快盘）后直接发回协调器分区，发布成功才 ack 命令。参与方投影积压超过 saga.admission.high_records 时新 saga 被拒（saga.ErrBackpressure，启动 effect 自动重试），在途的照常推进。量大时按 sid 分片多进程，并给原生步骤加 kitsaga.WithAdmit 准入（命令只在拥有该实体的进程执行，见 game-demo 送礼 saga）。正式实现实测（macOS 单机，三节点 JetStream R3，原生步骤 pipelined 推荐配置下原生正向 128 并发约 1050 saga/s；Linux、跨机未测）：` + sagaCapacityDocURL + `；指南：` + sagaGuideURL + `。`,
		Example: `roost add saga gift -service game -steps debit,credit -native debit,credit -entity Player -component Wallet
roost add saga cross_server_trade -service game -steps reserve,deduct,deliver
roost generate`,
	},
	{
		Name: "effect", Aliases: []string{"outbox", "effects"},
		Summary: "生成 effect：载荷类型、topic 与持久性常量、Emit 辅助与消费服务的 SubscribeEffects 骨架；持久性 reliable（事务 outbox，缺省）/ best_effort，消费顺序 entity（缺省）/ none",
		Usage:   `roost add effect <topic> -consumer <service> [-delivery reliable|best_effort] [-order entity|none]`,
		Configuration: `<topic> 是点分名字（例如 player.level_up，saga.* 保留给 saga）。生成 game/modules/effects/<topic>.go（载荷 struct、Topic<Topic> 与 Delivery<Topic> 常量、Emit<Topic>(key, event)：在 Nest handler 里调用，事务回滚、被拒或结局未知都不发）与 internal/service/<consumer>/<topic>_consumer.go（start<Topic>EffectConsumer：kitdataengine.SubscribeEffects，载荷解不开返回 kitdataengine.PoisonEffect，durable <consumer>-<topic>）。都是业务文件、只建一次；effect 文件已存在时只建新消费服务的消费者（同一 effect 多个消费者）。消费服务需要 dataengine Mod（效果流与回执库取 dataengine.effects.*、dataengine.database，不另配）。
持久性（-delivery，生产方在 effect 文件里声明一次，消费者骨架引用同一常量；effect 文件已存在时不能再给 -delivery）：reliable（缺省）effect 与实体修改进同一条 WAL 记录，经事务 outbox 发到效果流，消费方带 Mongo 回执；best_effort 不进 WAL、没有 outbox 与回执，写到达持久点（回复调用方那一刻；async 事务因此升为 strict）后经 NATS 发一次，主题 <dataengine.effects.subject_prefix>_best_effort.<topic>，至多一次——写后发前进程停止、发送队列满（dataengine.effects.best_effort_queue）或连接断开都会丢，handler 出错只记日志与计数、不重投，只用于丢了有别处补的通知。
消费顺序（-order）：entity（缺省）信封 Key 相同的按到达顺序逐条处理；none 不按 Key 排队，只受 workers 上限。全局顺序是生产方 dataengine.projection.effect_order=wal 的事，不在消费者选。
reliable 语义：至少一次投递、按 EffectID 至多一次生效——handler 在 Mongo 事务里运行，经它的 ctx 写的 Mongo 与回执一起提交；调用别的服务在事务外，要按 envelope.EffectID 幂等。普通错误退避重投，PoisonEffect 丢弃并计 dataengine.effect_consumer.handled_total{result="poison"}。骨架默认返回错误（重投、不丢），写完业务前不会把 effect 当作已处理。
服务的 Init / Shutdown 归业务、不改写：Init 里 subscription, err := start<Topic>EffectConsumer(context.Background(), registry)，Shutdown 里 subscription.Drain()；roost project doctor 的 effect-consumer:<service>/<func> 在没人调用时 WARN。顺序与容量：一个副本同时跑至多 dataengine.effect_consumer.workers（缺省 16）个 handler，信封 Key（Emit 时给的 key）相同的 effect 按到达顺序逐条处理、不同 Key 并发，没有 Key 的不与任何 effect 排序；共享 durable 的副本之间不保证顺序。速率约 workers / handler 延迟，量大时加副本共享 durable。`,
		Example: `roost add effect player.level_up -consumer game
roost add effect player.online_notice -consumer game -delivery best_effort -order none
roost generate`,
	},
	{
		Name: "replication", Aliases: []string{"udp", "kcp", "quic", "lockstep"},
		Summary: "生成 UDP/KCP/QUIC 帧同步 Transport 装配入口",
		Usage: `roost project new <name> -module <go-module> -features nettransport-udp,nettransport-kcp,nettransport-quic
roost project sync`,
		Configuration: `feature 生成 internal/transport/generated.go：QUIC DATAGRAM、KCP reliable stream、UDP datagram 与 ReliableSender 组合。监听、TLS、票据、密钥和 Session 绑定由网关接入层提供。`,
		Example: `features:
  - nettransport-quic
  - nettransport-kcp
  - nettransport-udp`,
	},
	{
		Name: "config", Aliases: []string{"config-check"},
		Summary: "检查服务 YAML，并安全启停 player TCP",
		Usage: `roost config check --service <name> [--production] [--file path] [--keys-only] [--json] [--root dir]
roost config check --all [--production] [--keys-only] [--json] [--root dir]
roost config enable player-tcp [--service <name>] [--file path]
roost config disable player-tcp [--service <name>] [--file path]`,
		Configuration: `add transport tcp 会自动把禁用状态的完整配置补进开发和生产示例，不覆盖其他 YAML 内容。enable 会先检查 auth.go 不再是默认拒绝骨架，再只修改 enabled 标量；disable 始终可用。check 要求合法 YAML 和 sid，并按本服务全部 Mod 的声明检查值与键：框架段里没有声明的键（多半拼错）报错，可疑键先按编译出的进程里业务服务自己的声明复核；--file 按 config.<service>[.<变体>].yaml 认出服务，认不出时加 --service。--production 还拒绝危险默认值。键检查通过后，再交给编译出的进程跑 --check-config（跨键与跨 Mod 规则，例如 saga.start_effect_stream 必须等于 dataengine.effects.stream），与 doctor 的 config-check 同一处规则、同一个结论；工程编译不过时明确打印“cross-mod rules NOT checked”。--keys-only 只做键检查：不编译、不跑跨 Mod 规则，输出写明“cross-mod rules not checked (--keys-only)”。--all 另外比较各服务之间：声明里带 shared 的共享资源名（nats.prefix、syncbus.prefix、etcd.service_prefix、dataengine.effects.stream / subject_prefix 与 saga.start_effect_*、saga.database / stream / subject_prefix、remote_entity.mongo.database / snapshot_l2_key_prefix、singleton.key_prefix，以及业务时区 time.business_timezone / time.business_day_start）必须相同，开发配置集里带 listen 的监听地址（ops.addr、web.addr、player_access.tcp.addr，开关打开时）端口不得冲突，带 unique 的 etcd.advertise_addr 各服务不同（生成器按 roost.yaml 的 services.<name>.port_block 给 127.0.0.1:9000+N；开发配置端口与块号派生值不一致时只 WARN）；doctor 的 config-across-services 是同一个检查。--json 在 stdout 输出每份文件的 keys / cross_mod 结论、cross_service 与 exit_code。退出码：0 全部通过（--keys-only 时跨 Mod 按要求不查）；1 命令没跑成（参数、roost.yaml）；2 键错误；3 跨 Mod 规则错误；4 跨服务不一致；5 检查没跑全（工程编译不过、跨 Mod 没查，或文件名认不出服务）；同时出现时取最小的非零码。业务独有段的拼写由 roost project doctor 检查。`,
		Example: `roost config check --all
roost config check --all --keys-only --json
roost config check --service game
roost config enable player-tcp --service game
roost project doctor --workflow player-tcp
roost config disable player-tcp --service game
roost config check --service game --production --file configs/service/config.game.prod.yaml`,
	},
	{
		Name: "id", Aliases: []string{"ids", "id-next", "id-check"},
		Summary: "分配并检查协议、Entity、Component 和错误码编号",
		Usage: `roost id next <kind> [--group group]
roost id check
roost id entity <entity-id>
roost id entity --unique <id> (--entity <Name> | --kind <n> --category <n> [--remote])
roost id reassign <CompanionDao|Entity> [--kind <n>]
roost id rename <OldName> <NewName>
roost id release <kind>`,
		Configuration: `编号范围位于 roost.yaml 的 ids。kind 可使用 protocol、entity、component、errcode；protocol 可按 group 划分范围。entity 子命令在完整 EntityID（DAO 文档的 _id、日志里的 entity=）与唯一号（玩家 ID）、kind、category 之间双向换算：布局 [remote(1)][unique(52)][kind(8)][category 低 2 位]；--entity 取实体标记上的 id=（Kind）、category 与 remote=managed，解码时也据此注明 kind 名。实体的 Kind、分类的低两位、Remote 位是存储身份，登记在 db/companion_manifest.json，登记后 roost generate 只核对不改；reassign 是改它们的唯一入口：换 Kind 用 --kind <n>（伴生不写时取下一个空闲号），清单和标记上的 id= 一起改，常量由随后的 roost generate 重新生成；伴生在普通与托管之间切换也用它，换一个号；手写实体改分类或托管方式时先改标记上的 category= / remote=managed，再不带 --kind 运行，Kind 不动。换号时旧号连同让出它的类型记进 retired，不再给任何类型，用旧号建出的 EntityID 不再指向这个类型。数据都不迁移。号的归属只看清单，一个号只有一个主；rename 在实体或伴生 DAO 改名之后把登记挪到新名字下（先改源码里的名字），号不动；不执行它，改了名的伴生会被当成新类型另分一个号，旧数据读不到且没有报错。release 放出一个没有类型在用的号（让出的、已删类型留下的），号下有没有数据由执行的人确认。清单只由 roost generate 和这三条命令写，不要手改，也不要手改已登记标记上的 id=：手改检测不了。换号以写清单为准，标记没写完时再跑同一条命令补完；换号后还没重新生成时，check 指出接线文件里的常量还是旧号。`,
		Example: `roost id next -group game protocol
roost id next entity
roost id check
roost id entity 9217029
roost id entity --unique 9001 --entity Player
roost id reassign PlayerInventory
roost id reassign Guild --kind 12
roost id rename Guild Clan
roost id release 3`,
	},
	{
		Name: "format", Aliases: []string{"fmt", "format-check"},
		Summary:       "检查仓库 Go 文件是否经过 gofmt",
		Usage:         `roost format check`,
		Configuration: `该命令只检查，不修改文件；修复使用 gofmt 或 make fmt。CI 的 make ci 已包含 fmt-check。`,
		Example: `make fmt
roost format check`,
	},
	{
		Name: "deploy", Aliases: []string{"deployment", "docker", "kubernetes", "k8s", "shell"},
		Summary: "生成 Shell/systemd、Docker 和 Kubernetes 生产部署基线",
		Usage: `roost project sync
make cicd-check
make image-build VERSION=v1.0.0
make k8s-render ENV=staging`,
		Configuration: `生成项目包含可复现 CI、独立依赖升级、Release，以及 Shell、Docker、K8s 三套受保护环境部署 workflow。Shell 使用不可变 release、校验和、原子切换和 readiness 回滚；Docker 使用 digest、distroless nonroot 和 Compose 健康检查；K8s 使用 staging/production overlay、server-side dry-run、探针/PDB/NetworkPolicy，带 WAL 的服务使用 StatefulSet 与独占 RWO PVC。普通 CI 不解析 latest。`,
		Example: `make cicd-check
make deploy-shell SERVICE=game SID=1000 VERSION=v1.0.0 CONFIG=/etc/roost/game.yaml
make deploy-docker IMAGE=ghcr.io/example/planet@sha256:<digest> ENV_FILE=/etc/roost/planet.env
make deploy-k8s ENV=staging IMAGE=ghcr.io/example/planet@sha256:<digest>`,
	},
}

func isHelpToken(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "help", "-h", "--help":
		return true
	default:
		return false
	}
}

func runHelp(args []string, stdout io.Writer) error {
	if err := validateHelpTopics(); err != nil {
		return fmt.Errorf("invalid help catalog: %w", err)
	}
	if len(args) == 0 || (len(args) == 1 && (strings.EqualFold(args[0], "list") || isHelpToken(args[0]))) {
		printHelpOverview(stdout)
		return nil
	}
	if len(args) != 1 {
		return errors.New("usage: roost help [list|all|<capability>]")
	}
	if strings.EqualFold(args[0], "all") {
		for index, topic := range helpTopics {
			if index > 0 {
				fmt.Fprintln(stdout, "\n------------------------------------------------------------")
			}
			printHelpTopic(stdout, topic)
		}
		return nil
	}
	topic, ok := findHelpTopic(args[0])
	if !ok {
		return fmt.Errorf("unknown help capability %q; run roost help to list capabilities", args[0])
	}
	printHelpTopic(stdout, topic)
	return nil
}

func runContextHelp(command []string, stdout io.Writer) error {
	if err := validateHelpTopics(); err != nil {
		return fmt.Errorf("invalid help catalog: %w", err)
	}
	if len(command) == 0 {
		printHelpOverview(stdout)
		return nil
	}
	// Config subcommands share one safety contract. Prefer it over the
	// player-tcp alias so `config enable player-tcp --help` explains the
	// fail-closed enable/disable behavior rather than only the transport shape.
	if command[0] == "config" {
		if topic, ok := findHelpTopic("config"); ok {
			printHelpTopic(stdout, topic)
			return nil
		}
	}
	joined := strings.Join(command, "-")
	for _, candidate := range []string{joined, command[len(command)-1], command[0]} {
		if topic, ok := findHelpTopic(candidate); ok {
			printHelpTopic(stdout, topic)
			return nil
		}
	}
	return fmt.Errorf("no help topic for %q; run roost help to list capabilities", strings.Join(command, " "))
}

func findHelpTopic(name string) (helpTopic, bool) {
	name = strings.ToLower(strings.TrimSpace(name))
	for _, topic := range helpTopics {
		if topic.Name == name {
			return topic, true
		}
		for _, alias := range topic.Aliases {
			if alias == name {
				return topic, true
			}
		}
	}
	return helpTopic{}, false
}

func printHelpOverview(w io.Writer) {
	fmt.Fprintln(w, "roost-codegen - Roost 游戏服务器工程与代码生成工具链")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "用法:")
	fmt.Fprintln(w, "  roost help                         显示能力目录")
	fmt.Fprintln(w, "  roost help <能力>                  显示配置、命令和示例")
	fmt.Fprintln(w, "  roost help all                     显示全部专题")
	fmt.Fprintln(w, "  roost <顶级命令> --help            显示对应专题")
	fmt.Fprintln(w, "  roost version                      显示已安装版本")
	fmt.Fprintln(w, "  roost env doctor                   检查本机工具和 PATH")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "第一次使用: roost help beginner")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "能力:")
	width := 0
	for _, topic := range helpTopics {
		if len(topic.Name) > width {
			width = len(topic.Name)
		}
	}
	for _, topic := range helpTopics {
		fmt.Fprintf(w, "  %-*s  %s\n", width, topic.Name, topic.Summary)
	}
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "示例: roost help beginner | roost help entity | roost help versions")
	fmt.Fprintln(w, "完整文档: README.md、docs/CODEGEN_REFERENCE.zh-CN.md、docs/PROJECT_GENERATOR.zh-CN.md")
}

func printHelpTopic(w io.Writer, topic helpTopic) {
	fmt.Fprintf(w, "%s - %s\n\n", topic.Name, topic.Summary)
	fmt.Fprintln(w, "用途:")
	fmt.Fprintln(w, indentHelp(topic.Summary))
	fmt.Fprintln(w, "\n命令:")
	fmt.Fprintln(w, indentHelp(topic.Usage))
	fmt.Fprintln(w, "\n配置/标记:")
	fmt.Fprintln(w, indentHelp(topic.Configuration))
	fmt.Fprintln(w, "\n示例:")
	fmt.Fprintln(w, indentHelp(topic.Example))
}

func indentHelp(value string) string {
	lines := strings.Split(strings.TrimSpace(value), "\n")
	for index := range lines {
		lines[index] = "  " + lines[index]
	}
	return strings.Join(lines, "\n")
}

func validateHelpTopics() error {
	seen := make(map[string]string)
	for _, topic := range helpTopics {
		if strings.TrimSpace(topic.Name) == "" || strings.TrimSpace(topic.Summary) == "" || strings.TrimSpace(topic.Usage) == "" || strings.TrimSpace(topic.Configuration) == "" || strings.TrimSpace(topic.Example) == "" {
			return fmt.Errorf("help topic %q is incomplete", topic.Name)
		}
		names := append([]string{topic.Name}, topic.Aliases...)
		for _, name := range names {
			name = strings.ToLower(strings.TrimSpace(name))
			if owner, exists := seen[name]; exists {
				return fmt.Errorf("help alias %q is shared by %s and %s", name, owner, topic.Name)
			}
			seen[name] = topic.Name
		}
	}
	return nil
}

func helpTopicNames() []string {
	names := make([]string, 0, len(helpTopics))
	for _, topic := range helpTopics {
		names = append(names, topic.Name)
	}
	sort.Strings(names)
	return names
}
