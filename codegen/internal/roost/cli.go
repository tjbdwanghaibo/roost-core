package roost

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
)

var buildVersion string

// Run is RunContext without cancellation; the command-line entry is Main.
func Run(args []string, stdout, stderr io.Writer) error {
	return RunContext(context.Background(), args, stdout, stderr)
}

// RunContext runs one roost command. The staged commands (project new / sync /
// upgrade / deps, generate) and doctor stop at their next cancellation check
// when ctx ends, roll back and remove their staging trees; see Main.
func RunContext(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printHelpOverview(stdout)
		return nil
	}
	if args[0] == "help" {
		return runHelp(args[1:], stdout)
	}
	if isHelpToken(args[0]) {
		printHelpOverview(stdout)
		return nil
	}
	if len(args) >= 2 && isHelpToken(args[len(args)-1]) {
		return runContextHelp(args[:len(args)-1], stdout)
	}
	switch args[0] {
	case "project":
		return runProject(ctx, args[1:], stdout, stderr)
	case "generate":
		return runGenerate(ctx, args[1:], stdout, stderr)
	case "add":
		return runAdd(args[1:], stdout, stderr)
	case "module":
		return runModule(ctx, args[1:], stdout, stderr)
	case "config":
		return runConfig(args[1:], stdout, stderr)
	case "id":
		return runID(args[1:], stdout, stderr)
	case "version":
		return runVersion(args[1:], stdout)
	case "env":
		return runEnvironment(args[1:], stdout)
	case "format":
		if len(args) != 2 || args[1] != "check" {
			return errors.New("usage: roost format check")
		}
		root, err := projectRoot(".")
		if err != nil {
			return err
		}
		if err := CheckFormat(root); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Go files are formatted")
		return nil
	case "framework":
		return runFramework(ctx, args[1:], stdout, stderr)
	case "client":
		return runClient(args[1:], stdout, stderr)
	case "help-make":
		printMakeHelp(stdout)
		return nil
	default:
		return fmt.Errorf("unknown command %q; run roost help", args[0])
	}
}

