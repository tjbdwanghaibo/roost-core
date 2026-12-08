package roost

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// gameTemplateManifest 是 -template game -framework all 的清单（game-demo 的形状）：九个托管服务全在。
func gameTemplateManifest(t *testing.T) Manifest {
	t.Helper()
	m := DefaultManifest("planet", "example.com/planet", []string{"game"}, []string{"configdata"}, nil)
	if err := applyGameTemplate(&m, "game", frameworkServiceNames()); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	return m
}

// -framework all hosts every catalogued framework service as its own process
// and wires the business service to all of them.
func TestGameTemplateWithAllFrameworksHostsEveryServiceAndWiresTheGame(t *testing.T) {
	m := gameTemplateManifest(t)
	for _, name := range []string{"account", "activity", "mail", "match", "chat", "global", "platform", "rank", "session"} {
		if m.Services[name].Framework != name {
			t.Errorf("service %s is not hosted: %+v", name, m.Services[name])
		}
	}
	if got := strings.Join(m.Services["game"].Uses, ","); got != "account,activity,chat,global,mail,match,platform,rank,session" {
		t.Fatalf("game uses %q", got)
	}
	if !m.usesFrameworkServices() {
		t.Fatal("the template does not register as using roost-service")
	}
	if err := applyGameTemplate(&m, "nope", nil); err == nil {
		t.Fatal("a template applied to an undeclared service was accepted")
	}
}

// -template game 缺省只生成业务服务：不托管任何框架服务、uses 为空，
// 仍带 nest；-framework 列出的才托管。名字被业务服务占着时报错。
func TestGameTemplateHostsNoFrameworkServiceByDefault(t *testing.T) {
	m := DefaultManifest("planet", "example.com/planet", []string{"game"}, []string{"configdata"}, nil)
	if err := applyGameTemplate(&m, "game", nil); err != nil {
		t.Fatal(err)
	}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if names := sortedServiceNames(m); strings.Join(names, ",") != "game" || len(m.Services["game"].Uses) != 0 || m.usesFrameworkServices() {
		t.Fatalf("default game template: services %v, game uses %v", names, m.Services["game"].Uses)
	}
	if !contains(m.Services["game"].Mods, "nest") {
		t.Fatalf("the game service lost the Nest runtime: %v", m.Services["game"].Mods)
	}
	some := DefaultManifest("planet", "example.com/planet", []string{"game"}, []string{"configdata"}, nil)
	if err := applyGameTemplate(&some, "game", []string{"rank", "chat"}); err != nil {
		t.Fatal(err)
	}
	if names := sortedServiceNames(some); strings.Join(names, ",") != "chat,game,rank" || strings.Join(some.Services["game"].Uses, ",") != "chat,rank" {
		t.Fatalf("-framework chat,rank: services %v, game uses %v", names, some.Services["game"].Uses)
	}
	taken := DefaultManifest("planet", "example.com/planet", []string{"game", "chat"}, []string{"configdata"}, nil)
	if err := applyGameTemplate(&taken, "game", []string{"chat"}); err == nil || !strings.Contains(err.Error(), `service name "chat" is taken by a business service`) {
		t.Fatalf("a framework service over a business service of the same name: %v", err)
	}
	for raw, want := range map[string]string{"": "", "all": strings.Join(frameworkServiceNames(), ","), " rank, chat ,rank": "chat,rank"} {
		got, err := parseFrameworkSelection(raw)
		if err != nil || strings.Join(got, ",") != want {
			t.Fatalf("parseFrameworkSelection(%q) = %v, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"ledger", "all,chat"} {
		if _, err := parseFrameworkSelection(raw); err == nil {
			t.Fatalf("parseFrameworkSelection(%q) accepted", raw)
		}
	}
}

// 整条命令：project new -template game 的 roost.yaml 只有 game；-framework 列出的才进工程，
// 只对 -template game 有效（game-demo 固定全部九个，没有模板时要手写 roost.yaml）。
func TestProjectNewGameTemplateHostsOnlyTheFrameworksAskedFor(t *testing.T) {
	newProject := func(args ...string) (string, error) {
		target := filepath.Join(t.TempDir(), "planet")
		var out strings.Builder
		err := Run(append([]string{"project", "new", "planet", "-module", "example.com/planet", "-out", target, "-skip-deps"}, args...), &out, &out)
		if err != nil {
			return target, fmt.Errorf("%w\n%s", err, out.String())
		}
		return target, nil
	}
	target, err := newProject("-template", "game")
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := LoadManifest(target)
	if err != nil {
		t.Fatal(err)
	}
	if names := sortedServiceNames(manifest); strings.Join(names, ",") != "game" || len(manifest.Services["game"].Uses) != 0 {
		t.Fatalf("-template game declares services %v, game uses %v; want game alone", names, manifest.Services["game"].Uses)
	}
	for _, rel := range []string{"services/chat", "configs/service/config.account.yaml", "internal/service/game/framework_clients_gen.go", "docs/SERVICES.zh-CN.md"} {
		if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("-template game wrote %s (%v)", rel, err)
		}
	}
	target, err = newProject("-template", "game", "-framework", "rank,chat")
	if err != nil {
		t.Fatal(err)
	}
	if manifest, err = LoadManifest(target); err != nil {
		t.Fatal(err)
	}
	if names := sortedServiceNames(manifest); strings.Join(names, ",") != "chat,game,rank" || strings.Join(manifest.Services["game"].Uses, ",") != "chat,rank" {
		t.Fatalf("-framework rank,chat declares %v, game uses %v", names, manifest.Services["game"].Uses)
	}
	for _, rel := range []string{"configs/service/config.rank.yaml", "services/chat/collaborators.go"} {
		if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("-framework rank,chat did not write %s: %v", rel, err)
		}
	}
	for _, args := range [][]string{
		{"-template", "game", "-framework", "ledger"},
		{"-template", "game-demo", "-framework", "chat"},
		{"-framework", "chat"},
	} {
		if target, err := newProject(args...); err == nil {
			t.Fatalf("project new %v accepted", args)
		} else if _, statErr := os.Stat(target); !os.IsNotExist(statErr) {
			t.Fatalf("project new %v failed but left %s behind", args, target)
		}
	}
}

