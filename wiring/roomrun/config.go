package roomrun

import (
	"fmt"

	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
)

// Config 是部署声明的模式清单（通常在业务 Mod.Provide 中由本机配置和已审核内容构造）。
// 一个 mode 只能有一个后端，无默认后端。可只配置其中一种；未配置的服务不需要其依赖。
type Config struct {
	Physics []PhysicsConfig
	Relay   []RelayConfig
	FPS     []FPSDeployment
}

// Build 只做本地装配，不建房、不选 Relay、不读取账号。结果用 Register 登记到当前 App。
func (cfg Config) Build(b bus.IBus, managed ManagedLobby, accounts AccountResolver) (*Registry, error) {
	byMode := make(map[string]Backend, len(cfg.Physics)+len(cfg.Relay)+len(cfg.FPS))
	add := func(mode string, backend Backend, err error) error {
		if err != nil {
			return fmt.Errorf("roomrun mode %q: %w", mode, err)
		}
		if _, exists := byMode[mode]; exists {
			return fmt.Errorf("%w: duplicate mode %q", ErrInvalid, mode)
		}
		byMode[mode] = backend
		return nil
	}
	for _, c := range cfg.Physics {
		backend, err := NewPhysics(b, c)
		if err = add(c.Mode, backend, err); err != nil {
			return nil, err
		}
	}
	for _, c := range cfg.Relay {
		backend, err := NewRelay(managed, accounts, c)
		if err = add(c.Mode, backend, err); err != nil {
			return nil, err
		}
	}
	for _, d := range cfg.FPS {
		backend, err := NewFPS(d.Owner, d.Gates, d.Config)
		if err = add(d.Config.Mode, backend, err); err != nil {
			return nil, err
		}
	}
	return NewRegistry(byMode)
}
