package roost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/format"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type AddOptions struct {
	Kind, Name, Service, Group, Entity, Component, Handler string
	Protocol, NestHandler                                  string
	// Lifecycle names the Entity whose lifecycle a login endpoint calls
	// (GetOrCreate) instead of a Nest Sender: roost add endpoint EnterGame
	// --lifecycle Player.
	Lifecycle string
	// Target 是 roost add endpoint --target：组件挂在多个实体上时，endpoint 寻址的实体（结构体名或实体包名），
	// 写进 //roost:endpoint target=。
	Target      string
	Mods, Steps []string
	// Native names which of Steps are native steps (Nest transactions):
	// roost add saga Gift -steps debit,deliver -native debit. A subset of
	// Steps; Entity / Component choose what their handlers lock.
	Native []string
	// Routed names which of Steps are delivered to their owner's sid only
	// (saga.Step.Routed): roost add saga Gift -steps debit,deliver -routed debit.
	// A subset of Steps; the generated EmitStart / Start then take the route
	// (saga.SidRoute(owner sid)) and the generated consumers use
	// kitsaga.WithSidRoute.
	Routed []string
	// Consumer is the service that consumes an effect: roost add effect
	// player.level_up -consumer game.
	Consumer string
	// Delivery / Order are roost add effect's -delivery (reliable | best_effort,
	// the producer's declaration, written once into game/modules/effects/<topic>.go)
	// and -order (entity | none, the consumer's in-process order).
	Delivery, Order string
	// AI / State are roost add behavior options: build an AI heartbeat
	// controller next to the Behavior, and scaffold a gameplay/state Catalog.
	AI, State bool
	// EntityService 是 roost add rpc -entity-service：拥有者是带 Nest 的实体服务，骨架写成带 RequestID 的写契约。
	EntityService bool
	ID            int64
	// Category / Remote 是 roost add entity 的 -category 与 -remote：实体的分类（world | player_scoped | player |
	// other | remote，缺省 other）和托管方式（managed）。两样都写进这个类型的每个 EntityID，roost generate
	// 登记之后不能再改，所以在建实体的时候定。
	Category, Remote string
	// Warnings receives what the command could not do but did not fail for,
	// such as a k8s Secret example it cannot recognise.
	// nil means os.Stderr, so nothing is skipped silently.
	Warnings io.Writer
}

