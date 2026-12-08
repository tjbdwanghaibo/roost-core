package etcd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fetcd "github.com/tjbdwanghaibo/roost-core/infra/network/etcd"
	etcddriver "github.com/tjbdwanghaibo/roost-core/infra/network/etcd/driver"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/health"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"

	"github.com/spf13/viper"
)

// EtcdMod implements app.Mod for etcd connectivity. It parses configuration,
// asks core to assemble client / discovery / elections on one connection,
// publishes them as capabilities and forwards lifecycle calls; it holds no
// raw clientv3 handle.
type EtcdMod struct {
	registerService bool
	asm             *etcddriver.Assembly
	cfg             *fetcd.Config

	// service info for auto-registration
	serviceInfo *fetcd.ServiceInfo
}

// Option 只控制装配；连接、租约与注册循环仍由 etcd driver 持有。
type Option func(*EtcdMod)

// WithoutServiceRegistration 让接入 Mod 在监听/订阅启动后登记真实 incarnation。
// 一个 Discovery 只有一个注册所有者，不能与 EtcdMod 的自动登记同时使用。
func WithoutServiceRegistration() Option {
	return func(mod *EtcdMod) { mod.registerService = false }
}

func NewEtcdMod(options ...Option) *EtcdMod {
	mod := &EtcdMod{registerService: true}
	for _, option := range options {
		if option != nil {
			option(mod)
		}
	}
	return mod
}

func (m *EtcdMod) Name() app.ModName { return mods.ModEtcd }

// config 是 etcd.* 的声明。
//
// 地址与凭据可以从环境变量读：etcd.endpoints / username / password 各有 `_env` 伴随键，规则见 wiring/mods 的 EnvValues
// （docs/services/wiring.md §3）；endpoints 的变量值按逗号分隔。
type config struct {
	app.ServiceIdentity
	Endpoints     []string `config:"etcd.endpoints" default:"localhost:2379" example:"127.0.0.1:2379" help:"etcd 地址（逗号分隔或 YAML 列表）"`
	EndpointsEnv  string   `config:"etcd.endpoints_env" help:"从这个环境变量读 etcd.endpoints（逗号分隔；变量必须已设置且非空，取代 etcd.endpoints）"`
	Username      string   `config:"etcd.username" example:""`
	UsernameEnv   string   `config:"etcd.username_env" help:"从这个环境变量读 etcd.username"`
	Password      string   `config:"etcd.password" example:""`
	PasswordEnv   string   `config:"etcd.password_env" help:"从这个环境变量读 etcd.password"`
	ServicePrefix string   `config:"etcd.service_prefix" shared:"etcd.service_prefix" example:"/{project}/services/" help:"服务注册的键前缀，不写取 etcd 包的缺省"`
	LeaseTTL      int64    `config:"etcd.lease_ttl" min:"0" example:"10" help:"注册租约秒数，0 取 etcd 包的缺省"`
	// AdvertiseAddr 是写进服务注册的地址；不写则注册不带地址。
	AdvertiseAddr    string        `config:"etcd.advertise_addr" unique:"etcd.advertise_addr" example:"127.0.0.1:9000" help:"写进服务注册的地址（其他进程据此连接本服务）"`
	RegisterRetryMin time.Duration `config:"etcd.register_retry_min_interval" min:"0" help:"注册失败重试的最短间隔，0 取 etcd 包的缺省"`
	RegisterRetryMax time.Duration `config:"etcd.register_retry_max_interval" min:"0" help:"注册失败重试的最长间隔，0 取 etcd 包的缺省"`
}

// endpoint 是地址与凭据的取值：Init 经 mods.ReadEnv 读环境变量，ValidateConfig 经 mods.CheckEnvNames 只查变量名。
func (c *config) endpoint(env *mods.EnvValues) (endpoints []string, username, password string) {
	return env.Strings("etcd.endpoints", c.Endpoints, c.EndpointsEnv),
		env.String("etcd.username", c.Username, c.UsernameEnv),
		env.String("etcd.password", c.Password, c.PasswordEnv)
}

// ValidateConfig 只检查 `_env` 的变量名（配置检查不读环境变量）。
func (c *config) ValidateConfig(bool) error {
	env := mods.CheckEnvNames()
	c.endpoint(env)
	return env.Err()
}

// ConfigSchema 声明 etcd.*。
func (m *EtcdMod) ConfigSchema() app.ConfigSchema { return app.SchemaOf(config{}) }