// 一套 account 服务多个游戏、登录必须落到一个游戏：传统区服工程就是 account.games 里的一个游戏。
// 新工程托管 account 时，开发配置与生产示例都写好一个以工程名命名的游戏（token_ttl 2h），只有一个游戏就是缺省游戏，
// 客户端登录不用带 game；配置按 account Mod 的声明检查通过（Mod 的 Init 要求至少一个游戏）。
func TestNewProjectAccountConfigListsTheProjectGame(t *testing.T) {
	target := filepath.Join(t.TempDir(), "planet")
	var out strings.Builder
	if err := Run([]string{"project", "new", "planet", "-module", "example.com/planet", "-out", target, "-skip-deps", "-template", "game", "-framework", "account"}, &out, &out); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	for _, rel := range []string{"configs/service/config.account.yaml", "configs/service/config.account.prod.example.yaml"} {
		body := readProjectFile(t, target, rel)
		for _, dep := range []string{"etcd", "redis", "nats"} {
			if !strings.Contains(body, "\n"+dep+":\n") {
				t.Errorf("%s missing %s configuration", rel, dep)
			}
		}
		if !strings.Contains(body, "\n  games:\n    planet:\n      token_ttl: 2h\n") {
			t.Fatalf("%s does not list the project's game under account.games:\n%s", rel, body)
		}
	}
	out.Reset()
	if err := Run([]string{"config", "check", "--root", target, "--service", "account", "--keys-only"}, &out, &out); err != nil {
		t.Fatalf("config check --service account: %v\n%s", err, out.String())
	}
}

// framework and uses are validated against the catalog and against each other.
func TestFrameworkServiceManifestValidation(t *testing.T) {
	base := func() Manifest {
		return DefaultManifest("planet", "example.com/planet", []string{"game"}, []string{"configdata"}, nil)
	}
	unknown := base()
	unknown.Services["ledger"] = ServiceSpec{Framework: "ledger"}
	if err := unknown.Validate(); err == nil || !strings.Contains(err.Error(), "unknown framework service") {
		t.Fatalf("unknown framework accepted: %v", err)
	}
	dangling := base()
	dangling.Services["game"] = ServiceSpec{Mods: []string{"configdata"}, Uses: []string{"mail"}}
	if err := dangling.Validate(); err == nil || !strings.Contains(err.Error(), "not a framework service") {
		t.Fatalf("uses of an undeclared framework service accepted: %v", err)
	}
	hostedUses := base()
	hostedUses.Services["mail"] = ServiceSpec{Framework: "mail", Uses: []string{"chat"}}
	hostedUses.Services["chat"] = ServiceSpec{Framework: "chat"}
	if err := hostedUses.Validate(); err == nil || !strings.Contains(err.Error(), "cannot also declare uses") {
		t.Fatalf("a hosted service with uses accepted: %v", err)
	}
}

