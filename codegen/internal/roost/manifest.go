package roost

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const ManifestName = "roost.yaml"

// frameworkErrcodeLast 是 infra/base/errcode.FrameworkCodeLast 的副本：生成器不 import 运行时
// （根包 TestCoreDependencyBoundary），两处须同时修改。框架段 1–999 只由 errcode 包分配。
const frameworkErrcodeLast = 999

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

var releaseVersionPattern = regexp.MustCompile(`^v([0-9]+)\.([0-9]+)\.([0-9]+)$`)

// minimumVersions 是当前生成物要求的最低框架版本；latest 仍是默认策略。
// v1.65.0：生成器与生成物无新要求，随发版后提高（latest 默认策略下，下限低于最新版时装完模块再 sync 会升 go.mod）。
// v1.64.0：声明会话路由的协议生成代码 import 新增的 client/wire/sessroute；实体标记 id= 必写、Kind 常量由生成器写，v1.63.0 的 CLI 不认这种写法。
// v1.63.0：独立 Gate 可选 player_access.gate.dual；锁步双通道使用显式 WithFlush 接线；WorldTBS 模块验证使用 FreshBattleUnits。v1.62.0 项目留版时继续使用同版 CLI。
// v1.62.0：DAO 声明的伴生（entity:"companion"）生成的注册代码调用 entity.RegisterDeclaredCompanion，v1.61.1 没有这个接口。
// v1.51.0：roost add gate 生成的独立 Gate（access.player.gate、accessplayertcp.NewGateMod、Game Ingress 接线）；随发版后提高。
// v1.53.0：生成的 Gate 装配传 wiring/gate.Options 的 GateService / GameService；随发版后提高。
// v1.54.0：生成的 bootstrap 把模块配置声明交给 wiring/modulehost，声明了 websocket 的 server_gen 读 trusted_proxies，
// lobby / relay 工程装配 wiring/lobby、wiring/relay；随发版后提高。
// v1.55.0：生成的 Remote 登记对 ownership=shared 的 kind 调 entity.DeclareRemoteSharedKind（facebook、team），game-demo 机器人场景写 group，
// mailbox+rehome 读 mail Summary 的 BroadcastsBehind；随发版后提高。
// v1.56.0：portal 模板用 httpserver.CheckCORSOrigins / RouteRegistrar.Options 与登录 enter，account 配置按游戏分账号号
// （Identities、AccountIDs、Games），relay 转交帧带 epoch；随发版后提高。
// v1.57.0：portal / login 模板按连接方式给地址（account.ServerPresence.WSAddr、CheckWebSocketAddr、portal_transport_unavailable），
// 生成器按组件包写法生成（game/components、game/view），purchase / mailbox 用 durability=pipelined；随发版后提高。
// v1.52.0：单实例锁存 etcd（kitetcd.SingletonStore）、entity.Publish 与实体事件登记（生成的 <实体>_event_gen.go）；随发版后提高。
// v1.50.0：生成工程的功能包放 game/modules/<包>/（模块的 runtime.package、生成器的 skills / effects / heartbeat /
// gameplay/attribute 都在那里）、CopyHandedOffEntity 出错时列出可能已写入的文档；随发版后提高。
// v1.49.0：模块后台 manager 收尾（activity 的 ScanHost、cellworld 的 NewCellWorldHost、login 的 NewLoginPresence、
// room 的 NewRoomPresence）、PlayerRuntime.ConnectionActive / SessionCount、account 区服登记表、HandlerMeta.AsyncCompletion；
// 随发版后提高。
// v1.48.0：模块 manager 登记（login 的 NewLoginNotices、rehome 的 NewRehomeBackground）、CellWorld 线上格式 v13
// （SubjectFromCell / SubjectFromBase）与后台 checkpoint 缺省打开；随发版后提高，避免装完模块再 sync 升 go.mod。
// v1.47.0：生成物用 infra/network/playeraccess（玩家接入层进 core）、game/managers 登记点与生成的 lifecycle、
// 本地 Nest 实体起服预加载（preload / preload_order）；旧 core 缺这些包与 API。
// v1.46.0：随 v1.46.0 发版后提高（project sync 的 versions.core 缺省 latest：下限低于已发布的最新版时，
// 装完模块再 sync 会把 go.mod 的 core 升上去，安装后的工程与 sync 结果不一致）。
// v1.45.0：业务模块与登录链路——生成物用 wiring/modulehost（模块托管在 account 等框架服务上）、gateway 的
// GameDependencies.OnActivated 与新签名的 SessionActive(registry, principal)，以及 account 的进服票据与区服清单；旧 core 缺这些 API。
// v1.44.0：saga 路由步骤（Step.Routed、StartRequest.Route、saga.SidRoute、kitsaga.WithSidRoute），生成的 EmitStart / Start
// 多 route 参数；saga WireVersion 4，旧 core 缺这些 API、线格式不兼容。
// v1.43.0：实体同步帧协议 2 / subject 信封 v3（增量不带身份、有状态 Decoder）与 DAO 增量不带 entity_id，
// 生成物调用 entity.MergeSyncViewPriorities、entitysync.Decoder 与新的同步视图；旧 core 线格式不兼容、缺这些 API。
// 抬高最低版本要在该版 tag 推上去之后单独提交：project sync 类测试会联网取最低版本，tag 未推时 pretag 必然失败。
// v1.40.0：轻量整字段登记使用 nest.MarkPersistField 与 PersistChange.FullMask。
// v1.39.0：递归 BSON 持久化生成物使用 nest.MarkPersistPath、PersistChange.Paths 与
// SyncChange.ReplacementCount；新生成物配 v1.38.0 实编因缺少这些 API 失败。
// v1.38.0：递归 PB 增量生成物依赖 dataengine.SyncPath / SyncChange / Tracker.ReadSyncChanges，
// 以及嵌套 DirtyHook.SetChangeNotify；旧 core 无这些 API。DAO 同步格式 3 要求服务端和客户端一起重生成。
// v1.35.0：DAO 的 PB 字段补丁编码与生成 Robot 使用新的协议表、PlayerTCPType、CallChecked 和运行报告；
// 新生成物不能配旧 core，默认 DAO 同步编码号由 BSON 1 改为 PB 2，服务端与客户端必须一起重新生成。
// v1.34.0：声明了 access.player.sync_groups 的工程，生成的 bootstrap 与实体包 sync_group.go 调用只在 v1.34.0
// 才有的 selfsync.Groups / selfsync.MustNewGroups / selfsync.Config.Groups；接入更早的 core 时编译失败。
// v1.32.0：//roost:web 写了 compress=gzip（含与 errors= 同用）或 status=response 的路由，生成物调用只在 v1.32.0
// 才有的 webroute.WriteCompressedResult / WriteCompressedResultWithMapper / SuccessStatus（经 httpserver.JSONCompressed）；
// 接入更早的 core 时这类路由编译失败。只写 errors= 用的 WriteResultWithMapper 早已存在。
// v1.31.0 生成物用到只在 v1.31.0 才有的包与 API：game-demo 引用 gameplay/heartbeat、movement、state、timedomain 与
// wiring/sidmerge，钉 v1.29.0 时 tidy 报 `module ...@latest found (v1.29.0), but does not contain package ...`；
// 另有 DAO 包的 gen_databases.go、去掉业务时间实参的 Sender、saga 原生步骤的 MustRegisterNativeStepHandler 与
// JetStream 协调器配置（saga.coordinators 等键）。更早的要求（roost.yaml 的 port_block、DAO 持久文档、
// wiring/selfsync、entitytimer）同样包含在内，不能接入更早的 core。
// 此版本尚未发布时，验收用本地 source-head replace；发布后再验证真正的 minimum 下载。
var minimumVersions = VersionSpec{
	Core: "v1.65.0",
}