func runFramework(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 && args[0] == "verify-dao-sync" {
		return runVerifyDAOSync(ctx, args[1:], stdout, stderr)
	}
	if len(args) == 0 || args[0] != "verify" {
		return errors.New("usage: roost framework verify [--manifest path] [--expected-release version] [--lock path] [--github-output path]")
	}
	fs := flag.NewFlagSet("framework verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	manifest := fs.String("manifest", "ci/framework-release.yaml", "framework release manifest")
	expected := fs.String("expected-release", "", "required release version, normally the tag being published")
	lock := fs.String("lock", "framework-lock.json", "output lock file; empty disables it")
	githubOutput := fs.String("github-output", "", "optional GitHub Actions output file")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	return VerifyFrameworkRelease(*manifest, *expected, *lock, *githubOutput, stdout)
}

func runProject(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: roost project <new|sync|diff|doctor|next|upgrade|deps>")
	}
	switch args[0] {
	case "new":
		if len(args) < 2 || strings.HasPrefix(args[1], "-") {
			return errors.New("usage: roost project new <name> -module <go-module> [flags]")
		}
		fs := flag.NewFlagSet("project new", flag.ContinueOnError)
		fs.SetOutput(stderr)
		module := fs.String("module", "", "target Go module")
		out := fs.String("out", "", "target directory")
		services := fs.String("services", "game", "comma-separated services")
		mods := fs.String("mods", "", "comma-separated service wiring mods")
		features := fs.String("features", "", "comma-separated features")
		// Same reason as `project upgrade --skip-deps`: during a boundary
		// migration the generated imports are correct before any release
		// carries them, so file generation and dependency resolution have to
		// be separable.
		newSkipDeps := fs.Bool("skip-deps", false, "write the project but do not resolve framework dependencies")
		core := fs.String("roost-core-version", "", "roost-core version")
		recipe := fs.String("recipe", "", "business composition on template game: casual or turn-pvp")
		template := fs.String("template", "", "opt-in starting shape: game (the first service with the Nest runtime and the Player / World entities; framework services only as -framework names them or modules need them), or game-demo (game plus all nine framework services and a working Player write path: Profile/Bag components, a DAO, one Nest transaction and a TCP endpoint), or lobby (no business service: the hosted account, lobby, relay and independent rank owner of a room-based game, see roost help lobby)")
		frameworks := fs.String("framework", "", "framework services -template game hosts from the start: all, or a comma-separated list of "+strings.Join(frameworkServiceNames(), ",")+"; default none (roost module add declares the ones a module uses)")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected arguments %q; usage: roost project new <name> -module <go-module> [flags]", fs.Args())
		}
		if strings.TrimSpace(*module) == "" {
			return fmt.Errorf("-module is required so generated imports do not use someone else's repository; example: roost project new %s -module github.com/<your-account>/%s", args[1], toSnake(args[1]))
		}
		selected, err := parseFrameworkSelection(*frameworks)
		if err != nil {
			return err
		}
		result, target, err := newProjectContext(ctx, NewOptions{Name: toSnake(args[1]), Module: *module, Out: *out, Services: splitOrderedList(*services), Mods: splitList(*mods), Features: splitList(*features), Versions: VersionSpec{Core: *core}, Template: *template, Frameworks: selected, Recipe: *recipe}, projectDependencyResolver(*newSkipDeps, stdout, stderr))
		if err != nil {
			return err
		}
		printSyncResult(stdout, result)
		fmt.Fprintf(stdout, "project files ready: %s\n", target)
		if *newSkipDeps {
			fmt.Fprintln(stdout, "new: --skip-deps, framework dependencies not resolved")
		} else {
			fmt.Fprintf(stdout, "project ready: %s\n", target)
		}
		if *template == lobbyTemplateName {
			fmt.Fprintln(stdout, "rank: independent rank owner; lobby calls it via rank.NewClientMod() (no rank client in relay)")
			// 生成器只出框架骨架；account 的登录协作者与 HTTP 登录入口是模块，按需装（roost help lobby）。
			fmt.Fprintln(stdout, "next: roost module add portal   # account's login collaborators (module account_auth) and the HTTP login entry: POST /portal/login with game returns the gt2 game account token the lobby takes; doctor's collaborators:account passes after it")
		}
		return nil
	case "sync", "diff", "doctor", "next", "upgrade", "deps":
		fs := flag.NewFlagSet("project "+args[0], flag.ContinueOnError)
		fs.SetOutput(stderr)
		rootFlag := fs.String("root", ".", "project directory")
		strict := fs.Bool("strict", true, "include generated freshness checks")
		jsonOutput := fs.Bool("json", false, "JSON output")
		workflow := fs.String("workflow", "", "validate a complete workflow (first-business or player-tcp)")
		dryRun := fs.Bool("dry-run", false, "preview an upgrade without writing files or resolving dependencies")
		core := fs.String("core", "", "new core version")
		// Templates can need a core that is not published yet (a release
		// candidate verified against a checkout through go.work): resolving
		// dependencies would then fail and take the whole command with it,
		// although the files are right. This flag separates the two — which is
		// how upgrade-compat verifies an upgrade before the release exists.
		skipDeps := fs.Bool("skip-deps", false, "sync files but do not resolve framework dependencies (for a core release that is not published yet)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected arguments %q", fs.Args())
		}
		allowed := map[string][]string{
			"sync": {"root", "skip-deps"}, "diff": {"root"}, "doctor": {"root", "strict", "json", "workflow"},
			"next": {"root", "workflow"}, "deps": {"root"},
			"upgrade": {"root", "dry-run", "core", "skip-deps"},
		}
		if err := rejectUnsupportedFlags(fs, allowed[args[0]]...); err != nil {
			return err
		}
		root, err := projectRoot(*rootFlag)
		if err != nil {
			return err
		}
		switch args[0] {
		case "sync":
			result, err := SyncProjectContext(ctx, root)
			if err != nil {
				return err
			}
			manifest, err := LoadManifest(root)
			if err != nil {
				return err
			}
			if *skipDeps {
				fmt.Fprintln(stdout, "sync: --skip-deps, framework dependencies not resolved")
			} else if err := UpdateFrameworkDependencies(ctx, root, manifest, stdout, stderr); err != nil {
				return fmt.Errorf("project files synchronized but framework resolution failed; after the cause is fixed run roost project deps --root %s: %w", root, err)
			}
			printSyncResult(stdout, result)
			return nil
		case "diff":
			return DiffProject(root, stdout)
		case "doctor":
			return DoctorWithOptions(ctx, root, DoctorOptions{Strict: *strict, JSONOutput: *jsonOutput, Workflow: *workflow}, stdout)
		case "next":
			return PrintNextStep(root, *workflow, stdout)
		case "deps":
			manifest, err := LoadManifest(root)
			if err != nil {
				return err
			}
			return UpdateFrameworkDependencies(ctx, root, manifest, stdout, stderr)
		case "upgrade":
			path := filepath.Join(root, ManifestName)
			before, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			m, err := decodeManifestBytes(path, before)
			if err != nil {
				return err
			}
			mergeVersions(&m.Versions, VersionSpec{Core: *core})
			if err := m.Validate(); err != nil {
				return fmt.Errorf("validate upgraded manifest: %w", err)
			}
			if *dryRun {
				return diffManifest(root, m, true, stdout)
			}
			if _, _, err := planManifestSync(root, m); err != nil {
				return fmt.Errorf("preflight project upgrade: %w", err)
			}
			result, err := syncProjectStaged(ctx, root, nil, &projectUpgrade{manifest: m, before: before, resolve: projectDependencyResolver(*skipDeps, stdout, stderr)})
			if err != nil {
				return err
			}
			if *skipDeps {
				fmt.Fprintln(stdout, "upgrade: --skip-deps, framework dependencies not resolved")
			}
			printSyncResult(stdout, result)
			return nil
		}
	}
	return fmt.Errorf("unknown project command %q", args[0])
}