// What the generator emits for a hosted service and for a service that calls
// it: the Server as the process, the owner Mod from the collaborators file,
// Redis and NATS assembled (also etcd on the account owner), the ClientMod and typed accessor on the caller,
// roost-service in go.mod and retained by frameworkdeps, and the service's
// configuration keys in its config file.
func TestGameTemplateRendersHostingAndClientWiring(t *testing.T) {
	m := gameTemplateManifest(t)
	plan, err := renderProject(m)
	if err != nil {
		t.Fatal(err)
	}
	bootstrap := string(plan["internal/bootstrap/generated.go"].Body)
	for _, want := range []string{
		`a.RegisterServer(app.ServiceName(domainmail.ServiceType), svcmail.NewServer()`,
		`svcmail.NewMod(serviceMail.Broadcast(), serviceMail.Metrics())`,
		`svcaccount.NewMod(serviceAccount.Verifier(), serviceAccount.Allocator(), serviceAccount.NameRules(), serviceAccount.Metrics())`,
		`svcchat.NewMod(serviceChat.Policy(), serviceChat.Bodies(), serviceChat.System(), serviceChat.Rules(), serviceChat.Metrics())`,
		`svcmatch.NewMod(serviceMatch.Metrics())`,
		`kitredis.NewRedisMod()`, `kitnats.NewNatsMod(nil)`,
		`a.RegisterServer(app.ServiceName("game"), serviceGame.New()`,
		`svcaccount.NewClientMod()`, `svcmail.NewClientMod()`, `svcmatch.NewClientMod()`, `svcchat.NewClientMod()`,
	} {
		if !strings.Contains(bootstrap, want) {
			t.Errorf("bootstrap missing %q:\n%s", want, bootstrap)
		}
	}
	// Check the *account* registration, not an etcd Mod incidentally rendered on another service.
	_, rest, ok := strings.Cut(bootstrap, "a.RegisterServer(app.ServiceName(domainaccount.ServiceType),")
	owner, _, _ := strings.Cut(rest, "a.RegisterServer(")
	if !ok {
		t.Fatal("missing account service registration")
	}
	for _, want := range []string{"svcaccount.NewMod(", "kitetcd.NewEtcdMod()", "kitredis.NewRedisMod()", "kitnats.NewNatsMod(nil)"} {
		if !strings.Contains(owner, want) {
			t.Errorf("account registration missing %s:\n%s", want, owner)
		}
	}
	// A named volume alone does not preserve the directory: etcd has to actually use it.
	etcd := composeServiceBlock(string(plan["deploy/dev/docker-compose.yaml"].Body), "etcd")
	if !strings.Contains(etcd, `"--data-dir=/etcd-data"`) || !strings.Contains(etcd, `"etcd-data:/etcd-data"`) {
		t.Errorf("etcd data dir and volume mount differ:\n%s", etcd)
	}
	for _, path := range []string{
		"services/mail/collaborators.go", "services/account/collaborators.go",
		"services/match/collaborators.go", "services/chat/collaborators.go",
	} {
		file, ok := plan[path]
		if !ok || file.Owned {
			t.Errorf("%s must exist and be business-owned (owned=%v present=%v)", path, file.Owned, ok)
		}
	}
	if _, ok := plan["services/mail/service.go"]; ok {
		t.Error("a hosted service must not get a business service.go")
	}
	clients, ok := plan["internal/service/game/framework_clients_gen.go"]
	if !ok || !clients.Owned {
		t.Fatalf("typed accessors missing or not generator-owned: present=%v", ok)
	}
	for _, want := range []string{"func Mail(r *app.Registry) (svcmail.Mail, error)", "func Account(r *app.Registry) (svcaccount.Accounts, error)", "svcchat.Messaging", "svcmatch.Matchmaker"} {
		if !strings.Contains(string(clients.Body), want) {
			t.Errorf("accessors missing %q", want)
		}
	}
	if gomod := string(plan["go.mod"].Body); strings.Contains(gomod, "roost-service") {
		t.Errorf("go.mod must not require the folded-in roost-service module:\n%s", gomod)
	}
	if deps := string(plan["internal/frameworkdeps/generated.go"].Body); !strings.Contains(deps, "roost-core/infra/observe/servicemetrics") {
		t.Errorf("frameworkdeps does not retain service metrics:\n%s", deps)
	}
	mailConfig := string(plan["configs/service/config.mail.yaml"].Body)
	for _, want := range []string{"mail:\n", "  key_prefix: roost:planet:mail\n", "send_ttl: 720h", "redis:\n", "nats:\n"} {
		if !strings.Contains(mailConfig, want) {
			t.Errorf("mail config missing %q:\n%s", want, mailConfig)
		}
	}
	if accountConfig := string(plan["configs/service/config.account.prod.example.yaml"].Body); !strings.Contains(accountConfig, "session_secret: CHANGE_ME") {
		t.Errorf("account production example does not demand a secret:\n%s", accountConfig)
	}
	if gameConfig := string(plan["configs/service/config.game.yaml"].Body); !strings.Contains(gameConfig, "nats:\n") {
		t.Errorf("a service that calls framework services needs the bus, so nats config:\n%s", gameConfig)
	}
}

// A project that neither hosts nor calls a framework service carries no
// roost-service dependency at all.
func TestAProjectWithoutFrameworkServicesDoesNotDependOnRoostService(t *testing.T) {
	m := DefaultManifest("planet", "example.com/planet", []string{"game"}, []string{"configdata"}, nil)
	plan, err := renderProject(m)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"go.mod", "internal/frameworkdeps/generated.go", "internal/bootstrap/generated.go"} {
		if strings.Contains(string(plan[path].Body), "roost-service") {
			t.Errorf("%s mentions roost-service without any framework service", path)
		}
	}
}