// Init 读 etcd.*。不回退到 gate 服务的地址键（gate.backend_advertise_addr / gate.backend_addr /
// game.advertise_addr），也不写 gate.* 元数据：仓内没有生成器写这些键，也没有任何代码读注册里的元数据。
func (m *EtcdMod) Init(cfg *viper.Viper) error {
	var settings config
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return fmt.Errorf("etcd mod: %w", err)
	}
	conn, err := settings.clientConfig()
	if err != nil {
		return err
	}
	m.cfg = conn
	if settings.ServicePrefix != "" {
		m.cfg.ServicePrefix = settings.ServicePrefix
	}
	if settings.LeaseTTL > 0 {
		m.cfg.LeaseTTL = settings.LeaseTTL
	}
	if settings.RegisterRetryMin > 0 {
		m.cfg.RegisterRetryMinInterval = settings.RegisterRetryMin
	}
	if settings.RegisterRetryMax > 0 {
		m.cfg.RegisterRetryMaxInterval = settings.RegisterRetryMax
	}
	m.serviceInfo = &fetcd.ServiceInfo{
		ServiceType: settings.ServerType,
		Sid:         settings.Sid,
		Addr:        settings.AdvertiseAddr,
	}
	if settings.AdvertiseAddr != "" {
		m.serviceInfo.Metadata = map[string]string{"addr": settings.AdvertiseAddr}
	}
	if !m.registerService {
		m.serviceInfo = nil
	}
	return nil
}

// ClientConfig 供直连工具读取与 EtcdMod 相同的地址和鉴权（含 _env）；不注册进程、不开连接。
func ClientConfig(cfg *viper.Viper) (*fetcd.Config, error) {
	var settings config
	if err := app.LoadConfig(cfg, &settings); err != nil {
		return nil, fmt.Errorf("etcd mod: %w", err)
	}
	return settings.clientConfig()
}

func (c *config) clientConfig() (*fetcd.Config, error) {
	env := mods.ReadEnv()
	endpoints, username, password := c.endpoint(env)
	if err := env.Err(); err != nil {
		return nil, fmt.Errorf("etcd mod: %w", err)
	}
	if len(endpoints) == 0 {
		return nil, errors.New("etcd mod: config: etcd.endpoints is empty")
	}
	if (username == "") != (password == "") {
		return nil, errors.New("etcd mod: config: etcd.username and etcd.password must be set together (directly or through their _env keys)")
	}
	out := fetcd.DefaultConfig(endpoints)
	out.Username, out.Password = username, password
	return out, nil
}

func (m *EtcdMod) Provide(r *app.Registry) error {
	asm, err := etcddriver.Assemble(m.cfg)
	if err != nil {
		return err
	}
	m.asm = asm
	healthReg, ok := app.Lookup[*health.Registry](r, mods.ModHealth)
	if !ok || healthReg == nil {
		return errors.New("etcd mod: health registry not found")
	}
	healthReg.Register("etcd", health.CheckerFunc(func(ctx context.Context) health.Result {
		if m.asm == nil {
			return health.Result{Status: health.StatusFail, Message: "client not initialized"}
		}
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := m.asm.Ping(checkCtx); err != nil {
			return health.Result{Status: health.StatusFail, Message: "status failed", Err: err}
		}
		return health.Result{Status: health.StatusOK, Message: "connected"}
	}))

	return mods.RegisterAll(r,
		mods.Capability{Name: mods.ModEtcd, Value: fetcd.IEtcd(m.asm.Client)},
		mods.Capability{Name: mods.ModEtcdDiscov, Value: fetcd.IDiscovery(m.asm.Discovery)},
	)
}

// Start 连接并在 Discovery 里注册本进程（<service_prefix><server_type>/<sid>）。注册只做地址 / 元数据
// 发现，不是存活权威：“这个 sid 有没有进程在跑”以 App 单实例锁的 Live（app.ModSingleton）为准。
// Mod Start 在 App 拿到单实例锁之后，所以同一 sid 同一时刻只有一个进程注册。
func (m *EtcdMod) Start() error {
	if m == nil || m.asm == nil {
		return errors.New("etcd mod: not provided")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.asm.Start(ctx, m.serviceInfo); err != nil {
		return err
	}
	slog.Info("etcd mod: started", "endpoints", m.cfg.Endpoints)
	return nil
}

func (m *EtcdMod) Stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.StopWithContext(ctx); err != nil {
		slog.Warn("etcd mod: stop failed", "err", err)
	}
}

// etcdDeregisterTimeout 是停机时撤销发现注册最多等的时间。撤销只是尽力而为：没撤掉的租约在 ttl 后自行过期，
// 键随之消失。etcd 是最后停的 Mod，不加上限时它拿到停机预算剩下的全部时间（几十秒）；etcd 不可达时
// （单实例锁正是因此 fail-stop）进程会一直等到 etcd 恢复或预算耗尽才退出。
const etcdDeregisterTimeout = 5 * time.Second

func (m *EtcdMod) StopWithContext(ctx context.Context) error {
	if m == nil || m.asm == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, etcdDeregisterTimeout)
	defer cancel()
	err := m.asm.Close(ctx)
	slog.Info("etcd mod: stopped")
	return err
}