func runGenerate(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", ".", "project directory")
	changed := fs.Bool("changed", false, "only generators affected by git changes")
	check := fs.Bool("check", false, "verify in a temporary copy")
	dry := fs.Bool("dry-run", false, "print generation plan")
	force := fs.Bool("force", false, "rewrite outputs even when content is unchanged")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	root, err := projectRoot(*rootFlag)
	if err != nil {
		return err
	}
	return GenerateTransactional(ctx, root, GenerateOptions{Changed: *changed, Check: *check, DryRun: *dry, Force: *force, Stdout: stdout}, stderr)
}

func runAdd(args []string, stdout, stderr io.Writer) error {
	if len(args) >= 1 && (args[0] == "timer" || args[0] == "heartbeat" || args[0] == "behavior" || args[0] == "timedomain") && (len(args) == 1 || strings.HasPrefix(args[1], "-")) {
		// roost add timer --entity Player：实体用 --entity 给出时不需要名字。
		args = append([]string{args[0], ""}, args[1:]...)
	}
	if len(args) >= 1 && (args[0] == "gate" || args[0] == "lobby" || args[0] == "relay") && (len(args) == 1 || strings.HasPrefix(args[1], "-")) {
		// roost add gate / lobby / relay：服务缺省与命令同名。
		args = append([]string{args[0], args[0]}, args[1:]...)
	}
	if len(args) < 2 {
		return errors.New("usage: roost add <service|mod|access|transport|gate|lobby|relay|protocol|entity|component|handler|endpoint|skill|table|dao|webroute|errcode|saga|effect|rpc|timer|heartbeat|behavior|timedomain|attribute> <name> [flags]")
	}
	fs := flag.NewFlagSet("add "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", ".", "project directory")
	service := fs.String("service", "", "target service")
	mods := fs.String("mods", "", "comma-separated Kit mods")
	steps := fs.String("steps", "", "comma-separated Saga steps, in execution order")
	native := fs.String("native", "", "comma-separated Saga steps (a subset of -steps) whose business is a Nest transaction")
	routed := fs.String("routed", "", "comma-separated Saga steps (a subset of -steps) delivered only to the sid that owns their entity")
	consumer := fs.String("consumer", "", "service consuming an effect")
	delivery := fs.String("delivery", "", "effect durability: reliable (default, transactional outbox) | best_effort (sent once after the write is durable)")
	order := fs.String("order", "", "effect consumer order in one process: entity (default, one key at a time) | none")
	group := fs.String("group", "", "ID allocation group")
	entityName := fs.String("entity", "", "owning Entity for component/DAO wiring")
	componentName := fs.String("component", "", "Component capability for a Nest handler")
	handlerDomain := fs.String("handler", "", "protocol controller domain")
	protocolName := fs.String("protocol", "", "protocol name for an endpoint")
	nestHandler := fs.String("nest-handler", "", "Nest handler name for an endpoint")
	lifecycleEntity := fs.String("lifecycle", "", "Entity whose lifecycle GetOrCreate a login endpoint calls")
	endpointTarget := fs.String("target", "", "endpoint: the Entity it addresses when the Nest handler takes a component mounted on several entities")
	id := fs.Int64("id", 0, "explicit numeric ID")
	withAI := fs.Bool("ai", false, "behavior: also build an AI heartbeat controller and an example strategy")
	withState := fs.Bool("state", false, "behavior: also scaffold a gameplay/state Catalog")
	entityService := fs.Bool("entity-service", false, "rpc: the owner is an entity service (Nest): write methods carry a request id, a Result query, a handling budget, and the owner Mod starts after Nest")
	entityCategory := fs.String("category", "", "entity: its category, world | player_scoped | player | other (default) | remote; part of every EntityID of the type and locked once roost generate has recorded it")
	entityRemote := fs.String("remote", "", "entity: managed makes it a Remote-owned kind (category remote, *entity.RemoteEntityBase); sets the Remote bit of every EntityID of the type and is locked once recorded")
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %q", fs.Args())
	}
	allowed := map[string][]string{
		"service": {"root", "mods"}, "mod": {"root", "service"}, "access": {"root", "service"},
		"transport": {"root", "service"}, "gate": {"root", "service"}, "lobby": {"root"}, "relay": {"root"},
		"protocol": {"root", "group", "handler", "id"}, "entity": {"root", "id", "category", "remote"},
		"component": {"root", "entity", "id"}, "handler": {"root", "entity", "component"},
		"lifecycle": {"root", "entity", "service"}, "endpoint": {"root", "handler", "protocol", "nest-handler", "lifecycle", "target"},
		"skill": {"root"}, "table": {"root"}, "dao": {"root", "entity"},
		"webroute": {"root", "service"}, "errcode": {"root", "id"}, "saga": {"root", "service", "steps", "native", "routed", "entity", "component"},
		"effect": {"root", "consumer", "delivery", "order"},
		"rpc":    {"root", "service", "entity-service"}, "timer": {"root", "entity", "component", "service", "id"},
		"heartbeat": {"root", "entity", "service", "id"}, "behavior": {"root", "entity", "service", "id", "ai", "state"},
		"timedomain": {"root", "entity", "id"},
		"attribute":  {"root"},
	}
	if err := rejectUnsupportedFlags(fs, allowed[args[0]]...); err != nil {
		return err
	}
	root, err := projectRoot(*rootFlag)
	if err != nil {
		return err
	}
	paths, err := Add(root, AddOptions{Kind: args[0], Name: args[1], Category: *entityCategory, Remote: *entityRemote, Service: *service, Mods: splitList(*mods), Steps: splitOrderedList(*steps), Native: splitOrderedList(*native), Routed: splitOrderedList(*routed), Consumer: *consumer, Delivery: *delivery, Order: *order, Group: *group, Entity: *entityName, Component: *componentName, Handler: *handlerDomain, Protocol: *protocolName, NestHandler: *nestHandler, Lifecycle: *lifecycleEntity, Target: *endpointTarget, AI: *withAI, State: *withState, EntityService: *entityService, ID: *id, Warnings: stderr})
	if err != nil {
		return err
	}
	for _, path := range paths {
		fmt.Fprintf(stdout, "created/updated: %s\n", path)
	}
	if args[0] == "entity" || args[0] == "component" || args[0] == "dao" || args[0] == "handler" || args[0] == "lifecycle" || args[0] == "endpoint" {
		fmt.Fprintln(stdout, "next: roost project next")
	}
	if args[0] == "access" || args[0] == "transport" || args[0] == "protocol" {
		fmt.Fprintln(stdout, "next: roost project next")
	}
	if args[0] == "gate" {
		printGateNext(stdout, root, toSnake(args[1]), len(paths) == 0)
	}
	if args[0] == "lobby" || args[0] == "relay" {
		printDirectServiceNext(stdout, args[0], toSnake(args[1]), len(paths) == 0)
	}
	if args[0] == "timer" {
		fmt.Fprintln(stdout, "next: define the timer types in the generated *_handlers.go; each callback is one line handing the node to a component method (the business lives in game/components/<feature>). A component arms a node through a host method on the entity (game/entities/<entity>/<feature>.go: e.<Component>Comp().NewTimer(...), listed in the view Holder); then roost generate")
		fmt.Fprintln(stdout, "guide: "+entityTimerDocURL)
	}
	if args[0] == "heartbeat" || args[0] == "behavior" || args[0] == "timedomain" {
		printHeartbeatNext(stdout, args[0], *withAI)
	}
	if args[0] == "saga" {
		printSagaNext(stdout, args[1], *native != "")
	}
	if args[0] == "effect" {
		printEffectNext(stdout, args[1])
	}
	if args[0] == "webroute" {
		if manifest, err := LoadManifest(root); err == nil {
			if service, err := webRouteService(manifest, *service); err == nil {
				printWebRouteNext(stdout, manifest.Project.Module, service, toSnake(args[1]), portsOf(manifest, service).Web)
			}
		}
	}
	if args[0] == "attribute" {
		fmt.Fprintln(stdout, "next: edit the fields and _<Field> formulas in game/modules/gameplay/attribute/"+toSnake(args[1])+".go, then roost generate")
	}
	if args[0] == "skill" {
		fmt.Fprintln(stdout, "next: edit game/modules/skills/<name>.json, then go test ./game/modules/skills/ (TestSkillCatalogCompiles compiles every definition); call skills.CompileAll in the service Init so a broken definition stops startup")
		fmt.Fprintln(stdout, "guide: docs/SKILL.zh-CN.md")
	}
	return nil
}

