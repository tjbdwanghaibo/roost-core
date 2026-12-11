package roost

import (
	"errors"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io"
	"path/filepath"
	"sort"
	"strings"
)

// frameworkServiceSpec describes one roost-service service a project can host
// as its own process (services.<name>.framework) and call from a business
// service (services.<name>.uses).
//
// Hosting means the generated bootstrap registers the service's Server as a
// subcommand with its owner Mod, on the Kit mods it depends on. Calling means
// the business service's process gets the ClientMod and a typed accessor.
// The collaborators the owner Mod requires — a Deliverer, a policy, an
// identity verifier — are business decisions, so they live in a file the
// generator creates once and never overwrites, with fail-closed defaults.
type frameworkServiceSpec struct {
	Package string
	// Path is where the package lives under service/, when that is
	// not the package name — activity is service/global/activity. Package
	// stays the Go package name because it is also the identifier the
	// generated bootstrap imports it as, and `svcglobal/activity` is not one.
	Path      string
	Interface string
	Depends   []string
	// Affinity marks a service whose RPC methods route by an affinity key
	// (//roost:rpc affinity=…): its generated ClientMod reaches one instance
	// per key through etcd discovery and refuses to start without it, and the
	// owning process must register in that discovery for callers to find it.
	// Both sides therefore get the etcd Mod.
	// TestFrameworkCatalogAffinityMatchesTheGeneratedClients keeps this in
	// step with the generated transports.
	Affinity bool
	ModArgs  []string
	// ModChain is the optional collaborators a hosted service wires AFTER
	// NewMod, as chained calls on the returned Mod (wiring's own shape for a
	// collaborator that has a defensible "none" — platform's pending-order
	// index is the first). Each entry is a method call whose argument names a
	// function in the project's collaborators file, so the default file must
	// define it too.
	ModChain []string
	Collabs  string
	// Direct 标记直接面向客户端的托管服务（lobby：HTTP；relay：TCP / WebSocket）：它们不在总线上应答，
	// 没有 Interface、ClientMod 与 service 包的 ServiceType，业务服务不能 uses 它们。bootstrap 按 wiring 包的
	// ServiceName 注册 Server，owner Mod 是 svc<Package>.NewMod(<ModArgs>)；ModArgs 为空时（relay）不生成
	// collaborators.go。-framework all、game-demo 与模块安装器只认总线服务（frameworkServiceNames）；Direct 服务
	// 用 roost add lobby / roost add relay 加（lobby_relay.go）。
	Direct bool
	// Clients 是托管进程自己要装的框架 ClientMod（排在 owner Mod 之前）：lobby 经 account 的 ValidateGameToken
	// 认游戏账号 token，所以装 account.NewClientMod()。被指向的服务必须托管在同一工程里（validateFrameworkServices）。
	Clients []string
}

// ImportPath 是服务域和接线模块各自根目录下的路径。
func (spec frameworkServiceSpec) ImportPath() string {
	if strings.TrimSpace(spec.Path) != "" {
		return spec.Path
	}
	return spec.Package
}

// 领域接口来自 service，NewMod 等启动接线来自 wiring；生成器不可用别名混淆两者。
const frameworkDomainModule = "github.com/tjbdwanghaibo/roost-core/service"

const frameworkServiceModule = "github.com/tjbdwanghaibo/roost-core/wiring"