type Manifest struct {
	Schema     int                    `yaml:"schema"`
	Project    ProjectSpec            `yaml:"project"`
	Versions   VersionSpec            `yaml:"versions"`
	CICD       CICDSpec               `yaml:"cicd"`
	SharedMods []string               `yaml:"shared_mods,omitempty"`
	Services   map[string]ServiceSpec `yaml:"services"`
	Access     map[string]AccessSpec  `yaml:"access,omitempty"`
	Features   []string               `yaml:"features,omitempty"`
	Sagas      []string               `yaml:"sagas,omitempty"`
	// Timers 是按实体的持久定时器（roost add timer --entity <Entity>），键为实体名（snake）。
	Timers map[string]TimerSpec `yaml:"timers,omitempty"`
	// Heartbeats 是按实体的心跳宿主与行为组件（roost add heartbeat / roost add behavior --entity <Entity>），
	// 键为实体名（snake）。
	Heartbeats map[string]HeartbeatSpec `yaml:"heartbeats,omitempty"`
	// TimeDomains 是场景时间域（roost add timedomain --entity <Scene>），键为实体名（snake）。
	TimeDomains map[string]TimeDomainSpec `yaml:"time_domains,omitempty"`
	IDs         map[string]IDSpace        `yaml:"ids,omitempty"`
	// Modules 是已安装的业务模块（roost module add），键为模块名：每个模块在本工程里拥有的文件、
	// 主 DAO 字段与分配到的号。由安装器写入；手工改它不会改动工程里的文件。
	Modules map[string]InstalledModule `yaml:"modules,omitempty"`
	// ClientExport 是前后端公共协议目录（client_export）：声明了它，roost generate 把客户端要的协议产物整份写进
	// 导出目录（见 client_export.go）；不声明时生成结果不变。
	ClientExport *ClientExportSpec `yaml:"client_export,omitempty"`

	// configuredShutdown is each service's longest shutdown.total_timeout
	// found in the project's configs, filled by withConfiguredShutdown when
	// rendering into an existing project. The deployment grace periods never
	// go below it. Not part of roost.yaml.
	configuredShutdown map[string]time.Duration
	// relayTokenKeyEnv 是工程配置里 lobby / relay 的 token_key_env（withRelayTokenKeyEnv 读出）：部署模板按它注入 relay
	// 令牌密钥。不是 roost.yaml 的一部分。
	relayTokenKeyEnv string

	// servicePackages is the Go package name each internal/service/<name>/
	// directory already uses, filled by withServicePackages when rendering
	// into an existing project. Not part of roost.yaml.
	servicePackages map[string]string
	// gameManagers 是 manager 列表放在 game/managers/managers.go 的业务服务（withServicePackages 按磁盘与清单算出，见 gameManagersService）。
	gameManagers string

	// ownerServices 是至少拥有一个 kind 的服务（//roost:entity service=），由 withEntityOwners 从工程源码读出，
	// 渲染 bootstrap 时给这些服务装归属 handler 的 Mod。Not part of roost.yaml.
	ownerServices map[string]bool
	// ownedRemote 表示有 Remote 托管 kind 声明了归属服务：每个装 remote_entity 的服务都把别的服务拥有的
	// Remote kind 交给 RemoteEntityMod（WithForeignKinds）。Not part of roost.yaml.
	ownedRemote bool
	// routeServices 是拥有 Remote 托管 kind 的服务：它们的 RemoteEntityMod 带 WithRouteKinds，实体加载后登记路由；
	// preloadServices 是其中有 preload=startup kind 的服务：再带 WithPreloadKinds 并装 RemotePreloadMod。
	// Not part of roost.yaml.
	routeServices   map[string]bool
	preloadServices map[string]bool
	// localPreloadServices 是起服预加载本地实体（//roost:entity preload=startup，非 remote）的服务：bootstrap 给它们装
	// kitdataengine.NewLocalPreloadMod(registry.LocalPreloadKinds("<service>")...)。Not part of roost.yaml.
	localPreloadServices map[string]bool
	// playerAuthenticatorFactory 表示工程的 internal/access/player/tcp 声明了 func NewAuthenticator()（登录模块的 auth.go）：
	// 声明了 Gate 时 Game Ingress 用它（withServicePackages 从磁盘读出）。Not part of roost.yaml.
	playerAuthenticatorFactory bool
	// declaredMods 由 DAO 的 entity / remoteview 声明推导，不回写 roost.yaml。
	// 业务只声明一次能力；配置、部署和 bootstrap 使用同一份实际依赖。
	declaredMods    map[string][]string
	declaredRuntime bool
}