func runConfig(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: roost config <check|enable|disable> [player-tcp] [flags]")
	}
	if args[0] == "enable" || args[0] == "disable" {
		if len(args) < 2 || args[1] != "player-tcp" {
			return fmt.Errorf("usage: roost config %s player-tcp [--service <name>] [--file <path>]", args[0])
		}
		fs := flag.NewFlagSet("config "+args[0]+" player-tcp", flag.ContinueOnError)
		fs.SetOutput(stderr)
		rootFlag := fs.String("root", ".", "project directory")
		service := fs.String("service", "", "service name; defaults to access.player.service")
		file := fs.String("file", "", "explicit service config path")
		if err := fs.Parse(args[2:]); err != nil {
			return err
		}
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected arguments %q", fs.Args())
		}
		root, err := projectRoot(*rootFlag)
		if err != nil {
			return err
		}
		manifest, err := LoadManifest(root)
		if err != nil {
			return err
		}
		access, exists := manifest.Access["player"]
		if !exists || !contains(access.Transports, "tcp") {
			return errors.New("player TCP is not generated; run: roost add access player --service <service>, then roost add transport tcp")
		}
		targetService := toSnake(*service)
		if targetService == "" {
			targetService = access.Service
		}
		if targetService != access.Service {
			return fmt.Errorf("player access belongs to service %q, not %q", access.Service, targetService)
		}
		enabled := args[0] == "enable"
		if enabled {
			authPath := filepath.Join(root, "internal", "access", "player", "tcp", "auth.go")
			auth, readErr := os.ReadFile(authPath)
			if readErr != nil {
				return fmt.Errorf("read player TCP authenticator: %w", readErr)
			}
			if !playerTCPAuthenticatorImplemented(auth) {
				return errors.New("refusing to enable player TCP: auth.go is still the fail-closed skeleton or does not consume a named token parameter; implement and review internal/access/player/tcp/auth.go first")
			}
		}
		path, err := ensurePlayerTCPConfig(root, targetService, *file, enabled)
		if err != nil {
			return err
		}
		state := "disabled"
		if enabled {
			state = "enabled"
		}
		fmt.Fprintf(stdout, "player TCP %s: %s\n", state, filepath.ToSlash(path))
		if enabled {
			fmt.Fprintln(stdout, "next: roost project doctor --workflow player-tcp")
		} else {
			fmt.Fprintln(stdout, "listener remains fail-closed until explicitly enabled again")
		}
		return nil
	}
	if args[0] != "check" {
		return errors.New("usage: roost config <check|enable|disable> [player-tcp] [flags]")
	}
	return runConfigCheck(args[1:], stdout, stderr)
}

