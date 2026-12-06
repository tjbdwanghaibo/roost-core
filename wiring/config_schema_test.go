package kit_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/internal/configschema"
	"github.com/tjbdwanghaibo/roost-core/wiring/account"
	"github.com/tjbdwanghaibo/roost-core/wiring/activity"
	"github.com/tjbdwanghaibo/roost-core/wiring/chat"
	kitconfigdata "github.com/tjbdwanghaibo/roost-core/wiring/configdata"
	"github.com/tjbdwanghaibo/roost-core/wiring/dataengine"
	kitdataengine "github.com/tjbdwanghaibo/roost-core/wiring/dataengine"
	"github.com/tjbdwanghaibo/roost-core/wiring/directory"
	kitetcd "github.com/tjbdwanghaibo/roost-core/wiring/etcd"
	"github.com/tjbdwanghaibo/roost-core/wiring/global"
	"github.com/tjbdwanghaibo/roost-core/wiring/lobby"
	"github.com/tjbdwanghaibo/roost-core/wiring/mail"
	"github.com/tjbdwanghaibo/roost-core/wiring/match"
	kitmongo "github.com/tjbdwanghaibo/roost-core/wiring/mongo"
	kitnats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
	kitnest "github.com/tjbdwanghaibo/roost-core/wiring/nest"
	kitops "github.com/tjbdwanghaibo/roost-core/wiring/ops"
	"github.com/tjbdwanghaibo/roost-core/wiring/physicsroom"
	"github.com/tjbdwanghaibo/roost-core/wiring/platform"
	"github.com/tjbdwanghaibo/roost-core/wiring/rank"
	kitredis "github.com/tjbdwanghaibo/roost-core/wiring/redis"
	"github.com/tjbdwanghaibo/roost-core/wiring/relay"
	"github.com/tjbdwanghaibo/roost-core/wiring/remoteentity"
	kitremoteentity "github.com/tjbdwanghaibo/roost-core/wiring/remoteentity"
	"github.com/tjbdwanghaibo/roost-core/wiring/saga"
	kitsaga "github.com/tjbdwanghaibo/roost-core/wiring/saga"
	"github.com/tjbdwanghaibo/roost-core/wiring/session"
	kitstatslog "github.com/tjbdwanghaibo/roost-core/wiring/statslog"
	"github.com/tjbdwanghaibo/roost-core/wiring/syncbus"
	kitsyncbus "github.com/tjbdwanghaibo/roost-core/wiring/syncbus"
)

// 维护者决定 A4 ①：每个 kit Mod 声明自己读的配置键（ConfigSchema），Init 用 app.LoadConfig 按这份声明读；App 启动前用同一份
// 声明检查（app.CheckConfig）。越界值与写错的枚举（例如 `dataengine.outbox.workers: -1`、`syncbus.storage: flie`）在加载与启动检查
// 两处都点名拒绝，不再静默取默认。

type declaredMod interface {
	app.Mod
	app.ModConfigSchema
}

// everyKitMod 是 kit 里全部声明了配置的 Mod（服务 Mod 用零值：Init 先读配置、再查协作者）。
func everyKitMod() []declaredMod {
	return []declaredMod{
		kitops.NewOpsMod(), kitstatslog.NewStatsLogMod(), kitconfigdata.NewConfigDataMod(), kitetcd.NewEtcdMod(),
		kitredis.NewRedisMod(), kitmongo.NewMongoMod(), kitnats.NewNatsMod(nil), kitsyncbus.NewSyncBusMod(1000),
		kitremoteentity.NewRemoteEntityMod(1000), kitremoteentity.NewRemoteMirrorMod(1000),
		kitnest.NewMod(entity.NewManagerAccess(entity.NewEntityManager())), kitdataengine.NewMod(), kitsaga.NewMod(),
		new(account.Mod), new(chat.Mod), new(directory.Mod), new(global.Mod), new(activity.Mod), new(mail.Mod),
		new(match.Mod), new(platform.Mod), new(rank.Mod), new(session.Mod), new(lobby.Mod), relay.NewMod(),
		account.NewClientMod(), chat.NewClientMod(), global.NewClientMod(), activity.NewClientMod(), mail.NewClientMod(),
		match.NewClientMod(), platform.NewClientMod(), rank.NewClientMod(), session.NewClientMod(),
		physicsroom.NewEntityHostMod(),
	}
}