type ProjectSpec struct {
	Name   string `yaml:"name"`
	Module string `yaml:"module"`
}

type VersionSpec struct {
	Core string `yaml:"core"`
}

// retiredVersionKeys 是 versions 下已退役、不再解码的键及其拒绝说明。严格解码本来就会拒绝未知键，
// 这里提前按名字拒绝，让错误说清为什么退役、该怎么改（手工删掉这一行），而不是只报 "field not found"。
//
// codegen：合仓后生成器就是 roost-core/codegen/cmd/roost，“codegen 版本”就是
// roost-core 版本，再写一个数字只会和 versions.core 不一致；生成的 Makefile 按 versions.core 运行生成器。
//
// skill / service：合仓前 roost-skill / roost-service 两个模块的版本策略；两者早已是 roost-core 的包，
// 不再有单独的版本。旧工程的 import 改写工具（upgrade --consolidate）一并删除。
//
// kit：合仓后 kit 是 roost-core 的包（wiring/），它的“版本”就是 versions.core；它过去的下限 v1.14.8
// 与基于它的 feature 检查（nettransport >= v1.1.0、saga >= v1.4.0）都已被 versions.core 的下限覆盖。
var retiredVersionKeys = map[string]string{
	"kit":     "kit is a package of roost-core (wiring/) and follows versions.core",
	"codegen": "the generator ships inside roost-core and the Makefile runs it at versions.core",
	"skill":   "skill is a package of roost-core and follows versions.core",
	"service": "the framework services are packages of roost-core and follow versions.core",
}

// rejectRetiredVersionKeys 在严格解码前检查 versions 下的退役键；raw 不是合法 YAML 时交给解码报错。
func rejectRetiredVersionKeys(raw []byte) error {
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil || len(document.Content) == 0 {
		return nil
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode {
		return nil
	}
	var joined error
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "versions" || root.Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		versions := root.Content[i+1]
		for j := 0; j+1 < len(versions.Content); j += 2 {
			key := versions.Content[j].Value
			if reason, retired := retiredVersionKeys[key]; retired {
				joined = errors.Join(joined, fmt.Errorf("versions.%s (%s) is retired and no longer read: %s; delete the line by hand", key, versions.Content[j+1].Value, reason))
			}
		}
	}
	return joined
}

// CICDSpec contains only non-secret delivery policy. Credentials, production
// configuration and kubeconfig belong to protected deployment environments.
type CICDSpec struct {
	Provider     string   `yaml:"provider"`
	Registry     string   `yaml:"registry"`
	Environments []string `yaml:"environments"`
	Deploy       []string `yaml:"deploy"`
}