// configFileService 按生成的命名 config.<service>.yaml / config.<service>.<变体>.yaml 认出文件属于哪个服务；
// 认不出（或不是 roost.yaml 里的服务）返回空，调用方要求 --service。
func configFileService(m Manifest, path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	rest, ok := strings.CutPrefix(base, "config.")
	if !ok {
		return ""
	}
	name, _, _ := strings.Cut(rest, ".")
	if _, declared := m.Services[name]; !declared {
		return ""
	}
	return name
}

// runIDReassign 实现 `roost id reassign <伴生 DAO 或实体名> [--kind <n>]`：给清单里登记的实体换 Kind。
// generate 从不改清单里的号，这是唯一的入口；命令把后果说清楚，由人决定要不要做。
func runIDReassign(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("id reassign", flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", ".", "project directory")
	kind := fs.Int64("kind", 0, "kind to move to (default: the first free kind in ids.entity for a companion, the id= now on its marker for a hand-written entity)")
	var names []string
	for rest := args; ; {
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			break
		}
		names = append(names, fs.Arg(0))
		rest = fs.Args()[1:]
	}
	if len(names) != 1 {
		return errors.New("usage: roost id reassign <CompanionDao|Entity> [--kind <n>]")
	}
	root, err := projectRoot(*rootFlag)
	if err != nil {
		return err
	}
	m, err := LoadManifest(root)
	if err != nil {
		return err
	}
	moved, err := ReassignEntityKind(root, m, names[0], *kind)
	if err != nil {
		return err
	}
	where := companionManifestPath + " and the id= on its marker in " + moved.File
	if moved.File == "" {
		// 伴生的定义还没生成：只改了清单，标记由下一次 roost generate 按清单写。
		where = companionManifestPath
	}
	if moved.Finished {
		fmt.Fprintf(stdout, "%s: %s already records kind %d; the marker in %s was still on kind %d from a roost id reassign that did not finish, and is rewritten now.\nRun roost generate.\n",
			moved.Name, companionManifestPath, moved.Assigned, moved.File, moved.Previous)
		return nil
	}
	if moved.Assigned != moved.Previous {
		fmt.Fprintf(stdout, "%s: kind %d -> %d (%s)\n", moved.Name, moved.Previous, moved.Assigned, where)
		fmt.Fprintf(stdout, "EntityIDs built with kind %d no longer resolve to %s, and data stored under them is not migrated.\n", moved.Previous, moved.Name)
		fmt.Fprintf(stdout, "Kind %d stays retired in %s: it is not handed to another type.\n", moved.Previous, companionManifestPath)
	}
	if moved.Companion {
		fmt.Fprintf(stdout, "The category bits and the Remote bit of %s are recorded from its DAO declaration by the next roost generate.\n", moved.Name)
	} else {
		bitsChanged := false
		if moved.CategoryBits != moved.PreviousCategoryBits {
			bitsChanged = true
			fmt.Fprintf(stdout, "%s: category bits %d -> %d (%s)\n", moved.Name, moved.PreviousCategoryBits, moved.CategoryBits, companionManifestPath)
		}
		if moved.Remote != moved.PreviousRemote {
			bitsChanged = true
			onOff := map[bool]string{false: "off", true: "on"}
			fmt.Fprintf(stdout, "%s: Remote bit %s -> %s (%s)\n", moved.Name, onOff[moved.PreviousRemote], onOff[moved.Remote], companionManifestPath)
		}
		if bitsChanged && moved.Assigned == moved.Previous {
			fmt.Fprintf(stdout, "EntityIDs built for %s from now on differ from the ones built before, and data stored under those is not migrated.\n", moved.Name)
		}
	}
	fmt.Fprintln(stdout, "Run roost generate.")
	return nil
}