// wrongValue 是每种类型都读不出来的值。
func wrongValue(kind configschema.Kind) (any, bool) {
	switch kind {
	case configschema.KindBool:
		return "maybe", true
	case configschema.KindInt:
		return "8k", true
	case configschema.KindFloat:
		return "lots", true
	case configschema.KindDuration:
		return 15, true // 不带单位
	case configschema.KindString:
		return []any{"a", "b"}, true
	case configschema.KindStrings:
		return map[string]any{"a": 1}, true
	}
	return nil, false
}

// 声明与读取一致：把一个 Mod 声明的每个键依次写成读不出来的值，Init 都要点名它——Init 读的就是 ConfigSchema 返回的
// 那份声明，声明了的键没有一个被跳过。同时全部 kit Mod 与 App 的声明合并不冲突：同一个键在两处声明得不一样，
// App 启动时报错。
func TestEveryKitModLoadsWhatItDeclares(t *testing.T) {
	schemas := []app.ConfigSchema{app.AppConfigSchema()}
	for _, mod := range everyKitMod() {
		schema := mod.ConfigSchema()
		schemas = append(schemas, schema)
		checked := 0
		for _, key := range schema.Keys {
			value, ok := wrongValue(key.Kind)
			if !ok || strings.Contains(key.Name, "*") {
				continue
			}
			cfg := viper.New()
			cfg.Set(key.Name, value)
			if err := mod.Init(cfg); err == nil || !strings.Contains(err.Error(), key.Name) {
				t.Errorf("%s: %s = %v: Init = %v; want a refusal naming the key", mod.Name(), key.Name, value, err)
			}
			checked++
		}
		if checked == 0 {
			t.Errorf("%s declares no key", mod.Name())
		}
	}
	if _, err := configschema.Merge(schemas...); err != nil {
		t.Fatal(err)
	}
}

// 范围、枚举在 Mod Init（直接装配 Mod 的调用方）与 App 启动前（app.CheckConfig）都拒绝。服务配置没有运行期 reload：
// 这两处就是配置被加载的全部入口。
func TestKitModsRefuseOutOfRangeValuesAtLoadAndAtStartup(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		mod              func() declaredMod
	}{
		{"outbox_workers_negative", "dataengine:\n  outbox:\n    workers: -1\n", "dataengine.outbox.workers must be positive", func() declaredMod { return kitdataengine.NewMod() }},
		{"effects_replicas_negative", "dataengine:\n  effects:\n    replicas: -3\n", "dataengine.effects.replicas must be positive", func() declaredMod { return kitdataengine.NewMod() }},
		{"redis_pool_negative", "redis:\n  pool_size: -1\n", "redis.pool_size must not be negative", func() declaredMod { return kitredis.NewRedisMod() }},
		{"saga_batch_negative", "saga:\n  coordinators: [\"1000\"]\n  max_batch: -4\n", "saga.max_batch must be positive", func() declaredMod { return kitsaga.NewMod() }},
		{"syncbus_storage_typo", "syncbus:\n  storage: flie\n", "syncbus.storage must be one of file, memory", func() declaredMod { return kitsyncbus.NewSyncBusMod(1000) }},
		{"nats_transport_typo", "nats:\n  rpc:\n    transport: jetsream\n", "nats.rpc.transport must be one of", func() declaredMod { return kitnats.NewNatsMod(nil) }},
		{"tombstone_wait_too_long", "remote_entity:\n  snapshot_l2_tombstone_wait_timeout: 2s\n", "remote_entity.snapshot_l2_tombstone_wait_timeout must be at most 1s", func() declaredMod { return kitremoteentity.NewRemoteEntityMod(1000) }},
		{"mail_send_ttl_missing", "mail:\n  key_prefix: roost:mail\n", "mail.send_ttl is required", func() declaredMod { return new(mail.Mod) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := viper.New()
			cfg.SetConfigType("yaml")
			if err := cfg.ReadConfig(strings.NewReader("server_type: game\nsid: 1000\n" + tc.body)); err != nil {
				t.Fatal(err)
			}
			if err := tc.mod().Init(cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("Init = %v; want %q", err, tc.want)
			}
			if err := app.CheckConfig(cfg, tc.mod()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("app.CheckConfig = %v; want %q", err, tc.want)
			}
		})
	}
}