// The game template scaffolds Player and World with their lifecycles, the
// World singleton accessor, and a game Service that ensures the World in
// Init — and the two lifecycle files must coexist in one package, which they
// did not while both declared FromRegistry.
func TestGameTemplateScaffoldsWorldAndPlayer(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "planet")
	result, root, err := NewProject(NewOptions{Name: "planet", Module: "example.com/planet", Out: target,
		Mods: []string{"configdata"}, Template: "game"})
	if err != nil {
		t.Fatalf("new project: %v (created %v)", err, result.Created)
	}
	// game/managers/managers.go 只在服务装了 manager Mod 时生成（缺省 Mod 列表带它）；这里只给了 configdata，
	// 登记点的位置由 TestGameServiceManagersLiveInGameManagers 验证。
	for _, rel := range []string{
		"game/entities/player/entity.go", "game/entities/world/entity.go",
		"game/entities/player/lifecycle_gen.go", "game/entities/world/lifecycle_gen.go", "game/entities/world/singleton.go",
		"internal/service/game/service.go",
	} {
		if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(rel))); err != nil {
			t.Errorf("%s missing: %v", rel, err)
		}
	}
	// v1.47.0：lifecycle 由 roost generate 生成到各实体包，不再有 game/lifecycle。
	if _, err := os.Stat(filepath.Join(root, "game", "lifecycle")); !os.IsNotExist(err) {
		t.Errorf("game/lifecycle still exists: %v", err)
	}
	// Player 缺省带主 DAO（db/def/player.go 的 PlayerDao，接在 Player 上），预加载与往 Player 加状态不用先 add dao。
	definition, err := os.ReadFile(filepath.Join(root, "db", "def", "player.go"))
	if err != nil || !strings.Contains(string(definition), "type PlayerDao struct") {
		t.Errorf("the template has no Player DAO (db/def/player.go): %v\n%s", err, definition)
	}
	if source, err := locateDaoStruct(root, "PlayerDao"); err != nil || source == nil {
		t.Errorf("locate PlayerDao = %v, %v", source, err)
	}
	playerEntity, _ := os.ReadFile(filepath.Join(root, "game", "entities", "player", "entity.go"))
	if !strings.Contains(string(playerEntity), "PlayerDao") {
		t.Errorf("the Player entity does not hold its DAO:\n%s", playerEntity)
	}
	// 分类是 EntityID 的一部分，登记后改不了，所以模板一开始就按用途定：Player 在 Player 档，World 在 World 档
	// （World 先于 Player 取锁）。登记的是 ID 的低两位：Player(4) 是 0，World(2) 是 2。
	worldEntity, _ := os.ReadFile(filepath.Join(root, "game", "entities", "world", "entity.go"))
	for name, expected := range map[string]struct {
		source []byte
		marker string
		bits   int64
	}{
		"Player": {playerEntity, "category=entity.EntityCategoryPlayer", 0},
		"World":  {worldEntity, "category=entity.EntityCategoryWorld", 2},
	} {
		if !strings.Contains(string(expected.source), expected.marker+"\n") {
			t.Errorf("the template %s is not declared with %s:\n%s", name, expected.marker, expected.source)
		}
		if _, bits, remote, ok := entityIdentity(t, root, name); !ok || bits != expected.bits || remote {
			t.Errorf("the template records %s with category bits %d, remote %v (recorded %v); want bits %d without the Remote bit", name, bits, remote, ok, expected.bits)
		}
	}
	// 旧的步骤（先 -template game、再 add dao Player --entity Player）照旧能跑：DAO 已接在 Player 上时什么都不改。
	var warnings bytes.Buffer
	if files, err := Add(root, AddOptions{Kind: "dao", Name: "Player", Entity: "Player", Warnings: &warnings}); err != nil || len(files) != 0 {
		t.Errorf("add dao Player --entity Player on the template = %v, %v; want nothing to do", files, err)
	}
	if !strings.Contains(warnings.String(), "already") {
		t.Errorf("add dao Player again did not say it had nothing to do: %q", warnings.String())
	}
	if after, _ := os.ReadFile(filepath.Join(root, "game", "entities", "player", "entity.go")); !bytes.Equal(after, playerEntity) {
		t.Errorf("add dao Player again changed the entity:\n%s", after)
	}
	// 同名 DAO 文件已在、却没接在这个实体上时仍然报错，不静默跳过。
	if _, err := Add(root, AddOptions{Kind: "dao", Name: "Player", Entity: "World", Warnings: io.Discard}); err == nil {
		t.Error("add dao Player --entity World succeeded although db/def/player.go belongs to Player")
	}
	service, _ := os.ReadFile(filepath.Join(root, "internal", "service", "game", "service.go"))
	if !strings.Contains(string(service), "world.EnsureWorld(") {
		t.Errorf("the template game Service does not ensure its World:\n%s", service)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if resolved, _ := resolveMods(m.Services["game"].Mods); !contains(resolved, "nest") {
		t.Errorf("template game service lacks the nest runtime: %v", m.Services["game"].Mods)
	}
	// 每个实体包有自己的 lifecycle：world 包里生成的 lifecycle 与手写的单例不能重名。
	for dir, wants := range map[string][]string{
		"player": {"NewLifecycle", "LifecycleFromRegistry"},
		"world":  {"NewLifecycle", "LifecycleFromRegistry", "EnsureWorld"},
	} {
		fset := token.NewFileSet()
		pkgs, err := parser.ParseDir(fset, filepath.Join(root, "game", "entities", dir), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]string{}
		for _, pkg := range pkgs {
			for file, f := range pkg.Files {
				for _, decl := range f.Decls {
					fn, ok := decl.(*ast.FuncDecl)
					if !ok || fn.Recv != nil {
						continue
					}
					if prev, dup := seen[fn.Name.Name]; dup {
						t.Errorf("%s is declared in both %s and %s", fn.Name.Name, prev, file)
					}
					seen[fn.Name.Name] = file
				}
			}
		}
		for _, want := range wants {
			if _, ok := seen[want]; !ok {
				t.Errorf("game/entities/%s lacks %s", dir, want)
			}
		}
	}
}