func Add(root string, options AddOptions) ([]string, error) {
	if options.Warnings == nil {
		options.Warnings = os.Stderr
	}
	if options.Kind == "lobby" || options.Kind == "relay" {
		return addDirectService(root, options)
	}
	m, err := LoadManifest(root)
	if err != nil {
		return nil, err
	}
	if options.Kind == "timer" {
		// roost add timer --entity <Entity>：名字就是实体，可以只写 --entity。
		return addTimer(root, m, options)
	}
	switch options.Kind {
	case "heartbeat":
		// roost add heartbeat --entity Monster：实体的心跳宿主。
		return addHeartbeat(root, m, options, false)
	case "behavior":
		// roost add behavior --entity Monster [--ai] [--state]：行为组件，没有心跳宿主时一并加上。
		return addHeartbeat(root, m, options, true)
	case "timedomain":
		// roost add timedomain --entity Scene：场景时间域。
		return addTimeDomain(root, m, options)
	}
	if options.Kind == "effect" {
		// roost add effect player.level_up：名字是点分的 effect 主题，按自己的规则校验。
		return addEffect(root, m, options)
	}
	name := strings.TrimSpace(options.Name)
	if !validName(toSnake(name)) {
		return nil, fmt.Errorf("invalid %s name %q", options.Kind, name)
	}
	if options.Kind == "gate" {
		return addGate(root, m, options)
	}
	if options.Kind == "service" {
		manifestBefore, err := os.ReadFile(filepath.Join(root, ManifestName))
		if err != nil {
			return nil, err
		}
		key := toSnake(name)
		if _, exists := m.Services[key]; exists {
			return nil, fmt.Errorf("service %s already exists", key)
		}
		if _, err := resolveMods(options.Mods); err != nil {
			return nil, err
		}
		m.Services[key] = ServiceSpec{Mods: uniqueSorted(options.Mods)}
		if err := commitManifestSync(root, manifestBefore, m); err != nil {
			return nil, err
		}
		return []string{"roost.yaml", "internal/service/" + key + "/service.go"}, nil
	}
	if options.Kind == "mod" {
		manifestBefore, err := os.ReadFile(filepath.Join(root, ManifestName))
		if err != nil {
			return nil, err
		}
		service := toSnake(options.Service)
		spec, ok := m.Services[service]
		if !ok {
			return nil, fmt.Errorf("unknown service %q", service)
		}
		if _, ok := modCatalog[toSnake(name)]; !ok {
			return nil, fmt.Errorf("unknown wiring mod %q", name)
		}
		// The spec's Mods slice may share its array with the manifest's;
		// copy before appending so the "before" view stays what it was.
		previous := manifestWithService(m, service, ServiceSpec{Framework: spec.Framework, PortBlock: spec.PortBlock, Mods: append([]string(nil), spec.Mods...), Uses: spec.Uses, Rpcs: spec.Rpcs, UsesRpcs: spec.UsesRpcs})
		spec.Mods = uniqueSorted(append(append([]string(nil), spec.Mods...), toSnake(name)))
		m.Services[service] = spec
		if err := commitManifestSync(root, manifestBefore, m); err != nil {
			return nil, err
		}
		// The service's configs were rendered at creation; give the new Mod
		// its section there too, or it runs on defaults nobody can see.
		configs, err := appendModConfigSections(root, previous, m, service, options.Warnings)
		if err != nil {
			return []string{"roost.yaml"}, err
		}
		return append([]string{"roost.yaml"}, configs...), nil
	}
	if options.Kind == "access" {
		manifestBefore, err := os.ReadFile(filepath.Join(root, ManifestName))
		if err != nil {
			return nil, err
		}
		accessName := toSnake(name)
		if accessName != "player" {
			return nil, fmt.Errorf("unsupported access layer %q; supported: player", accessName)
		}
		service := toSnake(options.Service)
		if service == "" {
			services := sortedServiceNames(m)
			if len(services) != 1 {
				return nil, errors.New("player access requires --service when the project has multiple services")
			}
			service = services[0]
		}
		spec, exists := m.Services[service]
		if !exists {
			return nil, fmt.Errorf("unknown service %q", service)
		}
		if _, exists := m.Access[accessName]; exists {
			return nil, fmt.Errorf("access layer %s already exists", accessName)
		}
		if m.Access == nil {
			m.Access = make(map[string]AccessSpec)
		}
		previous := manifestWithService(m, service, ServiceSpec{Framework: spec.Framework, PortBlock: spec.PortBlock, Mods: append([]string(nil), spec.Mods...), Uses: spec.Uses, Rpcs: spec.Rpcs, UsesRpcs: spec.UsesRpcs})
		m.Access[accessName] = AccessSpec{Service: service}
		m.Features = uniqueSorted(append(m.Features, "protocol", "nest"))
		spec.Mods = uniqueSorted(append(append([]string(nil), spec.Mods...), "nest"))
		m.Services[service] = spec
		if err := commitManifestSync(root, manifestBefore, m); err != nil {
			return nil, err
		}
		paths := []string{
			"roost.yaml",
			"internal/access/player/mod_gen.go",
		}
		// nest 带入 dataengine / mongo / nats：与 add mod 一样给服务配置补上这些 Mod 的配置段（以及带 DataEngine
		// 服务的单实例锁），否则进程按看不见的默认地址连接。
		configs, err := appendModConfigSections(root, previous, m, service, options.Warnings)
		if err != nil {
			return paths, err
		}
		return append(paths, configs...), nil
	}
	if options.Kind == "transport" {
		transport := toSnake(name)
		if transport != "tcp" && transport != "websocket" {
			return nil, fmt.Errorf("unsupported player transport %q; supported: tcp, websocket", transport)
		}
		access, exists := m.Access["player"]
		if !exists {
			return nil, errors.New("player transport requires an access layer; run: roost add access player --service <service>")
		}
		if service := toSnake(options.Service); service != "" && service != access.Service {
			return nil, fmt.Errorf("player access belongs to service %q, not %q", access.Service, service)
		}
		if contains(access.Transports, transport) {
			return nil, fmt.Errorf("player transport %s already exists", transport)
		}
		if transport == "websocket" {
			return addPlayerWebSocket(root, m, access)
		}
		configPaths := []string{
			"configs/service/config." + access.Service + ".yaml",
			"configs/service/config." + access.Service + ".prod.example.yaml",
			kubernetesSecretExampleRel(access.Service),
		}
		backups, backupErr := captureFiles(root, configPaths)
		if backupErr != nil {
			return nil, backupErr
		}
		manifestBefore, err := os.ReadFile(filepath.Join(root, ManifestName))
		if err != nil {
			return nil, err
		}
		access.Transports = uniqueSorted(append(access.Transports, transport))
		m.Access["player"] = access
		developmentConfig, err := ensurePlayerTCPConfig(root, access.Service, "", false)
		if err != nil {
			return nil, restoreFiles(root, backups, fmt.Errorf("configure player tcp: %w", err))
		}
		productionConfig := filepath.Join("configs", "service", "config."+access.Service+".prod.example.yaml")
		if _, err := ensurePlayerTCPConfig(root, access.Service, productionConfig, false); err != nil {
			return nil, restoreFiles(root, backups, fmt.Errorf("configure production player tcp example: %w", err))
		}
		// The k8s Secret example embeds the production example; it gets the
		// same block, or a deployment made from it runs without player TCP
		// settings. One it cannot merge is a WARN, as for
		// add mod, not a failure.
		secretConfig, err := editKubernetesSecretExampleConfig(root, access.Service, options.Warnings, func(config string) (string, error) {
			return mergePlayerTCPConfig(config, "stringData.config.yaml", false)
		})
		if err != nil {
			return nil, restoreFiles(root, backups, fmt.Errorf("configure k8s secret player tcp example: %w", err))
		}
		configured, err := captureFiles(root, configPaths)
		if err != nil {
			return nil, restoreFiles(root, backups, err)
		}
		if err := commitManifestSync(root, manifestBefore, m); err != nil {
			return nil, restoreFilesIfCurrent(root, backups, configured, err)
		}
		changed := []string{
			"roost.yaml",
			"internal/access/player/tcp/server_gen.go",
			"internal/access/player/tcp/server_gen_test.go",
			"internal/access/player/tcp/auth.go",
			"cmd/playerprobe/main.go",
			"configs/examples/access.player.tcp.yaml",
			filepath.ToSlash(developmentConfig),
			filepath.ToSlash(productionConfig),
			"docs/PLAYER_ACCESS_TCP.zh-CN.md",
			"internal/bootstrap/generated.go",
			"Dockerfile",
			"deploy/docker/README.md",
			"deploy/k8s/base/network-policy.yaml",
			"deploy/k8s/base/" + access.Service + ".yaml",
		}
		if secretConfig != "" {
			changed = append(changed, secretConfig)
		}
		return changed, nil
	}
	if options.Kind == "saga" {
		return addSaga(root, m, options)
	}
	if options.Kind == "skill" {
		return addSkillDefinition(root, m, options)
	}
	if options.Kind == "rpc" {
		return addRPC(root, m, options)
	}
	if options.Kind == "attribute" {
		return addAttribute(root, m, options)
	}
	if options.Kind == "webroute" {
		return addWebRoute(root, m, options)
	}
	return addArtifact(root, m, options)
}