type ServiceSpec struct {
	Mods []string `yaml:"mods,omitempty"`
	// Framework names a roost-service service this process hosts — account,
	// mail, match or chat — instead of business code. The generated
	// bootstrap registers that service's Server with its owner Mod; the Mod's
	// collaborators come from internal/service/<name>/collaborators.go.
	Framework string `yaml:"framework,omitempty"`
	// Uses lists the framework services this process calls. Business services
	// also get typed accessors. For a hosted lobby it may select just its rank
	// owner; an old lobby with no uses still calls account only.
	Uses []string `yaml:"uses,omitempty"`
	// Rpcs lists the project's own cross-process services this business
	// service owns (roost add rpc): internal/rpc/<name>, whose owner Mod the
	// bootstrap assembles into this process.
	Rpcs []string `yaml:"rpcs,omitempty"`
	// UsesRpcs lists project rpcs (owned by another service) this business
	// service calls; each assembles the generated ClientMod here.
	UsesRpcs []string `yaml:"uses_rpcs,omitempty"`
	// PortBlock 是本服务的端口块号（port_blocks.go）：开发配置里的 ops 端口 9100+N、etcd.advertise_addr 9000+N 等都由它
	// 派生。由生成器分配并写进 roost.yaml，一经分配不再改变；nil 只出现在内存里刚加进来、还没写回的服务上。
	PortBlock *int `yaml:"port_block,omitempty"`
}

// AccessSpec declares an application-owned request boundary. Access layers
// are deliberately separate from Kit Mods: they translate authenticated
// sessions and generated protocols into injected Nest senders.
type AccessSpec struct {
	Service    string   `yaml:"service"`
	Transports []string `yaml:"transports,omitempty"`
	// SelfSync（只用于 player）让每个在线玩家经 Entity Sync 收到自己的 Player 状态：生成的 bootstrap 改用
	// wiring/nest.NewModWithEntitySync 并装上 wiring/selfsync，player TCP Mod 接上连接生命周期，
	// protocol/def/self_sync.go 声明推送编号。Player 的标记缺省按 sync=true；没写 subjectPacker= 时 entity
	// 生成器写默认 packer（player_sync_packer_gen.go，"self" 视图含 DAO 全部 sync 字段），generate / doctor
	// 检查就绪情况。默认关。
	SelfSync bool `yaml:"self_sync,omitempty"`
	// SyncGroups（只用于 player，需要 self_sync）列出“按组推送”的实体包名（game/entities/<name>，如 party_room）：
	// 实体的同步视图推给组里的成员（房间里的玩家），与自身视图共用同一个 Manager、同一条玩家连接、同一个推送编号
	// （wiring/selfsync.Groups）。project sync 在实体包里创建一次业务文件 sync_group.go（SyncGroup 变量，视图键由业务定），
	// bootstrap 把它交给 PlayerSelfSync；成员关系由业务 handler 调 SyncGroup.Join / Leave / Disband。
	SyncGroups []string `yaml:"sync_groups,omitempty"`
	// Gate（只用于 player，需要 tcp）是独立 Gate 服务的名字（roost add gate）：玩家连那个服务的进程（生成的 Gate Mod），
	// Gate 经 NATS 转给本服务的 Game Ingress，本服务不开嵌入 TCP。Gate 服务照常声明在 services 下（mods: etcd、nats，
	// uses: account）；规则见 gate.go。
	Gate string `yaml:"gate,omitempty"`
}

// TimerSpec 是一个实体的持久定时器组件。project sync 按它重写生成部分（组件、节点类型、Tick handler、
// bootstrap 里的驱动装配）；业务回调文件只在缺失时创建。
type TimerSpec struct {
	// Component 是组件名（snake），缺省 timer：game/entities/<entity>/<component>_component_gen.go。
	Component string `yaml:"component"`
	// ID 是组件类型号（ids.component 段内），由 roost add timer 分配。
	ID int64 `yaml:"id"`
	// Service 是运行该实体 Nest 的服务：它的 bootstrap 装 wiring/entitytimer 驱动。
	Service string `yaml:"service"`
	// Dao 是存放节点的 DAO 类型（如 PlayerDao）：roost add timer 在它的定义里加节点 map 与种子两个字段。
	Dao string `yaml:"dao"`
	// Types 是实体内已分配的业务类型号；持久节点依赖它，不回收已分配的号。
	Types map[string]int32 `yaml:"types,omitempty"`
}

type IDSpace struct {
	Min    int64              `yaml:"min,omitempty"`
	Max    int64              `yaml:"max,omitempty"`
	Groups map[string]IDRange `yaml:"groups,omitempty"`
}

type IDRange struct {
	Min int64 `yaml:"min"`
	Max int64 `yaml:"max"`
}