var frameworkCatalog = map[string]frameworkServiceSpec{
	"account": {
		Package: "account", Interface: "Accounts", Depends: []string{"redis", "nats", "etcd"},
		ModArgs: []string{"Verifier()", "Allocator()", "NameRules()", "Metrics()"},
		Collabs: `// Verifier confirms a login identity with its channel (platform SDK,
// device attestation, …). The default refuses every login: an account
// service that cannot verify identities must not issue sessions.
func Verifier() account.IdentityVerifier {
	return account.VerifierFunc(func(context.Context, account.Identity) (account.Verified, error) {
		return account.Verified{}, errors.New("account: identity verifier is not configured; implement Verifier() in services/%[1]s/collaborators.go")
	})
}

// Allocator mints player ids per game server. The default refuses: ids must be
// globally unique and come from a source this project chooses.
func Allocator() account.PlayerIDAllocator {
	return account.AllocatorFunc(func(context.Context, int32) (int64, error) {
		return 0, errors.New("account: player id allocator is not configured; implement Allocator() in services/%[1]s/collaborators.go")
	})
}

// NameRules validates role names. The default bounds length and refuses
// whitespace; replace it with the project's own rules.
func NameRules() account.NameValidator {
	return account.NameValidatorFunc(func(raw string) error {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || len(trimmed) > 32 {
			return errors.New("name must be 1–32 characters")
		}
		if strings.ContainsAny(trimmed, " \t\n") {
			return errors.New("name must not contain whitespace")
		}
		return nil
	})
}
`,
	},
	"mail": {
		Package: "mail", Interface: "Mail", Depends: []string{"redis", "nats"},
		ModArgs: []string{"Broadcast()", "Metrics()"},
		Collabs: `// Broadcast delivers a broadcast envelope (AudienceBroadcast: a server, a
// guild, everyone) into the mailboxes in its scope — offline players and
// players who log in later included, not just whoever is online now. How is
// this project's choice (see mail.Deliverer). nil is a valid, fail-closed
// configuration: broadcasts are refused rather than dropped.
//
// The built-in strategy stores the envelope once and lets each mailbox pull
// it. To use it, return it here (the mail Mod gives it the Redis ledger under
// mail.key_prefix):
//
//	func Broadcast() mail.Deliverer { return mail.NewLazyBroadcast(mail.LazyBroadcastConfig{}) }
//
// and call Mail.PullBroadcasts once in the login endpoint with the player's
// mail.BroadcastProfile — Scopes: mail.ServerScope(role's server) and
// mail.GuildScope(guild) when in one; RegisteredAtUnix: account's
// Role.CreatedAtUnix (a player registered after a mail was sent does not get
// it) — and again when the guild changes. List and Summary then top up on
// their own. LazyBroadcastConfig.Eligible adds a business condition (level,
// VIP, ...) over BroadcastProfile.Attributes; Mail.RevokeBroadcast withdraws
// a broadcast from mailboxes that have not merged it yet.
//
// Writing your own Deliverer (a job that writes every mailbox, a nightly
// sweep) is the other way; Service.Deliver is idempotent per (mailbox, mail),
// so retries are safe.
func Broadcast() mail.Deliverer { return nil }
`,
	},
	"match": {
		Package: "match", Interface: "Matchmaker", Depends: []string{"redis", "nats"},
		Affinity: true,
		ModArgs:  []string{"Metrics()"},
		Collabs: `// The match service takes no matchmaking policy: it holds the queue and makes
// Commit atomic, and deciding which waiting tickets form a match is the game's
// job — a matchmaker in the game process reads Candidates, applies a
// match.Grouping (FirstComeGrouping, ScoreWindowGrouping or its own) and
// Commits. See the game-demo template's internal/service/<game>/matchmaker.go.
`,
	},
	"platform": {
		Package: "platform", Interface: "Platform", Depends: []string{"redis", "nats"},
		ModArgs:  []string{"Verify()", "Players()", "Deliver()", "Metrics()"},
		ModChain: []string{"WithPendingOrders(Pending())"},
		Collabs: `// Verify checks a provider callback's signature. The default refuses: a
// platform service that cannot tell a real callback from a forged one must not
// deliver anything, and "accept everything in development" is the setting that
// reaches production.
func Verify() platform.Verifier {
	return platform.VerifierFunc(func(context.Context, platform.Credential) (platform.Verified, error) {
		return platform.Verified{}, errors.New("platform: callback verifier is not configured; implement Verify() in services/%[1]s/collaborators.go")
	})
}

// Players resolves a channel account to this server's player id.
func Players() platform.PlayerResolver {
	return platform.PlayerResolverFunc(func(context.Context, platform.Verified) (int64, error) {
		return 0, errors.New("platform: player resolver is not configured; implement Players() in services/%[1]s/collaborators.go")
	})
}

// Deliver grants what was paid for. It is called at most once per order by
// the service, but it MUST be idempotent anyway: the service retries after a
// failure it could not classify, and a grant that ran and then failed to
// report looks identical to one that never ran.
func Deliver() platform.Deliverer {
	return platform.DelivererFunc(func(context.Context, platform.Order) error {
		return errors.New("platform: deliverer is not configured; implement Deliver() in services/%[1]s/collaborators.go")
	})
}

// Pending is this deployment's index of paid-but-undelivered orders: what the
// background retry loop reads every tick. nil is a defensible answer — a
// channel that re-delivers its callbacks recovers without one — and it is the
// default here because an index is a durable structure only the deployment can
// place. The Server says at start which mode it is in, so "off" is a visible
// choice rather than a silent one.
//
// An implementation keeps entries while an order is not terminal, retires them
// when it is, pages within the limit it is given, and survives a restart.
// It may implement platform.RegistryBound to receive the process's registry.
func Pending() platform.PendingOrders { return nil }
`,
	},
	"global": {
		Package: "global", Interface: "Routing", Depends: []string{"redis", "nats"},
		ModArgs: []string{"Metrics()"},
		Collabs: `// The global service takes no collaborators: a route is a binding between a
// game server and a coordination group, state this service owns outright, so
// there is no policy for a project to supply — what a project decides is who
// calls Bind and who drives a migration, and those are callers, not
// collaborators. Whether a game server is alive is not asked here: that is
// the App's singleton lock, read with app.SingletonLiveness.Live.
`,
	},
	"activity": {
		Package: "activity", Path: "activity", Interface: "Coordinator",
		Depends:  []string{"redis", "nats"},
		Affinity: true,
		ModArgs:  []string{"Metrics()"},
		Collabs: `// The activity service takes no collaborators: it aggregates what game
// servers report and says when a phase is collected. What the phase MEANS —
// which activity, what a point is worth, what the settlement pays — is the
// game's, and it stays in the game process, on the two sides of this service:
// the progress it applies and the dispatch it acks.
`,
	},
	"rank": {
		Package: "rank", Interface: "Rank", Depends: []string{"redis", "nats"},
		ModArgs: []string{"Metrics()"},
		Collabs: `// The rank service takes no collaborators: what is ranked, how a submit
// combines with the stored value and when a season ends are all the caller's
// (a board id, an UpdateMode and a RequestID per submit). Reset is
// deliberately absent from the bus interface — emptying a board is an
// operator action with an audit trail, not something every peer can reach.
`,
	},
	"session": {
		Package: "session", Interface: "Session", Depends: []string{"redis", "nats"},
		ModArgs: []string{"Release()", "Metrics()"},
		Collabs: `// Release frees a resource a run attached — a dungeon instance, a seat, a
// reservation on another service — when the run finishes, is left or expires.
// The session service calls it exactly once per attached resource; the default
// refuses, so a run cannot look released while the instance is still held.
func Release() session.Releaser {
	return session.ReleaserFunc(func(context.Context, session.Run, session.Resource) error {
		return errors.New("session: releaser is not configured; implement Release() in services/%[1]s/collaborators.go")
	})
}
`,
	},
	// lobby、relay（契约见 docs/networking/lobby.md、docs/networking/relay.md）：开房间场景的大厅与转发，直接面向客户端。
	"lobby": {
		Package: "lobby", Direct: true, Depends: []string{"redis", "nats", "etcd"}, Clients: []string{"account"},
		ModArgs: []string{"Tokens()"},
		Collabs: `// Tokens validates the game account token (gt2) a client sends to the lobby.
// nil is the default and the usual answer: the lobby asks the account service
// (account.ValidateGameToken through the account ClientMod this process
// assembles), and the game in the token must be the game of the request.
// Return your own implementation only when this project authenticates lobby
// players with another account system.
func Tokens() lobby.GameTokenValidator { return nil }
`,
	},
	"relay": {
		Package: "relay", Direct: true, Depends: []string{"redis", "nats", "etcd"},
	},
	"chat": {
		Package: "chat", Interface: "Messaging", Depends: []string{"redis", "nats"},
		ModArgs: []string{"Policy()", "Bodies()", "System()", "Rules()", "Metrics()"},
		Collabs: `// Policy decides who may publish to and read from a channel. The default
// refuses everything: a permissive policy is what a client-settable trust
// flag amounted to in the implementation roost-service replaces.
func Policy() chat.ChannelPolicy {
	return chat.PolicyFuncs{
		Publish: func(context.Context, chat.Sender, chat.Channel) error {
			return errors.New("chat: publish policy is not configured; implement Policy() in services/%[1]s/collaborators.go")
		},
		Read: func(context.Context, chat.Sender, chat.Channel) error {
			return errors.New("chat: read policy is not configured; implement Policy() in services/%[1]s/collaborators.go")
		},
	}
}

// Bodies registers the message body types this game allows.
func Bodies() *chat.BodyRegistry { return chat.NewBodyRegistry() }

// System authenticates the privileged system entry point from transport
// identity. The default refuses, so there is no system path until one is
// deliberately granted.
func System() chat.SystemAuthenticator {
	return chat.SystemAuthenticatorFunc(func(context.Context) (chat.SystemToken, error) {
		return chat.SystemToken{}, errors.New("chat: system authenticator is not configured")
	})
}

// Rules are the channel kinds and their scoping.
func Rules() []chat.ChannelRule { return chat.DefaultChannelRules() }
`,
	},
}