// 以下几条原来在 app 的 ValidateServiceConfig 里按服务类型写死；A4 ① 起跟着键的主人走，在 App 启动检查
// （app.CheckConfig 合并注册的 Mod）里得到同样的拒绝。

func serviceConfig(t *testing.T, serverType, body string) *viper.Viper {
	t.Helper()
	cfg := viper.New()
	cfg.SetConfigType("yaml")
	if err := cfg.ReadConfig(strings.NewReader(fmt.Sprintf("server_type: %s\nsid: 2001\n%s", serverType, body))); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestStartupCheckRefusesJetStreamRPCWithoutPositiveTimeouts(t *testing.T) {
	cfg := serviceConfig(t, "game", "nats:\n  rpc:\n    transport: jetstream\n    call_timeout: 0s\n")
	if err := app.CheckConfig(cfg, kitnats.NewNatsMod(nil)); err == nil || !strings.Contains(err.Error(), "nats.rpc.call_timeout must be positive") {
		t.Fatalf("CheckConfig = %v", err)
	}
}

func TestStartupCheckRefusesOpsAdminWithoutAToken(t *testing.T) {
	cfg := serviceConfig(t, "game", "ops:\n  admin_enabled: true\n")
	if err := app.CheckConfig(cfg, kitops.NewOpsMod()); err == nil || !strings.Contains(err.Error(), "ops.admin_token") {
		t.Fatalf("CheckConfig = %v", err)
	}
}

func TestProductionRefusesDevSecrets(t *testing.T) {
	account := serviceConfig(t, "account", "env: production\naccount:\n  key_prefix: p\n  session_secret: dev-session-secret\n")
	if err := app.CheckConfig(account, new(accountMod)); err == nil || !strings.Contains(err.Error(), "production requires non-dev account.session_secret") {
		t.Fatalf("account: CheckConfig = %v", err)
	}
	platformCfg := serviceConfig(t, "platform", "env: production\nplatform:\n  key_prefix: p\n  session_secret: dev-session-secret\n  payment_secret: \"\"\n")
	err := app.CheckConfig(platformCfg, new(platform.Mod))
	for _, key := range []string{"platform.session_secret", "platform.payment_secret"} {
		if err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("platform: CheckConfig = %v, want %s", err, key)
		}
	}
	// 非生产环境 dev- 密钥照常可用。
	dev := serviceConfig(t, "account", "account:\n  key_prefix: p\n  session_secret: dev-session-secret\n")
	dev.Set("account.games.main.token_ttl", "2h") // the hosted service needs its directory even in development
	if err := app.CheckConfig(dev, new(accountMod)); err != nil {
		t.Fatalf("dev account: CheckConfig = %v", err)
	}
}

type accountMod = account.Mod

func TestProductionRefusesAPublicOpsAddrUnlessDeclared(t *testing.T) {
	check := func(body string) error {
		return app.CheckConfig(serviceConfig(t, "game", "env: production\nops:\n  enabled: true\n"+body), kitops.NewOpsMod())
	}
	for _, addr := range []string{"0.0.0.0:9100", ":9100", "10.0.0.5:9100", "\"[::]:9100\""} {
		if err := check("  addr: " + addr + "\n"); err == nil || !strings.Contains(err.Error(), "ops.addr") {
			t.Errorf("public %s accepted: %v", addr, err)
		}
	}
	for _, addr := range []string{"127.0.0.1:9100", "\"[::1]:9100\"", "localhost:9100"} {
		if err := check("  addr: " + addr + "\n"); err != nil {
			t.Errorf("loopback %s refused: %v", addr, err)
		}
	}
	if err := check("  addr: 0.0.0.0:9100\n  allow_public_addr: true\n"); err != nil {
		t.Errorf("declared opt-out refused: %v", err)
	}
	if err := app.CheckConfig(serviceConfig(t, "game", "ops:\n  enabled: true\n  addr: 0.0.0.0:9100\n"), kitops.NewOpsMod()); err != nil {
		t.Errorf("non-production public bind refused: %v", err)
	}
}