func runID(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: roost id <next|check|entity|reassign|rename|release>")
	}
	if args[0] == "entity" {
		return runIDEntity(args[1:], stdout, stderr)
	}
	switch args[0] {
	case "reassign":
		return runIDReassign(args[1:], stdout, stderr)
	case "rename":
		return runIDRename(args[1:], stdout, stderr)
	case "release":
		return runIDRelease(args[1:], stdout, stderr)
	}
	fs := flag.NewFlagSet("id "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	rootFlag := fs.String("root", ".", "project directory")
	group := fs.String("group", "", "ID group")
	parseArgs := args[1:]
	if args[0] == "next" {
		parseArgs = normalizeNextIDArgs(parseArgs)
	}
	if err := fs.Parse(parseArgs); err != nil {
		return err
	}
	if args[0] == "check" {
		if fs.NArg() != 0 {
			return fmt.Errorf("unexpected arguments %q", fs.Args())
		}
		if err := rejectUnsupportedFlags(fs, "root"); err != nil {
			return err
		}
	}
	root, err := projectRoot(*rootFlag)
	if err != nil {
		return err
	}
	m, err := LoadManifest(root)
	if err != nil {
		return err
	}
	switch args[0] {
	case "check":
		if err := checkIDsAndWiring(root, m); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "IDs are valid")
		return nil
	case "next":
		if fs.NArg() != 1 {
			return errors.New("usage: roost id next <kind> [--group <group>]")
		}
		id, err := NextID(root, m, fs.Arg(0), *group)
		if err == nil {
			fmt.Fprintln(stdout, id)
		}
		return err
	default:
		return fmt.Errorf("unknown id command %q", args[0])
	}
}