// frameworkServiceNames 是总线上的托管服务（业务服务可以 uses 的九个），按名字排序：-framework all、game-demo、
// 模块安装器与“九个框架服务”的说明按它。直接面向客户端的 lobby、relay（Direct）不在其中，见 hostedFrameworkNames。
func frameworkServiceNames() []string {
	names := make([]string, 0, len(frameworkCatalog))
	for name, spec := range frameworkCatalog {
		if !spec.Direct {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// hostedFrameworkNames 是 services.<name>.framework 能写的全部服务（总线服务加 lobby、relay），按名字排序。
func hostedFrameworkNames() []string {
	names := make([]string, 0, len(frameworkCatalog))
	for name := range frameworkCatalog {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// hasCollaborators 报告托管服务有没有 collaborators.go：owner Mod 有参数才有（relay 的 NewMod() 不取任何协作者）。
func (spec frameworkServiceSpec) hasCollaborators() bool { return len(spec.ModArgs) > 0 }

// isFrameworkService reports whether the named service hosts a roost-service
// service instead of business code.
func (m Manifest) isFrameworkService(name string) bool {
	return strings.TrimSpace(m.Services[name].Framework) != ""
}

// usesFrameworkServices reports whether anything in the project depends on
// roost-service: a hosted service or a business service that calls one.
func (m Manifest) usesFrameworkServices() bool {
	for _, service := range m.Services {
		if strings.TrimSpace(service.Framework) != "" || len(service.Uses) > 0 {
			return true
		}
	}
	return false
}

// effectiveServiceMods is a service's Kit mod set as the generator assembles
// it: the declared mods, plus what a hosted framework service depends on
// (Redis for state, NATS for the bus), plus NATS for a business service that
// calls a framework service through its ClientMod or owns / calls a project
// rpc.
func effectiveServiceMods(m Manifest, name string) []string {
	service := m.Services[name]
	mods := append([]string(nil), service.Mods...)
	if spec, ok := frameworkCatalog[strings.TrimSpace(service.Framework)]; ok {
		mods = append(mods, spec.Depends...)
		if spec.Affinity {
			// The owner registers in etcd so that callers routing by key
			// can find its sid.
			mods = append(mods, "etcd")
		}
	}
	for _, used := range service.Uses {
		if frameworkCatalog[strings.TrimSpace(m.Services[used].Framework)].Affinity {
			// The ClientMod routes by key through etcd discovery and refuses
			// to start without it.
			mods = append(mods, "etcd")
			break
		}
	}
	if len(service.Uses) > 0 || len(service.Rpcs) > 0 || len(service.UsesRpcs) > 0 {
		// The bus: a framework ClientMod, a project rpc's owner Mod (it
		// registers handlers) and a project rpc's ClientMod all ride on it.
		mods = append(mods, "nats")
	}
	mods = append(mods, m.declaredMods[name]...)
	return mods
}

func (m Manifest) validateFrameworkServices() error {
	var joined error
	names := sortedServiceNames(m)
	for _, name := range names {
		service := m.Services[name]
		framework := strings.TrimSpace(service.Framework)
		if framework != "" {
			spec, ok := frameworkCatalog[framework]
			if !ok {
				joined = errors.Join(joined, fmt.Errorf("service %s: unknown framework service %q; known: %s", name, framework, strings.Join(hostedFrameworkNames(), ", ")))
			}
			for _, client := range spec.Clients {
				if hostedServiceOf(m, client) == "" {
					joined = errors.Join(joined, fmt.Errorf("service %s hosts %s, which calls the %s service; host %s in this project too (roost add %s declares it)", name, framework, client, client, framework))
				}
			}
			if len(service.Uses) > 0 {
				// The only explicit hosted-to-hosted edge is Lobby → one Rank owner.
				// Leaving it absent is the legacy account-only assembly, not a migration error.
				if framework != "lobby" {
					joined = errors.Join(joined, fmt.Errorf("service %s hosts %s and cannot also declare uses; call other services from a business service", name, framework))
				} else if len(service.Uses) != 1 || m.Services[service.Uses[0]].Framework != "rank" {
					joined = errors.Join(joined, fmt.Errorf("service %s hosts lobby; uses may only select one hosted rank service (roost add lobby %s)", name, name))
				}
			}
			if access, ok := m.Access["player"]; ok && access.Service == name {
				joined = errors.Join(joined, fmt.Errorf("access.player cannot target framework service %s", name))
			}
		}
		seen := map[string]bool{}
		for _, used := range service.Uses {
			if seen[used] {
				joined = errors.Join(joined, fmt.Errorf("service %s repeats uses %q", name, used))
			}
			seen[used] = true
			target, ok := m.Services[used]
			if !ok || strings.TrimSpace(target.Framework) == "" {
				joined = errors.Join(joined, fmt.Errorf("service %s uses %q, which is not a framework service declared in services", name, used))
			} else if frameworkCatalog[strings.TrimSpace(target.Framework)].Direct {
				joined = errors.Join(joined, fmt.Errorf("service %s uses %q, but %s answers clients directly and has no bus client; drop it from uses", name, used, target.Framework))
			}
		}
	}
	return joined
}

// frameworkClientTargets returns service names (not framework kinds). Both bootstrap
// and doctor need the same resolved targets, including the lobby's implicit account.
func frameworkClientTargets(m Manifest, name string) []string {
	spec := m.Services[name]
	var targets []string
	for _, kind := range frameworkCatalog[spec.Framework].Clients {
		if target := hostedServiceOf(m, kind); target != "" {
			targets = append(targets, target)
		}
	}
	return append(targets, uniqueSorted(spec.Uses)...)
}

// lobbyRankAlias 限定本次显式接线的别名范围：只调整升级后的大厅及其实际依赖。
// 不改变未接 rank 的工程，也不替其他框架服务迁移子命令或 RPC 身份。
func lobbyRankAlias(m Manifest, name string) bool {
	kind := m.Services[name].Framework
	if name == kind || (kind != "lobby" && kind != "rank" && kind != "account") {
		return false
	}
	for lobby, spec := range m.Services {
		if spec.Framework == "lobby" && len(spec.Uses) == 1 && (name == lobby || name == spec.Uses[0] || (kind == "account" && name == hostedServiceOf(m, "account"))) {
			return true
		}
	}
	return false
}

func frameworkClientConstructor(m Manifest, target string) string {
	kind := m.Services[target].Framework
	client := fmt.Sprintf("svc%s.NewClientMod()", frameworkCatalog[kind].Package)
	if !lobbyRankAlias(m, target) {
		return client
	}
	return fmt.Sprintf("%sClientFor{%s, %q}", kind, client, target)
}

// Embed the concrete wiring client (including its optional interfaces). Only the
// fallback RPC address changes; an explicitly configured address still wins.
func aliasedClientSource(kind string) string {
	return fmt.Sprintf(`
type %[1]sClientFor struct {
	*svc%[1]s.ClientMod
	target string
}

func (c %[1]sClientFor) Init(cfg *viper.Viper) error {
	cfg.SetDefault("%[1]s.service_type", c.target)
	return c.ClientMod.Init(cfg)
}

func (c %[1]sClientFor) ConfigSchema() app.ConfigSchema {
	schema := c.ClientMod.ConfigSchema()
	schema.Keys = slices.Clone(schema.Keys) // wiring's declaration is shared
	for i := range schema.Keys {
		if schema.Keys[i].Name == "%[1]s.service_type" { schema.Keys[i].Default = c.target }
	}
	return schema
}
`, kind)
}

// renderFrameworkCollaborators is the business-owned file a hosted framework
// service's owner Mod is built from. Created once, never overwritten.
func renderFrameworkCollaborators(m Manifest, name string) string {
	spec := frameworkCatalog[m.Services[name].Framework]
	body := strings.ReplaceAll(spec.Collabs, "%[1]s", name)
	needsErrors := strings.Contains(body, "errors.New")
	needsStrings := strings.Contains(body, "strings.")
	needsContext := strings.Contains(body, "context.Context")
	var imports []string
	if needsContext {
		imports = append(imports, `"context"`)
	}
	if needsErrors {
		imports = append(imports, `"errors"`)
	}
	if needsStrings {
		imports = append(imports, `"strings"`)
	}
	imports = append(imports, "", `"github.com/tjbdwanghaibo/roost-core/infra/observe/servicemetrics"`)
	// The service package is imported only when the collaborators body
	// references it. A body that supplies nothing but Metrics() — match, whose
	// collaborators no longer include Grouping() — would otherwise ship an unused import,
	// and the generated project would not compile. Comments that
	// mention `match.Grouping` do not count: the check is on the AST.
	if bodyUsesPackage(body, spec.Package) {
		imports = append(imports, fmt.Sprintf("%q", frameworkDomainModule+"/"+spec.ImportPath()))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "// Package %s supplies the collaborators the %s service needs from this\n// project. roost-codegen created this file once and will not overwrite it.\n", m.servicePackage(name), spec.Package)
	fmt.Fprintf(&b, "package %s\n\nimport (\n", m.servicePackage(name))
	for _, imp := range imports {
		if imp == "" {
			b.WriteString("\n")
			continue
		}
		fmt.Fprintf(&b, "\t%s\n", imp)
	}
	b.WriteString(")\n\n")
	b.WriteString(body)
	// 默认把服务事件写进进程的 metrics 注册表（ops /metrics 导出）；以前返回 nil，事件无处落地。
	fmt.Fprintf(&b, "\n// Metrics receives the service's counters. The default writes them into the\n"+
		"// process's metrics registry, served as service_* series on the ops /metrics\n"+
		"// endpoint (labels service, op, reason, name, key). Turn them off with\n"+
		"// service_metrics.enabled: false in config, or by returning nil here; nil\n"+
		"// never fails an operation.\n"+
		"func Metrics() servicemetrics.Reporter { return servicemetrics.NewMetricsReporter(%q) }\n", name)
	return b.String()
}

// bodyUsesPackage reports whether the Go declarations in body refer to
// pkg through a selector expression (pkg.Something). It parses rather than
// searches text so that a mention inside a comment does not count.
func bodyUsesPackage(body, pkg string) bool {
	file, err := parser.ParseFile(token.NewFileSet(), "collaborators.go", "package p\n"+body, 0)
	if err != nil {
		// An unparsable body is caught by the caller's format.Source; be
		// conservative and keep the import so the error is the real one.
		return true
	}
	used := false
	ast.Inspect(file, func(n ast.Node) bool {
		if used {
			return false
		}
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if ident, ok := sel.X.(*ast.Ident); ok && ident.Name == pkg {
				used = true
			}
		}
		return true
	})
	return used
}

// renderFrameworkClients is the generated accessor file for a business
// service that calls framework services: one typed lookup per `uses` entry.
func renderFrameworkClients(m Manifest, name string) string {
	service := m.Services[name]
	used := append([]string(nil), service.Uses...)
	sort.Strings(used)
	var b strings.Builder
	b.WriteString(generatedHeader + "\n")
	fmt.Fprintf(&b, "package %s\n\nimport (\n\t\"fmt\"\n\n\t\"github.com/tjbdwanghaibo/roost-core/framework/app\"\n", m.servicePackage(name))
	for _, target := range used {
		spec := frameworkCatalog[m.Services[target].Framework]
		fmt.Fprintf(&b, "\tsvc%s %q\n", spec.Package, frameworkDomainModule+"/"+spec.ImportPath())
	}
	b.WriteString(")\n")
	for _, target := range used {
		spec := frameworkCatalog[m.Services[target].Framework]
		fmt.Fprintf(&b, `
// %[1]s returns the %[2]s service this process reaches through %[2]s.NewClientMod
// (roost.yaml: services.%[3]s.uses). Call it from Init and keep the result.
func %[1]s(r *app.Registry) (svc%[2]s.%[4]s, error) {
	service, ok := app.Lookup[svc%[2]s.%[4]s](r, svc%[2]s.CapabilityName)
	if !ok || service == nil {
		return nil, fmt.Errorf("%[3]s: capability %%q not found; is the %[2]s process running and reachable over the bus?", svc%[2]s.CapabilityName)
	}
	return service, nil
}
`, safeIdent(target), spec.Package, name, spec.Interface)
	}
	return b.String()
}

// frameworkSelectionAll 是 `-framework all`：托管全部九个框架服务（原先 -template game 的缺省）。
const frameworkSelectionAll = "all"

// parseFrameworkSelection 解析 `roost project new -framework`：空串是一个都不托管（-template game 的缺省，
// 模块安装时按需补上）；all 是目录里的全部；其余是逗号分隔的服务名，按名字排序、去重，未知的名字报错。
func parseFrameworkSelection(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if raw == frameworkSelectionAll {
		return frameworkServiceNames(), nil
	}
	var names []string
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if name == frameworkSelectionAll {
			return nil, fmt.Errorf("-framework all cannot be combined with other names")
		}
		if spec, ok := frameworkCatalog[name]; !ok || spec.Direct {
			return nil, fmt.Errorf("unknown framework service %q in -framework; known: %s, or all (lobby and relay: roost add lobby / roost add relay)", name, strings.Join(frameworkServiceNames(), ", "))
		}
		names = append(names, name)
	}
	return uniqueSorted(names), nil
}

// declareFrameworkService 把名为 name 的托管框架服务（种类同名）声明进 m，并加进业务服务 business 的 uses。
// 已经托管着的照旧复用；同名的是业务服务时报错（不能把业务代码的进程改成托管进程）。返回这次是否新声明。
// -template game 与模块安装器（需要的托管服务按需补上）共用这一条规则。
func declareFrameworkService(m *Manifest, business, name string) (bool, error) {
	if spec, ok := frameworkCatalog[name]; !ok || spec.Direct {
		return false, fmt.Errorf("unknown framework service %q; known: %s", name, strings.Join(frameworkServiceNames(), ", "))
	}
	service, ok := m.Services[business]
	if !ok {
		return false, fmt.Errorf("service %q is not declared", business)
	}
	added := false
	if existing, taken := m.Services[name]; taken {
		if strings.TrimSpace(existing.Framework) == "" {
			return false, fmt.Errorf("service name %q is taken by a business service, so the %s framework service cannot be hosted under it", name, name)
		}
	} else {
		m.Services[name] = ServiceSpec{Framework: name}
		added = true
	}
	if !contains(service.Uses, name) {
		service.Uses = append(append([]string(nil), service.Uses...), name)
		sort.Strings(service.Uses)
	}
	m.Services[business] = service
	return added, nil
}

// applyGameTemplate turns a fresh manifest into the game template: the
// business service with the Nest runtime (Player and World are Nest entities)
// and, hosted as their own processes and wired to it, the framework services
// in frameworks — none by default (`roost project new … -template game`):
// `roost module add` declares the ones a module uses. game-demo passes all of
// them, because the demo calls every one.
func applyGameTemplate(m *Manifest, gameService string, frameworks []string) error {
	service, ok := m.Services[gameService]
	if !ok {
		return fmt.Errorf("template game: service %q is not declared", gameService)
	}
	for _, name := range frameworks {
		if _, err := declareFrameworkService(m, gameService, name); err != nil {
			return fmt.Errorf("template game: %w", err)
		}
	}
	service = m.Services[gameService]
	// Player and World are Nest entities, so the game process runs the Nest
	// runtime (which brings the dataengine, Mongo and NATS).
	if resolved, err := resolveMods(service.Mods); err == nil && !contains(resolved, "nest") {
		service.Mods = append(service.Mods, "nest")
	}
	m.Services[gameService] = service
	return nil
}

// scaffoldGameTemplate adds what the game template owns beyond the manifest:
// the Player and World entities (their lifecycle_gen.go comes from roost
// generate), the Player's main DAO, the World singleton accessor in the World's own package, and a
// game Service that ensures the World exists before serving.
// Everything it writes is business-owned and written once.
func scaffoldGameTemplate(root string, m Manifest, gameService string) ([]string, error) {
	var created []string
	// Player 缺省带主 DAO（预加载按主 DAO 枚举，往 Player 加状态的模块也要它），
	// 业务不用先 roost add dao Player --entity Player；World 的 DAO 仍按需添加。
	//
	// 分类在这里就定：它是 EntityID 的低两位，下面的 Generate 一登记就改不了（要改得跑 roost id reassign，
	// 旧 ID 下的数据不迁移）。World 被许多玩家争用，放 World 档，先于 Player 取锁；Player 放 Player 档，
	// 伴生实体和其余 Other 档的实体排在它后面。
	for _, step := range []AddOptions{
		{Kind: "entity", Name: "Player", Category: "player"},
		{Kind: "entity", Name: "World", Category: "world"},
		{Kind: "dao", Name: "Player", Entity: "Player"},
	} {
		files, err := Add(root, step)
		if err != nil {
			return created, fmt.Errorf("template game: add %s %s: %w", step.Kind, step.Name, err)
		}
		created = append(created, files...)
	}
	for rel, body := range map[string]string{
		worldSingletonPath: renderWorldSingleton(),
		"internal/service/" + gameService + "/service.go": renderGameTemplateService(m, gameService),
	} {
		formatted, err := format.Source([]byte(body))
		if err != nil {
			return created, fmt.Errorf("template game: format %s: %w\n%s", rel, err, body)
		}
		if err := writeAtomic(filepath.Join(root, filepath.FromSlash(rel)), formatted, 0o644); err != nil {
			return created, err
		}
		created = append(created, rel)
	}
	if err := Generate(root, GenerateOptions{Stdout: io.Discard}); err != nil {
		return created, fmt.Errorf("template game: regenerate: %w", err)
	}
	return created, nil
}

// worldSingletonPath 是 World 单例的访问入口（v1.47.0 起在 World 自己的包里；此前是 game/lifecycle/world_singleton.go）。
const worldSingletonPath = "game/entities/world/singleton.go"

// renderWorldSingleton is the one-World-per-server accessor. The World is an
// ordinary Nest entity whose unique id IS the server's sid, created on the
// first start of that server and loaded on every later one; "singleton" is a
// property of one game server, not of the cluster.
//
// The id has to carry the sid. A constant looks harmless while there is one
// game process, but two processes against one database then address one
// document as two entities, each with its own version counter, and the second
// commit is a `fatal projection version conflict` that takes a process down.
func renderWorldSingleton() string {
	return `package world

import (
	"context"
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
)

// WorldUniqueID is the unique id of a server's one World: its sid. There is
// exactly one World per game server, and a server is one process, so this is
// what keeps two processes sharing a database from writing one document as
// two entities.
func WorldUniqueID(registry *app.Registry) (int64, error) {
	if registry == nil {
		return 0, fmt.Errorf("world: registry is required to know which server's World this is")
	}
	// sid 经 App 的声明读（app.ServiceIdentity）：生成的代码不直接读 viper。
	var identity app.ServiceIdentity
	if err := app.LoadConfig(registry.Config(), &identity); err != nil {
		return 0, fmt.Errorf("world: %w", err)
	}
	if identity.Sid <= 0 {
		return 0, fmt.Errorf("world: sid is %d; a World belongs to a server and needs its id", identity.Sid)
	}
	return int64(identity.Sid), nil
}

// WorldID is WorldUniqueID as the full entity id the Nest senders address.
func WorldID(registry *app.Registry) (int64, error) {
	unique, err := WorldUniqueID(registry)
	if err != nil {
		return 0, err
	}
	id, err := entity.BuildEntityID(unique, EntityKindWorld)
	if err != nil {
		return 0, fmt.Errorf("world: build entity id: %w", err)
	}
	return id, nil
}

// EnsureWorld returns this server's World, creating it on the first start
// and loading it on every later one. The game Service calls it from Init, so
// the World exists before any request is served.
func EnsureWorld(ctx context.Context, registry *app.Registry) (*World, error) {
	lifecycle, err := LifecycleFromRegistry(registry)
	if err != nil {
		return nil, err
	}
	unique, err := WorldUniqueID(registry)
	if err != nil {
		return nil, err
	}
	value, _, err := lifecycle.GetOrCreate(ctx, unique)
	if err != nil {
		return nil, fmt.Errorf("world: ensure singleton: %w", err)
	}
	return value, nil
}
`
}

// renderGameTemplateService is the template's business Service: the plain
// scaffold plus the World it owns.
func renderGameTemplateService(m Manifest, name string) string {
	return fmt.Sprintf(`package %s

import (
	"context"
	"fmt"

	world %q
	"github.com/tjbdwanghaibo/roost-core/framework/app"
)

// Service is the %s server. It owns this process's World.
type Service struct {
	world *world.World
}

func New() *Service                    { return &Service{} }
func (*Service) Name() app.ServiceName { return app.ServiceName(%q) }

// Init runs after every Mod has started, so the Entity runtime is up. The
// World — this process's one singleton Entity — is created or loaded here,
// before any request is served; a game server without its World does not
// start.
func (s *Service) Init(registry *app.Registry) error {
	value, err := world.EnsureWorld(context.Background(), registry)
	if err != nil {
		return fmt.Errorf("%s: %%w", err)
	}
	s.world = value
	return nil
}

// World is this process's World. It is set in Init and never nil afterwards.
func (s *Service) World() *world.World { return s.world }

func (*Service) Serve(ctx context.Context) error { <-ctx.Done(); return nil }
func (*Service) Shutdown(context.Context) error  { return nil }

var _ app.Service = (*Service)(nil)
`, m.servicePackage(name), m.Project.Module+"/game/entities/world", name, name, name)
}

// renderFrameworkServicesGuide documents the hosted framework services of this
// project: what each subcommand is, what it needs, where its collaborators
// live, and how the business service reaches it.
func renderFrameworkServicesGuide(m Manifest) string {
	var b strings.Builder
	b.WriteString("<!-- Code generated by roost-codegen. DO NOT EDIT. -->\n# 托管的框架服务\n\n")
	b.WriteString("本工程把 roost-core service/ 的通用服务作为**独立进程**托管：每个托管服务是一个子命令，进程就是该服务的 Server 加它的 owner Mod。\n")
	b.WriteString("业务 Service 通过 ClientMod 经总线调用它们，与 examples/split 的形状一致。部署产物（compose / k8s / shell）随 roost.yaml 的 services 自动覆盖每个托管服务。\n\n")
	b.WriteString("## 托管服务\n\n| 子命令 | 服务 | 配置文件 | 必填配置 | 协作者文件 |\n| --- | --- | --- | --- | --- |\n")
	for _, name := range sortedServiceNames(m) {
		spec, ok := frameworkCatalog[m.Services[name].Framework]
		if !ok {
			continue
		}
		if spec.Direct {
			// lobby、relay 直接面向客户端：没有总线客户端；relay 没有协作者文件。
			collaborators := "—"
			if spec.hasCollaborators() {
				collaborators = "services/" + name + "/collaborators.go"
			}
			fmt.Fprintf(&b, "| `%s` | %s | configs/service/config.%s.yaml | %s | %s |\n", name, spec.Package, name, directServiceRequiredKeys(spec.Package), collaborators)
			continue
		}
		required := spec.Package + ".key_prefix"
		if spec.Package == "account" {
			required += ", account.session_secret"
		}
		if spec.Package == "mail" {
			required += ", mail.send_ttl"
		}
		fmt.Fprintf(&b, "| `%s` | %s | configs/service/config.%s.yaml | %s | services/%s/collaborators.go |\n", name, spec.Package, name, required, name)
	}
	b.WriteString("\n## 协作者：默认全部拒绝\n\n")
	b.WriteString("owner Mod 需要的协作者——身份校验、玩家 id 分配、名字规则、广播投递、频道策略、系统鉴权、匹配分组——是业务决定，生成器只生成一次、不再改写，\n")
	b.WriteString("默认实现**全部拒绝**（fail-closed）：account 不签发任何会话、chat 不允许任何发布与读取、mail 拒绝广播。这不是缺陷，是\n")
	b.WriteString("\"没有决定的信任\"不应默认存在。`roost project doctor` 的 `collaborators:<服务>` 项在文件里还含生成的 stub（\"is not configured\"）时报失败，\n")
	b.WriteString("`roost project next` 在业务链完成后也会提示。实现方式：改写对应函数，返回你自己的实现；把默认的 errors.New 分支删掉。\n\n")
	b.WriteString("mail 的广播有内置策略：`Broadcast()` 改为返回 `mail.NewLazyBroadcast(mail.LazyBroadcastConfig{})`（全服邮件存一份，owner Mod 给它 `<mail.key_prefix>:bcast:` 下的 Redis 账本），\n")
	b.WriteString("登录端点调用一次 `Mail.PullBroadcasts`（画像：`mail.ServerScope` / `mail.GuildScope` 与角色建立时间 `Role.CreatedAtUnix`），之后 List / Summary 自己补齐。写法见 collaborators.go 里 `Broadcast()` 的注释。\n\n")
	b.WriteString("## 业务 Service 如何调用\n\n")
	for _, name := range sortedServiceNames(m) {
		service := m.Services[name]
		if len(service.Uses) == 0 || m.isFrameworkService(name) {
			continue // directServicesGuide documents lobby's raw capability lookup
		}
		fmt.Fprintf(&b, "`%s` 进程装配了以下 ClientMod，并在 internal/service/%s/framework_clients_gen.go 生成了类型化访问器：\n\n", name, name)
		used := append([]string(nil), service.Uses...)
		sort.Strings(used)
		for _, target := range used {
			spec := frameworkCatalog[m.Services[target].Framework]
			fmt.Fprintf(&b, "- `%s(registry)` → `%s.%s`（%s.CapabilityName）\n", safeIdent(target), spec.Package, spec.Interface, spec.Package)
		}
		// 示例用 mail（用到时），否则用第一个：只托管模块用到的服务时，工程里不一定有 Mail 访问器。
		example := used[0]
		if contains(used, "mail") {
			example = "mail"
		}
		fmt.Fprintf(&b, "\n在 Service.Init 里取一次并保存：\n\n    svc, err := %s.%s(registry)\n\n访问器在 capability 不存在时返回错误：说明对应进程没起、或者总线不通。\n\n", m.servicePackage(name), safeIdent(example))
	}
	b.WriteString(directServicesGuide(m))
	b.WriteString("## 本地运行顺序\n\n")
	b.WriteString("    docker compose -f deploy/dev/docker-compose.yaml up -d\n    go build -o bin/app .\n")
	for _, name := range sortedServiceNames(m) {
		if m.isFrameworkService(name) {
			fmt.Fprintf(&b, "    ./bin/app %s --config configs/service/config.%s.yaml &\n", name, name)
		}
	}
	for _, name := range sortedServiceNames(m) {
		if !m.isFrameworkService(name) && len(m.Services[name].Uses) > 0 {
			fmt.Fprintf(&b, "    ./bin/app %s --config configs/service/config.%s.yaml\n", name, name)
		}
	}
	b.WriteString("\n或者一条命令：`make dev-run`（deploy/dev/run.sh）按上面的顺序启动全部服务并等每个进程的 /readyz，`make dev-stop` 反序停止，`make dev-status` 查看。\n")
	b.WriteString("每个服务在本机配置里有自己的 ops 端口（业务服务从 9100 起，托管服务接在后面，见各 config.<服务>.yaml 的 ops.addr）；生产配置统一 9100，一容器一进程。\n")
	b.WriteString("托管服务的 key_prefix 默认 roost:<工程名>:<服务>：两个部署共用一个 Redis 时必须不同，否则共享状态。\n")
	return b.String()
}