// doctor reports each hosted service whose collaborators are still the
// generated fail-closed stubs, and clears the item once they are replaced.
func TestDoctorReportsUnimplementedCollaborators(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "planet")
	_, root, err := NewProject(NewOptions{Name: "planet", Module: "example.com/planet", Out: target, Mods: []string{"configdata"}, Template: "game", Frameworks: frameworkServiceNames()})
	if err != nil {
		t.Fatal(err)
	}
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	failing := map[string]bool{}
	for _, item := range checkFrameworkCollaborators(root, m) {
		if item.Status == StatusFail {
			failing[item.Name] = true
		}
	}
	for _, name := range []string{"collaborators:account", "collaborators:chat"} {
		if !failing[name] {
			t.Errorf("%s is not reported although its stubs are untouched", name)
		}
	}
	// mail's only stub is Broadcast() returning nil, which is a legitimate
	// configuration (broadcasts refused), so mail carries no marker.
	if failing["collaborators:mail"] {
		t.Error("mail is reported although a nil Broadcast is a valid, fail-closed choice")
	}
	path := filepath.Join(root, "services", "chat", "collaborators.go")
	raw, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), "is not configured", "is refused by project policy")), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, item := range checkFrameworkCollaborators(root, m) {
		if item.Name == "collaborators:chat" && item.Status != StatusOK {
			t.Errorf("chat still reported after its stubs were replaced: %s", item.Detail)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "docs", "SERVICES.zh-CN.md")); err != nil {
		t.Errorf("template project lacks docs/SERVICES.zh-CN.md: %v", err)
	}
	plain := DefaultManifest("planet", "example.com/planet", []string{"game"}, []string{"configdata"}, nil)
	plan, err := renderProject(plain)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := plan["docs/SERVICES.zh-CN.md"]; ok {
		t.Error("a project without framework services gets a SERVICES guide")
	}
}

// 生成的客户端按亲和键路由的框架服务两侧都需要 etcd 发现（ClientMod 没有它拒绝启动，owner 要注册 sid 才能被找到）：
// catalog 的 Affinity 标记决定是否加 etcd Mod，必须与生成的 transport 一致——有方法按键路由时才声明 AffinityMethods。
func TestFrameworkCatalogAffinityMatchesTheGeneratedClients(t *testing.T) {
	repo := filepath.Join("..", "..", "..")
	for name, spec := range frameworkCatalog {
		if spec.Direct {
			continue // lobby、relay 不在总线上，没有生成的 transport
		}
		var transports []string
		for _, dir := range []string{filepath.Join(repo, "wiring", spec.ImportPath()), filepath.Join(repo, "service", spec.Package)} {
			matches, _ := filepath.Glob(filepath.Join(dir, "*_rpc_gen.go"))
			transports = append(transports, matches...)
		}
		if len(transports) == 0 {
			t.Fatalf("%s: no generated transport found", name)
		}
		declares := false
		for _, path := range transports {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			declares = declares || strings.Contains(string(raw), "\nconst AffinityMethods = ")
		}
		if declares != spec.Affinity {
			t.Errorf("%s: catalog Affinity=%v but the generated client declares AffinityMethods=%v", name, spec.Affinity, declares)
		}
	}

	m := DefaultManifest("planet", "example.com/planet", []string{"game"}, []string{"configdata", "nest"}, nil)
	m.Services["match"] = ServiceSpec{Framework: "match"}
	m.Services["mail"] = ServiceSpec{Framework: "mail"}
	game := m.Services["game"]
	game.Uses = []string{"mail"}
	m.Services["game"] = game
	if contains(effectiveServiceMods(m, "game"), "etcd") || contains(effectiveServiceMods(m, "mail"), "etcd") {
		t.Fatal("mail routes nothing by key; neither its owner nor its caller needs etcd")
	}
	game.Uses = []string{"mail", "match"}
	m.Services["game"] = game
	if !contains(effectiveServiceMods(m, "game"), "etcd") {
		t.Fatalf("game calls match (affinity) but gets no etcd Mod: %v", effectiveServiceMods(m, "game"))
	}
	if !contains(effectiveServiceMods(m, "match"), "etcd") {
		t.Fatalf("the match owner does not register in etcd: %v", effectiveServiceMods(m, "match"))
	}
}