// 生产检查只要求有读取方的设置；没人读的开关写不写都不影响（维护者决定 C1 方案 1）。
func TestProductionDoesNotRequireSwitchesNothingReads(t *testing.T) {
	base := "env: production\nredis:\n  addr: 10.0.0.1:6379\n"
	for _, serverType := range []string{"game", "instance", "account", "global", "match_group"} {
		for _, extra := range []string{"", "player:\n  login_auth_required: false\nsave_load:\n  wal:\n    mode: async\n"} {
			if err := app.CheckConfig(serviceConfig(t, serverType, base+extra), kitredis.NewRedisMod()); err != nil {
				t.Errorf("production %s: %v", serverType, err)
			}
		}
	}
	if err := app.CheckConfig(serviceConfig(t, "game", "env: production\n"), kitredis.NewRedisMod()); err == nil ||
		!strings.Contains(err.Error(), "production requires redis.addr, redis.addr_env or redis.cluster_addrs") {
		t.Errorf("production redis without an address: %v", err)
	}
}

func TestCheckConfigErrorsAreJoined(t *testing.T) {
	err := app.CheckConfig(serviceConfig(t, "game", "redis:\n  db: x\nops:\n  enabled: maybe\n"), kitredis.NewRedisMod(), kitops.NewOpsMod())
	var joined interface{ Unwrap() []error }
	if !errors.As(err, &joined) || len(joined.Unwrap()) < 2 {
		t.Fatalf("CheckConfig = %v; want every mod's error at once", err)
	}
}

// 维护者决定 A4：kit 的 Mod 在 Init 里严格读取类型化配置，写错类型时报错并点名键，而不是读成 0 / 纳秒后静默取默认
// （例如 `remote_entity.lock_ttl: 15` 不能读成 15ns、`syncbus.ack_wait: 30` 不能读成 30ns）。App 启动时按 Mod 的声明先挡住这些键；
// 这里守的是直接装配 Mod、不经 App 启动校验的调用方（测试、工具、自定义入口）同样拿到错误。

func TestKitModsRefuseConfigValuesOfTheWrongType(t *testing.T) {
	type initer interface{ Init(*viper.Viper) error }
	for _, tc := range []struct {
		name string
		mod  func() initer
		body string
		key  string
	}{
		{"remote_lock_ttl_unitless", func() initer { return remoteentity.NewRemoteEntityMod(1000) }, "remote_entity:\n  lock_ttl: 15\n", "remote_entity.lock_ttl"},
		{"remote_cache_entries_suffix", func() initer { return remoteentity.NewRemoteEntityMod(1000) }, "remote_entity:\n  snapshot_cache_entries: 10k\n", "remote_entity.snapshot_cache_entries"},
		{"saga_tick_unitless", func() initer { return saga.NewMod() }, "saga:\n  coordinators: [\"1000\"]\n  tick: 15\n", "saga.tick"},
		{"dataengine_outbox_workers_word", func() initer { return dataengine.NewMod() }, "dataengine:\n  outbox:\n    workers: two\n", "dataengine.outbox.workers"},
		{"dataengine_pipelined_async_workers_word", func() initer { return dataengine.NewMod() }, "nest:\n  pipelined:\n    async_workers: four\n", "nest.pipelined.async_workers"},
		{"syncbus_ack_wait_unitless", func() initer { return syncbus.NewSyncBusMod(1000) }, "syncbus:\n  transport: jetstream\n  ack_wait: 30\n", "syncbus.ack_wait"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := viper.New()
			cfg.SetConfigType("yaml")
			if err := cfg.ReadConfig(strings.NewReader("sid: 1000\n" + tc.body)); err != nil {
				t.Fatal(err)
			}
			err := tc.mod().Init(cfg)
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("Init = %v; want an error naming %s", err, tc.key)
			}
		})
	}
}