type fileBackup struct {
	body    []byte
	existed bool
}

func captureFiles(root string, paths []string) (map[string]fileBackup, error) {
	backups := make(map[string]fileBackup, len(paths))
	for _, rel := range paths {
		path := filepath.Join(root, filepath.FromSlash(rel))
		raw, err := os.ReadFile(path)
		switch {
		case err == nil:
			backups[rel] = fileBackup{body: raw, existed: true}
		case os.IsNotExist(err):
			backups[rel] = fileBackup{}
		default:
			return nil, err
		}
	}
	return backups, nil
}

func restoreFiles(root string, backups map[string]fileBackup, cause error) error {
	joined := cause
	for rel, backup := range backups {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if backup.existed {
			if err := writeAtomic(path, backup.body, 0o644); err != nil {
				joined = errors.Join(joined, fmt.Errorf("rollback %s: %w", rel, err))
			}
			continue
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			joined = errors.Join(joined, fmt.Errorf("rollback new %s: %w", rel, err))
		}
	}
	return joined
}

func restoreFilesIfCurrent(root string, backups, expected map[string]fileBackup, cause error) error {
	joined := cause
	for rel, backup := range backups {
		current, err := captureFiles(root, []string{rel})
		if err != nil {
			joined = errors.Join(joined, fmt.Errorf("inspect %s before rollback: %w", rel, err))
			continue
		}
		want, ok := expected[rel]
		got := current[rel]
		if !ok || got.existed != want.existed || !bytes.Equal(got.body, want.body) {
			joined = errors.Join(joined, fmt.Errorf("rollback skipped concurrently changed file %s", rel))
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(rel))
		if backup.existed {
			if err := writeAtomic(path, backup.body, 0o644); err != nil {
				joined = errors.Join(joined, fmt.Errorf("rollback %s: %w", rel, err))
			}
		} else if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			joined = errors.Join(joined, fmt.Errorf("rollback new %s: %w", rel, err))
		}
	}
	return joined
}