// A hosted framework service sometimes has an OPTIONAL collaborator that is
// not a NewMod parameter — platform's pending-order index is the first
// (kit `Mod.WithPendingOrders`). The generated wiring has to call it, or the
// project's collaborators file can define it and nothing will ever read it.
//
// The second promise here is the configuration block: platform's Mod refuses
// at Init when `session_secret` or `payment_secret` is empty, so a generated
// starter config that omits them produces a process that cannot start. The
// account block already emits `session_secret: CHANGE_ME` for exactly this
// reason.

func TestHostedServiceChainsItsOptionalCollaborators(t *testing.T) {
	generated := renderBootstrap(gameTemplateManifest(t))
	const want = "svcplatform.NewMod(servicePlatform.Verify(), servicePlatform.Players(), servicePlatform.Deliver(), servicePlatform.Metrics()).WithPendingOrders(servicePlatform.Pending())"
	if !strings.Contains(generated, want) {
		t.Errorf("the platform Mod is wired without its pending-order index:\n%s", generated)
	}
}

func TestPlatformConfigCarriesTheSecretsItsModRequires(t *testing.T) {
	block := frameworkConfigSection("platform", "demo")
	for _, key := range []string{"session_secret:", "payment_secret:"} {
		if !strings.Contains(block, key) {
			t.Errorf("platform config block omits %s, so the process refuses to start:\n%s", key, block)
		}
	}
}

// The default collaborators file has to define everything the wiring names,
// including the optional ones, or the project does not compile.
func TestDefaultCollaboratorsDefineEveryWiredName(t *testing.T) {
	body := renderFrameworkCollaborators(gameTemplateManifest(t), "platform")
	for _, fn := range []string{"func Verify()", "func Players()", "func Deliver()", "func Pending()", "func Metrics()"} {
		if !strings.Contains(body, fn) {
			t.Errorf("collaborators file is missing %s:\n%s", fn, body)
		}
	}
}

// A kit service whose Go package is not at the top of service/ — activity
// lives at service/global/activity — must still be hostable. The catalog's
// Package is both an identifier (svcactivity) and an import suffix, and those
// are not the same string here; a catalog that conflates them generates
// `svcglobal/activity`, which is not an identifier.
func TestAServiceNestedUnderAnotherIsHostable(t *testing.T) {
	m := gameTemplateManifest(t)
	for _, name := range []string{"global", "activity"} {
		if m.Services[name].Framework != name {
			t.Fatalf("the game template does not host %s: %+v", name, m.Services[name])
		}
	}
	generated := renderBootstrap(m)
	for _, want := range []string{
		`svcactivity "github.com/tjbdwanghaibo/roost-core/wiring/activity"`,
		"svcactivity.NewMod(serviceActivity.Metrics())",
		"svcglobal.NewMod(serviceGlobal.Metrics())",
	} {
		if !strings.Contains(generated, want) {
			t.Errorf("bootstrap is missing %q:\n%s", want, generated)
		}
	}
}

// The activity Mod refuses an unset reservation_ttl at Init (it must exceed
// the caller's retry horizon, which the service cannot pick), as well as an
// unset groups_file (nothing to check a window's expected set against), so a
// starter config that omits either is a process that cannot start.
func TestActivityConfigCarriesTheTTLItsModRequires(t *testing.T) {
	block := frameworkConfigSection("activity", "demo")
	for _, want := range []string{"reservation_ttl:", "groups_file: " + activityGroupsFile + "\n"} {
		if !strings.Contains(block, want) {
			t.Errorf("activity config block omits %q:\n%s", want, block)
		}
	}
}

// 每个托管服务的 collaborators 文件里，每一个 import 都被正文里的选择表达式引用（注释里出现的 `match.Grouping` 不算）：
// 无条件 import 服务包会让生成文件 "imported and not used"、整个工程编译不过。
func TestFrameworkCollaboratorsImportOnlyWhatTheyUse(t *testing.T) {
	for framework, spec := range frameworkCatalog {
		if !spec.hasCollaborators() {
			continue // relay 没有协作者文件
		}
		m := DefaultManifest("planet", "example.com/planet", []string{framework}, nil, nil)
		m.Services[framework] = ServiceSpec{Framework: framework}
		src := renderFrameworkCollaborators(m, framework)
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, framework+"/collaborators.go", src, 0)
		if err != nil {
			t.Fatalf("%s collaborators do not parse: %v\n%s", framework, err, src)
		}
		used := map[string]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if ident, ok := sel.X.(*ast.Ident); ok {
					used[ident.Name] = true
				}
			}
			return true
		})
		for _, imp := range file.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			name := path.Base(importPath)
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if !used[name] {
				t.Errorf("%s collaborators import %q but never use it:\n%s", framework, importPath, src)
			}
		}
	}
}