// R11：连接 Mod 的地址与凭据可以写成 `<键>_env: 变量名`（规则见 docs/services/wiring.md §2.1）。下面按下游部署配置的
// 写法（地址键与 `_env` 同时写、凭据只写 `_env`、无鉴权的依赖用 `username_env: ""` 显式清掉）：四个连接 Mod 都声明了这些键
// （doctor 的 config-schema 不再当成没声明的键）；配置检查（App 启动前、--check-config）只检查变量名的形状、不要求变量已设置；
// Init 时点名拒绝没设置的变量，设置之后通过。
func TestConnectionModsDeclareEnvironmentKeysAndResolveThemAtInit(t *testing.T) {
	const body = `mongo:
  uri: mongodb://127.0.0.1:1
  uri_env: ROOST_R11_MONGO_URI
  username_env: ROOST_R11_MONGO_USERNAME
  password_env: ROOST_R11_MONGO_PASSWORD
  auth_source: admin
redis:
  addr: 127.0.0.1:1
  addr_env: ROOST_R11_REDIS_ADDR
  username: ""
  password: ""
  username_env: ""
  password_env: ""
etcd:
  endpoints: 127.0.0.1:1
  endpoints_env: ROOST_R11_ETCD_ENDPOINTS
  username_env: ""
  password_env: ""
nats:
  url: nats://127.0.0.1:1
  url_env: ROOST_R11_NATS_URL
  username_env: ""
  password_env: ""
`
	connectionMods := func() []declaredMod {
		return []declaredMod{kitmongo.NewMongoMod(), kitredis.NewRedisMod(), kitetcd.NewEtcdMod(), kitnats.NewNatsMod(nil)}
	}
	cfg := serviceConfig(t, "game", body)
	var schemas []app.ConfigSchema
	for _, mod := range connectionMods() {
		schemas = append(schemas, mod.ConfigSchema())
	}
	merged, err := configschema.Merge(schemas...)
	if err != nil {
		t.Fatal(err)
	}
	if unknown := merged.Unknown(configschema.NewMapSource(cfg.AllSettings())); len(unknown) != 0 {
		t.Fatalf("keys the connection Mods do not declare: %v", unknown)
	}

	variables := map[string]string{
		"ROOST_R11_MONGO_URI": "mongodb://127.0.0.1:27017/?replicaSet=rs0", "ROOST_R11_MONGO_USERNAME": "roost",
		"ROOST_R11_MONGO_PASSWORD": "s3cret-pw", "ROOST_R11_REDIS_ADDR": "127.0.0.1:6379",
		"ROOST_R11_ETCD_ENDPOINTS": "127.0.0.1:2379", "ROOST_R11_NATS_URL": "nats://127.0.0.1:4222",
	}
	for name := range variables {
		t.Setenv(name, "")
	}
	// 配置检查不读环境变量：变量都没设置时照样通过（镜像构建、CI 里的 --check-config 没有部署的密钥）。
	if err := app.CheckConfig(cfg, func() []app.Mod {
		var out []app.Mod
		for _, mod := range connectionMods() {
			out = append(out, mod)
		}
		return out
	}()...); err != nil {
		t.Fatalf("CheckConfig with the variables unset = %v; the shape is fine", err)
	}
	wantMissing := map[app.ModName]string{"mongo": "ROOST_R11_MONGO_URI", "redis": "ROOST_R11_REDIS_ADDR", "etcd": "ROOST_R11_ETCD_ENDPOINTS", "nats": "ROOST_R11_NATS_URL"}
	for _, mod := range connectionMods() {
		if err := mod.Init(cfg); err == nil || !strings.Contains(err.Error(), wantMissing[mod.Name()]) {
			t.Errorf("%s: Init with %s unset = %v; want a refusal naming it", mod.Name(), wantMissing[mod.Name()], err)
		}
	}
	for name, value := range variables {
		t.Setenv(name, value)
	}
	for _, mod := range connectionMods() {
		if err := mod.Init(cfg); err != nil {
			t.Errorf("%s: Init with the variables set = %v", mod.Name(), err)
		}
	}

	// 变量名写错（例如把口令本身写进了 password_env）在配置检查时点名键拒绝，错误里不回显写进去的值。
	bad := serviceConfig(t, "game", "mongo:\n  username_env: ROOST_R11_MONGO_USERNAME\n  password_env: \"s3cret pw!\"\n")
	if err := app.CheckConfig(bad, kitmongo.NewMongoMod()); err == nil || !strings.Contains(err.Error(), "mongo.password_env") || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("CheckConfig with a malformed variable name = %v; want a refusal naming mongo.password_env without the value", err)
	}
}