// addPlayerWebSocket 是 roost add transport websocket：在已有的玩家 TCP 上声明 WebSocket 接入（transports 加 websocket），
// 生成的嵌入 TCP Mod 与独立 Gate 多读 player_access.tcp.websocket.* / player_access.gate.websocket.*，透传进
// gateway.TCPConfig.WebSocket。配置文件不改：websocket.addr 不写就不开，要开时写上地址（docs/networking/gateway.md §6）。
func addPlayerWebSocket(root string, m Manifest, access AccessSpec) ([]string, error) {
	if !contains(access.Transports, "tcp") {
		return nil, errors.New("the websocket transport is a second listener of player TCP; run: roost add transport tcp first")
	}
	manifestBefore, err := os.ReadFile(filepath.Join(root, ManifestName))
	if err != nil {
		return nil, err
	}
	access.Transports = uniqueSorted(append(access.Transports, "websocket"))
	m.Access["player"] = access
	if err := commitManifestSync(root, manifestBefore, m); err != nil {
		return nil, err
	}
	return []string{"roost.yaml", "internal/access/player/tcp/server_gen.go"}, nil
}

func commitManifestSync(root string, manifestBefore []byte, manifest Manifest) error {
	_, err := commitManifestSyncResult(context.Background(), root, manifestBefore, manifest)
	return err
}

// commitManifestSyncResult writes manifest and syncs the project from it; when
// the sync fails or ctx ends before its commit, the manifest is rolled back.
func commitManifestSyncResult(ctx context.Context, root string, manifestBefore []byte, manifest Manifest) (SyncResult, error) {
	return commitManifestConfigured(ctx, root, manifestBefore, manifest, nil)
}