func normalizeNextIDArgs(args []string) []string {
	if len(args) <= 1 || strings.HasPrefix(args[0], "-") {
		return args
	}
	normalized := make([]string, 0, len(args))
	normalized = append(normalized, args[1:]...)
	normalized = append(normalized, args[0])
	return normalized
}

func printMakeHelp(w io.Writer) {
	fmt.Fprint(w, `Targets: next sync project-upgrade deps-update roost-up codegen-up doctor generate generate-changed check-generated config-check config-check-all player-tcp-enable player-tcp-disable id-check build run loadtest test test-race ci cicd-check release-check image-build compose-check k8s-render k8s-check deploy-shell rollback-shell deploy-docker rollback-docker deploy-k8s rollback-k8s dev-up dev-down dev-logs
Scaffolds: new-entity NAME=Player | new-component NAME=Profile ENTITY=Player | new-handler NAME=RenamePlayer ENTITY=Player COMPONENT=Profile | new-dao NAME=Player ENTITY=Player
`)
}

func rejectUnsupportedFlags(fs *flag.FlagSet, allowed ...string) error {
	set := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		set[name] = true
	}
	var unsupported []string
	fs.Visit(func(current *flag.Flag) {
		if !set[current.Name] {
			unsupported = append(unsupported, "-"+current.Name)
		}
	})
	if len(unsupported) > 0 {
		return fmt.Errorf("unsupported flags for %s: %s", fs.Name(), strings.Join(unsupported, ", "))
	}
	return nil
}

func runVersion(args []string, stdout io.Writer) error {
	if len(args) != 0 {
		return errors.New("usage: roost version")
	}
	version := "development"
	if buildVersion != "" {
		version = buildVersion
	} else if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		version = info.Main.Version
	}
	fmt.Fprintf(stdout, "roost-codegen %s\n", version)
	return nil
}

func runEnvironment(args []string, stdout io.Writer) error {
	if len(args) != 1 || args[0] != "doctor" {
		return errors.New("usage: roost env doctor")
	}
	var missingRequired []string
	for _, item := range []struct {
		name     string
		required bool
	}{{"go", true}, {"git", true}, {"make", false}, {"docker", false}} {
		path, err := exec.LookPath(item.name)
		status := "OK"
		detail := path
		if err != nil {
			if item.required {
				status = "FAIL"
				missingRequired = append(missingRequired, item.name)
			} else {
				status = "WARN"
			}
			detail = "not found in PATH"
		}
		fmt.Fprintf(stdout, "%-4s %-8s %s\n", status, item.name, detail)
	}
	if raw, err := exec.Command("go", "env", "GOPROXY", "GOBIN", "GOPATH").Output(); err == nil {
		values := strings.Split(strings.TrimSpace(string(raw)), "\n")
		labels := []string{"GOPROXY", "GOBIN", "GOPATH"}
		for index, label := range labels {
			value := ""
			if index < len(values) {
				value = strings.TrimSpace(values[index])
			}
			if label == "GOBIN" && value == "" {
				value = "<empty; go install uses GOPATH/bin>"
			}
			fmt.Fprintf(stdout, "INFO %-8s %s\n", label, value)
		}
	}
	if len(missingRequired) > 0 {
		return fmt.Errorf("required tools missing from PATH: %s", strings.Join(missingRequired, ", "))
	}
	return nil
}