func DefaultManifest(name, module string, services, mods, features []string) Manifest {
	if module == "" {
		module = "github.com/tjbdwanghaibo/" + name
	}
	if len(services) == 0 {
		services = []string{"game"}
	}
	if len(features) == 0 {
		features = []string{"protocol", "config", "entity", "nest", "dao", "errcode"}
	}
	shared := []string{"lock", "ops", "statslog"}
	if len(mods) == 0 {
		mods = []string{"configdata", "etcd", "redis", "mongo", "nats", "syncbus", "remote_entity", "dataengine", "nest", "manager"}
	}
	svc := make(map[string]ServiceSpec, len(services))
	for _, service := range services {
		svc[service] = ServiceSpec{Mods: append([]string(nil), mods...)}
	}
	return Manifest{
		Schema:     1,
		Project:    ProjectSpec{Name: name, Module: module},
		Versions:   VersionSpec{Core: "latest"},
		CICD:       defaultCICDSpec(),
		SharedMods: shared,
		Services:   svc,
		Features:   uniqueSorted(features),
		IDs: map[string]IDSpace{
			"protocol":  {Groups: map[string]IDRange{"game": {Min: 10000, Max: 19999}}},
			"entity":    {Min: 1, Max: 255},
			"component": {Min: 2000, Max: 2999},
			"errcode":   {Min: 100000, Max: 199999},
		},
	}
}

func LoadManifest(root string) (Manifest, error) {
	manifest, err := decodeManifest(root)
	if err != nil {
		return Manifest{}, err
	}
	if err := manifest.Validate(); err != nil {
		return Manifest{}, err
	}
	if err := manifest.requirePortBlocks(); err != nil {
		return Manifest{}, err
	}
	manifest, err = manifest.withDeclaredRuntime(root)
	if err != nil {
		return Manifest{}, err
	}
	if manifest.ClientExport != nil {
		if abs, err := filepath.Abs(root); err == nil {
			manifest.ClientExport.projectRoot = abs
		}
	}
	return manifest, nil
}

// loadManifestForUpgrade decodes an older manifest without applying the
// current version floor first. The upgrade command merges the requested
// policies and validates the resulting manifest before it is saved. YAML
// fields remain strict so this path cannot silently discard unknown data.
func loadManifestForUpgrade(root string) (Manifest, error) {
	return decodeManifest(root)
}

func decodeManifest(root string) (Manifest, error) {
	path := filepath.Join(root, ManifestName)
	raw, err := os.ReadFile(path)
	if err != nil {
		return Manifest{}, fmt.Errorf("read %s: %w", path, err)
	}
	return decodeManifestBytes(path, raw)
}