func commitManifestConfigured(ctx context.Context, root string, manifestBefore []byte, manifest Manifest, configure stageConfigEdit) (SyncResult, error) {
	manifestPath := filepath.Join(root, ManifestName)
	manifestRaw, err := manifest.Marshal()
	if err != nil {
		return SyncResult{}, err
	}
	manifestChange := syncChange{rel: ManifestName, path: manifestPath, before: manifestBefore, body: manifestRaw, existed: true}
	if err := verifySyncChangeCurrent(manifestChange); err != nil {
		return SyncResult{}, err
	}
	if err := writeAtomic(manifestPath, manifestRaw, 0o644); err != nil {
		return SyncResult{}, err
	}
	result, err := syncProjectConfigured(ctx, root, configure)
	if err != nil {
		rollbackErr := rollbackSync([]syncChange{manifestChange})
		if rollbackErr != nil {
			return SyncResult{}, errors.Join(err, fmt.Errorf("rollback %s: %w", ManifestName, rollbackErr))
		}
		return SyncResult{}, err
	}
	return result, nil
}

func addArtifact(root string, m Manifest, o AddOptions) ([]string, error) {
	snake := toSnake(o.Name)
	pascal := toPascal(o.Name)
	if o.Kind == "protocol" || o.Kind == "entity" || o.Kind == "component" || o.Kind == "errcode" {
		o.Group = toSnake(o.Group)
		if o.Group != "" && !validName(o.Group) {
			return nil, fmt.Errorf("invalid %s group %q", o.Kind, o.Group)
		}
		if o.ID == 0 {
			id, err := NextID(root, m, o.Kind, o.Group)
			if err != nil {
				return nil, err
			}
			o.ID = id
		} else {
			if err := validateExplicitID(m, o.Kind, o.Group, o.ID); err != nil {
				return nil, err
			}
			uses, err := ScanIDs(root)
			if err != nil {
				return nil, err
			}
			for _, use := range uses {
				if use.Kind == o.Kind && use.ID == o.ID {
					return nil, fmt.Errorf("%s id %d is already used by %s", o.Kind, o.ID, use.File)
				}
			}
		}
	}
	var path, body string
	switch o.Kind {
	case "protocol":
		handler := toSnake(o.Handler)
		if handler != "" && !validName(handler) {
			return nil, fmt.Errorf("invalid protocol handler %q", o.Handler)
		}
		protocolMarker := "//roost:protocol"
		if group := o.Group; group != "" {
			protocolMarker += " group=" + group
		}
		if handler != "" {
			protocolMarker += " handler=" + handler
		}
		path = "protocol/def/" + snake + ".go"
		body = fmt.Sprintf("//go:build protocoldef\n\npackage protocoldef\n\ntype %sRequest struct{}\ntype %sResponse struct {\n\tCode int32 `pb:\"1\"`\n\tReason string `pb:\"2\"`\n}\n\n%s\ntype %sProtocol interface {\n\t//roost:msg id=%d\n\t%s(%sRequest) %sResponse\n}\n", pascal, pascal, protocolMarker, pascal, o.ID, pascal, pascal, pascal)
	case "entity":
		path = "game/entities/" + snake + "/entity.go"
		// The category goes on the marker, which makes it the single place the
		// kind's category is written: the generated wiring pastes it in, so the
		// hand-written MustRegisterEntityKindCategory line is gone and with it
		// the implicit "that line must run before any RegisterEntity" ordering.
		// Other is the safe default; a scaffold must never mint a per-entity
		// "= 1", which is the rank reserved for remote-managed kinds.
		// The category and remote=managed end up in every EntityID of the kind
		// and are locked once roost generate has recorded them, so the command
		// takes them (-category, -remote) instead of leaving them to a later edit.
		// 实体包里不声明 I<X>Entity（compose 附录 A2）：handler 的参数是 roost generate 写的 game/view 接口——
		// 实体总接口 view.<E>Entity 与组件窄接口 view.I<X>Entity。
		identity, base, err := entityScaffoldIdentity(o.Category, o.Remote)
		if err != nil {
			return nil, err
		}
		body = fmt.Sprintf("package %s\n\nimport \"github.com/tjbdwanghaibo/roost-core/framework/entity\"\n\n"+
			"// id is this entity's kind. roost generate declares the constant EntityKind%s\n// from it in the generated wiring; the marker is the only place the number is\n// written.\n//\n"+
			"// category is this kind's lock rank, acquired lowest first. Other is the safe\n// default: holding it permits acquiring nothing further.\n//\n"+
			"// The kind, the category and remote=managed are part of every EntityID built\n// for this type (the category as its low two bits, remote=managed as the Remote\n// bit). roost generate records them in db/companion_manifest.json and refuses\n// a later change, so choose them when the entity is added:\n//\n"+
			"//\troost add entity <Name> -category world|player_scoped|player|other\n//\troost add entity <Name> -remote managed\n//\n"+
			"// To change them afterwards, run roost id reassign <Name> (--kind <n> for the\n// kind; for the category or remote=managed edit the marker first); data stored\n// under the old EntityIDs is not migrated. Never edit id= or\n// db/companion_manifest.json by hand: nothing can tell a hand edit from a real\n// change. After renaming this struct run roost id rename <Old> <New>.\n//\n"+
			"// A Remote-owned kind (remote=managed, written from several processes) is\n// category=entity.EntityCategoryRemote with remote=managed on this marker, and\n// embeds *entity.RemoteEntityBase. The service running Nest also needs the Remote\n// runtime: roost add mod remote_entity -service <service>.\n"+
			"//roost:entity id=%d %s\ntype %s struct {\n\t%s\n\tentity.ComponentManager\n\tentity.DaoManager\n}\n", snake, pascal, o.ID, identity, pascal, base)
	case "component":
		return addEntityComponent(root, m, o)
	case "handler":
		entityName, componentName, err := resolveNestHandlerTarget(root, m, o.Entity, o.Component)
		if err != nil {
			return nil, err
		}
		path = "game/handler/" + snake + ".go"
		target, err := componentHandlerTarget(root, m.Project.Module, entityName, componentName)
		if err != nil {
			return nil, err
		}
		// 缺省 durability 为 async，骨架不显式写 durability。
		body = fmt.Sprintf("package handler\n\nimport %s\n\n// handler%s runs in one Nest transaction on the locked entity. Business rules live in the\n// component (call its methods through the view accessor); the handler validates\n// the input, calls the component and builds the reply.\n//\n//roost:nest rollback=undo%s\nfunc handler%s(target %s) error {\n\t// TODO: validate input and call %s.\n\treturn nil\n}\n", target.importSpec, pascal, target.marker, pascal, target.paramType, target.call)
	case "lifecycle":
		// v1.47.0 起每个实体包由 roost generate 产出 lifecycle_gen.go（core 泛型 wiring/entitylifecycle 的具名入口），
		// 不再有一次性脚手架。
		return nil, fmt.Errorf("roost add lifecycle was removed in v1.47.0: every entity package gets lifecycle_gen.go from roost generate; call %s.LifecycleFromRegistry(registry)", toSnake(firstNonEmpty(o.Entity, o.Name)))
	case "endpoint":
		return addProtocolEndpoint(root, m, o)
	case "table":
		path = "configs/schema/" + snake + ".go"
		body = fmt.Sprintf("package schema\n\n//roost:table name=%s key=ID\ntype %s struct {\n\tID int64 `csv:\"id\" json:\"id\" title:\"ID\" required:\"true\" unique:\"true\"`\n}\n", snake, pascal)
	case "dao":
		if strings.TrimSpace(o.Entity) != "" {
			return addEntityDAO(root, m, o)
		}
		path = "db/def/" + snake + ".go"
		body = renderDAODefinition(snake, pascal+"Dao", false)
	case "errcode":
		path = "internal/errors/" + snake + ".go"
		body = fmt.Sprintf("package errors\n\nimport \"github.com/tjbdwanghaibo/roost-core/infra/base/errcode\"\n\nvar Err%s = errcode.Define(%d, %q, %q)\n", pascal, o.ID, snake, "TODO")
	case "module":
		// 已移除：game/controllers 合成一个包之后，分组文件由协议存根与 endpoint 追加时按需新建，
		// 单独建空分组文件的命令没有用处，又容易和装业务模块的 roost module add 混淆。
		return nil, fmt.Errorf("roost add module was removed: game/controllers/<group>.go is created when needed by roost add protocol --handler <group> (then roost generate) or roost add endpoint --handler <group>; to install a business module use roost module add %s", snake)
	default:
		return nil, fmt.Errorf("unsupported artifact kind %q", o.Kind)
	}
	formatted, err := format.Source([]byte(body))
	if err != nil {
		return nil, err
	}
	abs := filepath.Join(root, filepath.FromSlash(path))
	if _, err := os.Stat(abs); err == nil {
		return nil, fmt.Errorf("%s already exists", path)
	}
	if err := commitSyncChanges([]syncChange{{rel: path, path: abs, body: formatted}}); err != nil {
		return nil, err
	}
	return []string{path}, nil
}