// 默认服务指标上报：生成工程的每个托管服务默认把 servicemetrics 事件写进进程的
// metrics 注册表（ops /metrics 导出），而不是 Metrics() 返回 nil 导致事件无处落地。承诺：
//   - 生成器写的 collaborators.go 与 game-demo 自带的 collaborators.go，Metrics() 都返回
//     servicemetrics.NewMetricsReporter("<服务名>")；
//   - 注释说明怎么关：返回 nil，或配置 service_metrics.enabled: false。

var metricsCollaborator = regexp.MustCompile(`func Metrics\(\) servicemetrics\.Reporter\s+\{\s*return ([^\n}]*)\}`)

func TestGeneratedServicesReportIntoTheMetricsRegistryByDefault(t *testing.T) {
	t.Parallel()
	root := newGameDemo(t)
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, name := range sortedServiceNames(m) {
		if !m.isFrameworkService(name) {
			continue
		}
		rel := m.serviceDir(name) + "/collaborators.go"
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		match := metricsCollaborator.FindStringSubmatch(string(raw))
		if match == nil {
			t.Fatalf("%s has no Metrics() collaborator", rel)
		}
		want := `servicemetrics.NewMetricsReporter("` + name + `")`
		if got := strings.TrimSpace(match[1]); got != want {
			t.Fatalf("%s: Metrics() returns %s, want %s: a nil reporter leaves the service's events with nowhere to go", rel, got, want)
		}
		if !strings.Contains(string(raw), "service_metrics.enabled") {
			t.Fatalf("%s does not say how to turn the default reporter off", rel)
		}
		checked++
	}
	if checked == 0 {
		t.Fatal("game-demo hosts no framework service")
	}
	// A project the generator writes from scratch (not the demo's own files).
	plain := Manifest{Project: ProjectSpec{Name: "plain"}, Services: map[string]ServiceSpec{"rank": {Framework: "rank"}}}
	match := metricsCollaborator.FindStringSubmatch(renderFrameworkCollaborators(plain, "rank"))
	if match == nil || strings.TrimSpace(match[1]) != `servicemetrics.NewMetricsReporter("rank")` {
		t.Fatalf("the generated rank collaborators return %v, want the default reporter", match)
	}
}

// serviceSourceDir 是服务手写代码的目录：v1.47.0 起托管框架服务在 services/<name>/，业务服务仍在 internal/service/<name>/。
func serviceSourceDir(t *testing.T, root, service string) string {
	t.Helper()
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(root, filepath.FromSlash(m.serviceDir(service)))
}

// servicePackages 读出服务目录（serviceSourceDir）下每个非测试 .go 文件的 package 子句。
func servicePackages(t *testing.T, root, service string) map[string]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(serviceSourceDir(t, root, service), "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.PackageClauseOnly)
		if err != nil {
			t.Fatal(err)
		}
		out[filepath.Base(path)] = file.Name.Name
	}
	if len(out) == 0 {
		t.Fatalf("service %s has no Go files", service)
	}
	return out
}