func decodeManifestBytes(path string, raw []byte) (Manifest, error) {
	if err := rejectRetiredVersionKeys(raw); err != nil {
		return Manifest{}, fmt.Errorf("decode %s: %w", path, err)
	}
	manifest := Manifest{CICD: defaultCICDSpec()}
	decoder := yaml.NewDecoder(strings.NewReader(string(raw)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&manifest); err != nil {
		return Manifest{}, fmt.Errorf("decode %s: %w", path, err)
	}
	return manifest, nil
}

func (m Manifest) Marshal() ([]byte, error) {
	m = m.withPortBlocks() // 新加的服务在写 roost.yaml 时拿到块号，之后不再改变
	if err := m.Validate(); err != nil {
		return nil, err
	}
	raw, err := yaml.Marshal(m)
	if err != nil {
		return nil, err
	}
	header := fmt.Sprintf(`# Roost project manifest. Run make sync after editing.
# versions.* defaults to latest; go.mod records the concrete release resolved
# for one build. Minimum: core %s. The generator runs at versions.core.
`, minimumVersions.Core)
	return append([]byte(header), raw...), nil
}

func (m Manifest) Validate() error {
	var joined error
	if m.Schema != 1 {
		joined = errors.Join(joined, fmt.Errorf("unsupported schema %d", m.Schema))
	}
	if !validName(m.Project.Name) {
		joined = errors.Join(joined, fmt.Errorf("invalid project name %q", m.Project.Name))
	}
	if !validModulePath(m.Project.Module) {
		joined = errors.Join(joined, fmt.Errorf("invalid module %q", m.Project.Module))
	}
	if len(m.Services) == 0 {
		joined = errors.Join(joined, errors.New("at least one service is required"))
	}
	for name, service := range m.Services {
		if !validName(name) {
			joined = errors.Join(joined, fmt.Errorf("invalid service name %q", name))
		}
		if resolved, err := resolveMods(service.Mods); err != nil {
			joined = errors.Join(joined, fmt.Errorf("service %s: %w", name, err))
		} else if contains(resolved, "remote_mirror") && contains(resolved, "remote_entity") {
			// 只读 Mirror 与写 Remote 的 Mod 发布同一个只读能力（remote_entity.mirror）；owner 进程用 RemoteEntityMod 的。
			joined = errors.Join(joined, fmt.Errorf("service %s: remote_mirror (read-only) and remote_entity (owner) cannot both be assembled; "+
				"a process that writes Remote entities reads snapshots through remote_entity, drop remote_mirror", name))
		}
		shared := make(map[string]bool, len(m.SharedMods))
		for _, mod := range m.SharedMods {
			shared[mod] = true
		}
		for _, mod := range service.Mods {
			if shared[mod] {
				joined = errors.Join(joined, fmt.Errorf("service %s repeats shared mod %q", name, mod))
			}
		}
	}
	if err := m.validateFrameworkServices(); err != nil {
		joined = errors.Join(joined, err)
	}
	if err := m.validatePortBlocks(); err != nil {
		joined = errors.Join(joined, err)
	}
	if err := m.validatePlayerGate(); err != nil {
		joined = errors.Join(joined, err)
	}
	if err := m.ClientExport.validate(); err != nil {
		joined = errors.Join(joined, err)
	}
	if m.ClientExport != nil && m.ClientExport.Config != nil && !hasFeature(m, "config") {
		joined = errors.Join(joined, errors.New("client_export.config exports configs/schema and configs/table, which need the config feature; add config to features"))
	}
	for name, access := range m.Access {
		if name != "player" {
			joined = errors.Join(joined, fmt.Errorf("unsupported access layer %q; supported: player", name))
		}
		if !validName(access.Service) {
			joined = errors.Join(joined, fmt.Errorf("access.%s.service is invalid", name))
		} else if _, exists := m.Services[access.Service]; !exists {
			joined = errors.Join(joined, fmt.Errorf("access.%s references unknown service %q", name, access.Service))
		}
		seenTransports := make(map[string]bool, len(access.Transports))
		for _, transport := range access.Transports {
			if transport != "tcp" && transport != "websocket" {
				joined = errors.Join(joined, fmt.Errorf("access.%s has unsupported transport %q; supported: tcp, websocket", name, transport))
			}
			if seenTransports[transport] {
				joined = errors.Join(joined, fmt.Errorf("access.%s repeats transport %q", name, transport))
			}
			seenTransports[transport] = true
		}
		// websocket 不是独立的接入：它是玩家 TCP 会话的第二个监听（gateway.TCPConfig.WebSocket），配置跟着 TCP 走。
		if seenTransports["websocket"] && !seenTransports["tcp"] {
			joined = errors.Join(joined, fmt.Errorf("access.%s transport websocket needs tcp (it is a second listener of the player TCP session); run: roost add transport tcp", name))
		}
	}
	for name, access := range m.Access {
		if !access.SelfSync {
			continue
		}
		if name != "player" {
			joined = errors.Join(joined, fmt.Errorf("access.%s.self_sync is only supported on access.player", name))
		} else if !contains(access.Transports, "tcp") {
			joined = errors.Join(joined, errors.New("access.player.self_sync needs the tcp transport (the generated player TCP Mod carries the connection lifecycle); run: roost add transport tcp"))
		}
		if !contains(m.Features, "entity") {
			joined = errors.Join(joined, errors.New("access.player.self_sync needs the entity feature (the player Entity is what the client sees)"))
		}
	}
	for name, access := range m.Access {
		if len(access.SyncGroups) == 0 {
			continue
		}
		if name != "player" || !access.SelfSync {
			joined = errors.Join(joined, fmt.Errorf("access.%s.sync_groups needs access.player.self_sync: true (groups ride on the self_sync manager and player connection)", name))
		}
		seen := map[string]bool{}
		for _, group := range access.SyncGroups {
			switch {
			case !validName(group):
				joined = errors.Join(joined, fmt.Errorf("access.%s.sync_groups: %q is not an entity package name (game/entities/<name>, e.g. party_room)", name, group))
			case group == selfSyncEntity:
				joined = errors.Join(joined, fmt.Errorf("access.%s.sync_groups: %q is the player entity, which self_sync already sends to its own player", name, group))
			case seen[group]:
				joined = errors.Join(joined, fmt.Errorf("access.%s.sync_groups repeats %q", name, group))
			}
			seen[group] = true
		}
	}
	if _, enabled := m.Access["player"]; enabled && !contains(m.Features, "protocol") {
		joined = errors.Join(joined, errors.New("access.player requires the protocol feature"))
	}
	if access, enabled := m.Access["player"]; enabled {
		if service, exists := m.Services[access.Service]; exists {
			resolved, err := resolveMods(service.Mods)
			if err == nil && !contains(resolved, "nest") {
				joined = errors.Join(joined, fmt.Errorf("access.player service %q requires the nest mod", access.Service))
			}
		}
	}
	if resolvedShared, err := resolveMods(m.SharedMods); err != nil {
		joined = errors.Join(joined, fmt.Errorf("shared_mods: %w", err))
	} else if contains(resolvedShared, "manager") {
		// Managers are selected per service type, so a process-wide manager
		// mod would start a service's singletons in every service. Putting it
		// in shared_mods is a wiring mistake, not a supported choice.
		joined = errors.Join(joined, errors.New("shared_mods: the manager mod is per service; declare it under services.<name>.mods"))
	}
	for _, feature := range m.Features {
		if !knownFeatures[feature] {
			joined = errors.Join(joined, fmt.Errorf("unknown feature %q", feature))
		}
	}
	if err := validateVersionPolicy("core", m.Versions.Core, minimumVersions.Core); err != nil {
		joined = errors.Join(joined, err)
	}
	if m.CICD.Provider != "github" {
		joined = errors.Join(joined, fmt.Errorf("cicd.provider must be github; got %q", m.CICD.Provider))
	}
	if m.CICD.Registry != "ghcr" {
		joined = errors.Join(joined, fmt.Errorf("cicd.registry must be ghcr; got %q", m.CICD.Registry))
	}
	for _, required := range []string{"staging", "production"} {
		if !contains(m.CICD.Environments, required) {
			joined = errors.Join(joined, fmt.Errorf("cicd.environments must contain %q", required))
		}
	}
	for _, required := range []string{"shell", "docker", "k8s"} {
		if !contains(m.CICD.Deploy, required) {
			joined = errors.Join(joined, fmt.Errorf("cicd.deploy must contain %q", required))
		}
	}
	for _, environment := range m.CICD.Environments {
		if !validName(environment) {
			joined = errors.Join(joined, fmt.Errorf("invalid cicd environment %q", environment))
		}
	}
	for _, deploy := range m.CICD.Deploy {
		if deploy != "shell" && deploy != "docker" && deploy != "k8s" {
			joined = errors.Join(joined, fmt.Errorf("unsupported cicd deploy target %q", deploy))
		}
	}
	joined = errors.Join(joined, m.validateModuleTimerRecords())
	for _, entityName := range sortedTimerEntities(m) {
		joined = errors.Join(joined, m.validateTimer(entityName))
	}
	for _, entityName := range slices.Sorted(maps.Keys(m.Heartbeats)) {
		joined = errors.Join(joined, m.validateHeartbeat(entityName))
	}
	for _, entityName := range slices.Sorted(maps.Keys(m.TimeDomains)) {
		joined = errors.Join(joined, m.validateTimeDomain(entityName))
	}
	for _, sagaName := range m.Sagas {
		if !validName(sagaName) {
			joined = errors.Join(joined, fmt.Errorf("invalid saga %q", sagaName))
		}
	}
	owners := map[string]string{}
	for _, name := range sortedServiceNames(m) {
		spec := m.Services[name]
		for _, rpc := range spec.Rpcs {
			if !validName(rpc) {
				joined = errors.Join(joined, fmt.Errorf("service %q: invalid rpc %q", name, rpc))
				continue
			}
			if m.isFrameworkService(name) {
				joined = errors.Join(joined, fmt.Errorf("service %q hosts a framework service and cannot own rpc %q", name, rpc))
			}
			if other, dup := owners[rpc]; dup {
				joined = errors.Join(joined, fmt.Errorf("rpc %q is owned by both %q and %q", rpc, other, name))
			}
			owners[rpc] = name
		}
	}
	for _, name := range sortedServiceNames(m) {
		spec := m.Services[name]
		for _, rpc := range spec.UsesRpcs {
			owner, ok := owners[rpc]
			if !ok {
				joined = errors.Join(joined, fmt.Errorf("service %q uses_rpcs %q, which no service owns (roost add rpc %s -service <owner>)", name, rpc, rpc))
			} else if owner == name {
				joined = errors.Join(joined, fmt.Errorf("service %q both owns and uses rpc %q; the owner reaches it in-process through the capability", name, rpc))
			}
			if m.isFrameworkService(name) {
				joined = errors.Join(joined, fmt.Errorf("service %q hosts a framework service and cannot declare uses_rpcs", name))
			}
		}
	}
	if len(owners) > 0 && !contains(m.Features, "rpc") {
		joined = errors.Join(joined, fmt.Errorf("services declare rpcs but the rpc feature is not enabled (roost add rpc enables it)"))
	}
	if len(m.Sagas) > 0 {
		hasSagaMod := false
		for _, service := range m.Services {
			hasSagaMod = hasSagaMod || contains(service.Mods, "saga")
		}
		if !hasSagaMod {
			joined = errors.Join(joined, errors.New("sagas require the saga mod on at least one service"))
		}
	}
	for kind, space := range m.IDs {
		if space.Min != 0 || space.Max != 0 {
			if space.Min <= 0 || space.Max < space.Min {
				joined = errors.Join(joined, fmt.Errorf("ids.%s has invalid range", kind))
			}
			if maximum, bounded := map[string]int64{"entity": 255, "component": 65535, "protocol": 4294967295}[kind]; bounded && space.Max > maximum {
				joined = errors.Join(joined, fmt.Errorf("ids.%s max %d exceeds framework encoding limit %d", kind, space.Max, maximum))
			}
			// 业务错误码不得落进框架段（errcode 包登记的码段归属）。
			if kind == "errcode" && space.Min <= frameworkErrcodeLast {
				joined = errors.Join(joined, fmt.Errorf("ids.errcode min %d overlaps the framework segment 1-%d; business codes start above it", space.Min, frameworkErrcodeLast))
			}
		}
		for group, r := range space.Groups {
			if !validName(group) || r.Min <= 0 || r.Max < r.Min {
				joined = errors.Join(joined, fmt.Errorf("ids.%s.groups.%s has invalid range", kind, group))
			}
			if kind == "protocol" && r.Max > 4294967295 {
				joined = errors.Join(joined, fmt.Errorf("ids.%s.groups.%s max %d exceeds framework encoding limit %d", kind, group, r.Max, uint64(4294967295)))
			}
		}
	}
	return joined
}

func defaultCICDSpec() CICDSpec {
	return CICDSpec{
		Provider:     "github",
		Registry:     "ghcr",
		Environments: []string{"staging", "production"},
		Deploy:       []string{"shell", "docker", "k8s"},
	}
}

func validName(name string) bool { return namePattern.MatchString(strings.TrimSpace(name)) }

func validModulePath(value string) bool {
	if value == "" || value != strings.TrimSpace(value) || len(value) > 1024 || strings.Contains(value, "//") {
		return false
	}
	for _, r := range value {
		if r <= ' ' || r == '\\' || r == ':' || r == '"' || r == '\'' {
			return false
		}
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == "" || segment == "." || segment == ".." || strings.HasPrefix(segment, ".") || strings.HasSuffix(segment, ".") {
			return false
		}
		for _, r := range segment {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("-._~", r)) {
				return false
			}
		}
	}
	return true
}