// resolveNestHandlerTarget 是 Nest handler 骨架的锁目标：handler 所属的 Entity（工程只有一个时可省略）与它挂的组件。
// add handler 与 add saga -native 共用：要求工程启用 nest 特性并有 nest 运行时 Mod、组件已挂在该 Entity 上。
func resolveNestHandlerTarget(root string, m Manifest, entityFlag, componentFlag string) (string, string, error) {
	if !hasFeature(m, "nest") {
		return "", "", errors.New("handler requires the nest feature in roost.yaml")
	}
	if !contains(allProjectMods(m), "nest") {
		services := sortedServiceNames(m)
		if len(services) == 1 {
			return "", "", fmt.Errorf("handler requires the nest runtime mod; run: roost add mod nest -service %s", services[0])
		}
		return "", "", errors.New("handler requires the nest runtime mod; choose its owning service and run: roost add mod nest -service <service>")
	}
	entityName, _, err := resolveEntitySource(root, entityFlag)
	if err != nil {
		return "", "", err
	}
	componentName := toSnake(componentFlag)
	if componentName == "" {
		return "", "", errors.New("handler requires --component <name>")
	}
	// 组件挂没挂在实体上看实体结构体的 comp: 标签（组件包写法 comp:"<包>.CompType<X>"、实体包里的旧写法与生成的定时器 /
	// 心跳组件 comp:"CompType<X>"），不看实体包里的文件名：组件包写法的组件不在实体包里。
	mounted, err := entitiesMountingComponent(root, toPascal(componentName))
	if err != nil {
		return "", "", err
	}
	if !contains(mounted, entityName) {
		return "", "", fmt.Errorf("component %q is not attached to Entity %q; run: roost add component %s --entity %s", componentName, entityName, componentName, entityName)
	}
	return entityName, componentName, nil
}