// 服务包名约定：新工程的服务包名按 Go 惯例小写；已有工程按目录里现有的包名生成，
// 不改写业务文件（service.go、managers.go、collaborators.go 归业务），也不能让生成器持有的文件
// （framework_clients_gen.go）换成另一个包名——同一目录两个包名，project sync 之后编译失败。
func TestServicePackageNamesAreLowercaseAndFollowAnExistingProject(t *testing.T) {
	t.Parallel()
	target := filepath.Join(t.TempDir(), "planet")
	if _, _, err := NewProject(NewOptions{Name: "planet", Module: "example.com/planet", Out: target,
		Mods: []string{"configdata"}, Template: "game", Frameworks: []string{"account", "mail"}}); err != nil {
		t.Fatal(err)
	}
	for service, want := range map[string]string{"game": "game", "account": "account", "mail": "mail"} {
		for file, got := range servicePackages(t, target, service) {
			if got != want {
				t.Errorf("new project: internal/service/%s/%s is package %s, want %s", service, file, got, want)
			}
		}
	}

	// 模拟本次改动之前生成的工程：目录里全是大写包名。
	upper := map[string]string{"game": "Game", "account": "Account"}
	business := map[string][]byte{}
	for service, pkg := range upper {
		paths, _ := filepath.Glob(filepath.Join(serviceSourceDir(t, target, service), "*.go"))
		for _, path := range paths {
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			raw = []byte(strings.Replace(string(raw), "package "+service+"\n", "package "+pkg+"\n", 1))
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			if !strings.HasPrefix(string(raw), generatedHeader) {
				business[path] = raw
			}
		}
	}
	// 生成器持有的文件丢了也要按目录现有包名重建。
	if err := os.Remove(filepath.Join(target, "internal", "service", "game", "framework_clients_gen.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := SyncProject(target); err != nil {
		t.Fatalf("sync an existing upper-case project: %v", err)
	}
	for service, want := range upper {
		for file, got := range servicePackages(t, target, service) {
			if got != want {
				t.Errorf("existing project after sync: internal/service/%s/%s is package %s, want the directory's %s", service, file, got, want)
			}
		}
	}
	for path, before := range business {
		after, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(after) != string(before) {
			t.Errorf("sync rewrote business file %s", path)
		}
	}
}

// 生成的 mail Broadcast 骨架必须按 service/mail 的契约说明广播的受众：AudienceBroadcast 的范围是一个服 / 公会 /
// 全体（含离线玩家与之后才登录的玩家），投递策略由部署选择（mail.Deliverer）。注释写成“投给每个在线玩家”会把业务
// 引向漏发离线玩家的实现。
func TestMailBroadcastSkeletonDescribesTheWholeAudience(t *testing.T) {
	plan, err := renderProject(gameTemplateManifest(t))
	if err != nil {
		t.Fatal(err)
	}
	file, ok := plan["services/mail/collaborators.go"]
	if !ok {
		t.Fatal("services/mail/collaborators.go missing")
	}
	body := string(file.Body)
	if strings.Contains(body, "online player") {
		t.Errorf("mail Broadcast skeleton describes the broadcast audience as online players only:\n%s", body)
	}
	// 全服邮件：骨架缺省仍为 nil，注释给出内置“存一份 + 拉取合并”的一行接法与登录钩子。
	if !strings.Contains(body, "func Broadcast() mail.Deliverer { return nil }") {
		t.Errorf("mail Broadcast skeleton no longer defaults to nil (refuse broadcasts):\n%s", body)
	}
	for _, want := range []string{"offline", "mail.Deliverer", "mail.NewLazyBroadcast(mail.LazyBroadcastConfig{})", "PullBroadcasts", "RegisteredAtUnix"} {
		if !strings.Contains(body, want) {
			t.Errorf("mail Broadcast skeleton does not mention %q:\n%s", want, body)
		}
	}
}

// 独立 Gate：Game Ingress 自己登记发现候选时（GameIngress.RegisterDiscovery），承载玩家 TCP 的服务的 etcd Mod
// 不能再自动登记——一个 Discovery 只有一个登记拥有者，两者都登记的进程在启动时以
// "etcd Discovery: service is already registered" 退出。生成的 bootstrap 经
// playerDiscovery 选 etcd Mod；只包住承载玩家 TCP 的那个服务，没有玩家 TCP 的工程不生成这个函数。
func TestBootstrapLetsGameIngressOwnTheDiscoveryRegistration(t *testing.T) {
	m := gameTemplateManifest(t)
	plain := renderBootstrap(m)
	if strings.Contains(plain, "playerDiscovery") {
		t.Fatalf("a project without player TCP renders playerDiscovery:\n%s", plain)
	}
	m.Access = map[string]AccessSpec{"player": {Service: "game", Transports: []string{"tcp"}}}
	if err := m.Validate(); err != nil {
		t.Fatal(err)
	}
	if !contains(effectiveServiceMods(m, "game"), "etcd") {
		t.Fatalf("the game service of the game template has no etcd Mod: %v", effectiveServiceMods(m, "game"))
	}
	generated := renderBootstrap(m)
	for _, want := range []string{
		"func playerDiscovery(options Options, local app.Mod) app.Mod {",
		"if options.GameIngress == nil || !options.GameIngress.RegisterDiscovery { return local }",
		"return kitetcd.NewEtcdMod(kitetcd.WithoutServiceRegistration())",
	} {
		if !strings.Contains(generated, want) {
			t.Fatalf("generated bootstrap misses %q:\n%s", want, generated)
		}
	}
	if got := strings.Count(generated, "playerDiscovery(options, kitetcd.NewEtcdMod())"); got != 1 {
		t.Fatalf("playerDiscovery wraps %d etcd Mods, want only the one of the service that owns player TCP:\n%s", got, generated)
	}
	game := generated[strings.Index(generated, `a.RegisterServer(app.ServiceName("game")`):]
	game = game[:strings.Index(game, ")\n")+1]
	if !strings.Contains(game, "playerDiscovery(options, kitetcd.NewEtcdMod())") || !strings.Contains(game, "playerTransport(options, accessplayertcp.NewMod()") {
		t.Fatalf("the game service does not choose both its transport and its discovery by the options:\n%s", game)
	}
}