func versionAtLeast(version string, major, minor, patch int) bool {
	if strings.EqualFold(strings.TrimSpace(version), "latest") {
		return true
	}
	gotMajor, gotMinor, gotPatch, ok := releaseVersion(releasePrefix(version))
	if !ok {
		return false
	}
	if gotMajor != major {
		return gotMajor > major
	}
	if gotMinor != minor {
		return gotMinor > minor
	}
	return gotPatch >= patch
}

func validateVersionPolicy(name, value, minimum string) error {
	value = strings.TrimSpace(value)
	if strings.EqualFold(value, "latest") {
		return nil
	}
	// A pre-release pin (v1.14.0-alpha.4) is judged by its release prefix: it
	// carries the layout of that release, which is what the floor protects.
	release := releasePrefix(value)
	major, _, _, ok := releaseVersion(release)
	if !ok {
		return fmt.Errorf("versions.%s must be latest or a semantic release such as %s; got %q", name, minimum, value)
	}
	minimumMajor, minimumMinor, minimumPatch, _ := releaseVersion(minimum)
	if major != minimumMajor {
		return fmt.Errorf("versions.%s major v%d is incompatible with the current module path; use latest or v%d.x", name, major, minimumMajor)
	}
	if !versionAtLeast(release, minimumMajor, minimumMinor, minimumPatch) {
		return fmt.Errorf("versions.%s requires >= %s or latest; got %q", name, minimum, value)
	}
	return nil
}