func validateExplicitID(manifest Manifest, kind, group string, id int64) error {
	space, exists := manifest.IDs[kind]
	if !exists {
		return fmt.Errorf("id space %q is not configured", kind)
	}
	selected := IDRange{Min: space.Min, Max: space.Max}
	if group != "" {
		var ok bool
		selected, ok = space.Groups[group]
		if !ok {
			return fmt.Errorf("id group %q is not configured for %s", group, kind)
		}
	}
	if selected.Min <= 0 || selected.Max < selected.Min {
		return fmt.Errorf("id space %s has no usable range", kind)
	}
	if id < selected.Min || id > selected.Max {
		return fmt.Errorf("%s id %d is outside %d-%d", kind, id, selected.Min, selected.Max)
	}
	return nil
}

func saveManifest(root string, m Manifest) error {
	raw, err := m.Marshal()
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(root, ManifestName), raw, 0o644)
}

func toSnake(value string) string { return strings.ToLower(strings.Join(splitWords(value), "_")) }
func toPascal(value string) string {
	parts := splitWords(value)
	for i := range parts {
		parts[i] = strings.ToUpper(parts[i][:1]) + strings.ToLower(parts[i][1:])
	}
	return strings.Join(parts, "")
}
func splitWords(value string) []string {
	value = strings.TrimSpace(value)
	var parts []string
	var current []rune
	for i, r := range []rune(value) {
		if r == '-' || r == '_' || r == ' ' {
			if len(current) > 0 {
				parts = append(parts, string(current))
				current = nil
			}
			continue
		}
		if i > 0 && r >= 'A' && r <= 'Z' && len(current) > 0 {
			parts = append(parts, string(current))
			current = nil
		}
		current = append(current, r)
	}
	if len(current) > 0 {
		parts = append(parts, string(current))
	}
	return parts
}