var preReleaseSuffix = regexp.MustCompile(`^-[0-9A-Za-z][0-9A-Za-z.-]*$`)

// releasePrefix strips a pre-release suffix: v1.14.0-alpha.4 carries the
// layout and API of v1.14.0, which is what every floor here protects.
func releasePrefix(version string) string {
	version = strings.TrimSpace(version)
	if i := strings.IndexByte(version, '-'); i > 0 && preReleaseSuffix.MatchString(version[i:]) {
		return version[:i]
	}
	return version
}

func releaseVersion(version string) (major, minor, patch int, ok bool) {
	match := releaseVersionPattern.FindStringSubmatch(strings.TrimSpace(version))
	if match == nil {
		return 0, 0, 0, false
	}
	if _, err := fmt.Sscanf(match[1]+"."+match[2]+"."+match[3], "%d.%d.%d", &major, &minor, &patch); err != nil {
		return 0, 0, 0, false
	}
	return major, minor, patch, true
}

func resolvedModuleVersion(policy, minimum string) string {
	if strings.EqualFold(strings.TrimSpace(policy), "latest") {
		return minimum
	}
	return strings.TrimSpace(policy)
}

// splitList 解析逗号分隔的无序集合（Mod、feature）：去空、去重并排序，
// 使同一组值不论书写顺序都生成相同的 roost.yaml。顺序有含义的参数
// （Saga 步骤、-services 的第一个服务）用 splitOrderedList。
func splitList(raw string) []string {
	return uniqueSorted(splitOrderedList(raw))
}

// splitOrderedList 解析顺序有含义的逗号列表：只去掉空白项，保留书写顺序和
// 重复项，重复是否合法由使用方判断（Saga 步骤重复要报错，不能静默合并）。
func splitOrderedList(raw string) []string {
	var out []string
	for _, item := range strings.Split(raw, ",") {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func uniqueSorted(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	sort.Strings(out)
	return out
}