// handlerComponentTarget 是 Nest handler 骨架锁一个组件时的写法。
type handlerComponentTarget struct {
	importSpec string // import 行（不含 import 关键字）
	paramType  string // target 参数类型
	component  string // 取组件的表达式（target.Profile() / guild.TimerOf(target)）
	call       string // TODO 里的调用说明
	// marker 是 //roost:nest 上追加的选项（以空格开头）：组件挂在几种实体上时写 target=<实体>，Nest 归属与 endpoint
	// 寻址都按它认 handler 锁的是哪一种（compose 附录 A2）。
	marker string
}

// componentHandlerTarget：handler 的参数一律是 game/view 的接口（compose 附录 A2）。组件在 game/view 里有 <X>Holder 时
// （roost add component 生成的组件、模块组件），handler 收生成的窄接口 view.I<X>Entity，经访问器 <X>() 调组件，方法要先
// 写进 view.<X>。没有 Holder 的是实体的基础设施组件（roost add timer / heartbeat / behavior / timedomain 生成在实体包里），
// handler 收实体总接口 view.<E>Entity，用实体包生成的 <X>Of(target) 取回组件。
func componentHandlerTarget(root, module, entityName, componentName string) (handlerComponentTarget, error) {
	component := toPascal(componentName)
	entityType := toPascal(entityName)
	holder, err := viewDeclaresHolder(root, component)
	if err != nil {
		return handlerComponentTarget{}, err
	}
	viewImport := fmt.Sprintf("%q", module+"/game/view")
	if !holder {
		return handlerComponentTarget{
			importSpec: viewImport,
			paramType:  "view." + entityType + "Entity",
			component:  entityName + "." + component + "Of(target)",
			call:       entityName + "." + component + "Of(target).<BusinessMethod>() (import " + module + "/game/entities/" + entityName + "; the generated timer / heartbeat / behavior / time-domain component provides " + component + "Of)",
		}, nil
	}
	target := handlerComponentTarget{
		importSpec: viewImport,
		paramType:  "view.I" + component + "Entity",
		component:  "target." + component + "()",
		call:       "target." + component + "().<BusinessMethod>() (declare the method in view." + component + " first)",
	}
	mounted, err := entitiesMountingComponent(root, component)
	if err != nil {
		return handlerComponentTarget{}, err
	}
	if len(mounted) > 1 {
		target.marker = " target=" + entityType
	}
	return target, nil
}

// viewDeclaresHolder 报告 game/view 里是否声明了 <component>Holder。
func viewDeclaresHolder(root, component string) (bool, error) {
	paths, err := filepath.Glob(filepath.Join(root, "game", "view", "*.go"))
	if err != nil {
		return false, err
	}
	needle := []byte("type " + component + "Holder interface")
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return false, err
		}
		if bytes.Contains(raw, needle) {
			return true, nil
		}
	}
	return false, nil
}
