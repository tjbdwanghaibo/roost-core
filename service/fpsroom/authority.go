package fpsroom

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navasset"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navbake"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
)

// AuthorityConfig 描述一局，不包含 Unity 宿主、地图布局、外部玩家模拟器或 NPC 决策逻辑。
// Tokens 只绑定本局真人席；NPC 意图只能由可信 Before 在 owner 上提交。
// Before/After/Telemetry 不得阻塞 I/O、等待 Ticket 或跨线程保存 World。
// Navigation 由调用方持有，Serve 返回后再关闭；不能由客户端选择导航版本。
type AuthorityConfig struct {
	Level        *fpsarena.ImportedLevel
	Navigation   *navmanager.Manager
	Epoch        uint64
	Tokens       map[string]uint64 // 仅 TCP 模式，和 NativeSeats 二选一。
	NativeSeats  []uint64          // 原生可信会话专用；不建立任何 bearer token。
	AllowSprint  bool
	Start        <-chan struct{}
	Before       func(uint64, *fpsarena.World, *navmanager.Snapshot)
	After        func(fpsarena.Snapshot, *navmanager.Snapshot)
	Telemetry    *Telemetry
	QueueDepth   int
	WriteTimeout time.Duration
}

// NewAuthority 固定正式 FPS 接入的不可选规则：单写者 60 Hz、几何 Trace、
// 当前导航支撑约束、30 Hz 的按席位分档复制。入场前验证所有出生脚点；
// 坏导航不退化为无边界移动。兼容实验入口 New(Config) 不被改成这个档位。
func NewAuthority(c AuthorityConfig) (*Server, error) {
	if c.Level == nil || c.Navigation == nil || c.Navigation.Pin() == nil || c.Epoch == 0 {
		return nil, errors.New("fpsroom: authority requires an imported level, initialized navigation and nonzero epoch")
	}
	players, _ := c.Level.Roster()
	for _, id := range c.Tokens {
		if id == 0 || id > uint64(players) {
			return nil, errors.New("fpsroom: authority token must bind a playable seat, not a server NPC")
		}
	}
	for _, id := range c.NativeSeats {
		if id == 0 || id > uint64(players) {
			return nil, errors.New("fpsroom: native authority must bind a playable seat, not a server NPC")
		}
	}
	return New(Config{Scenario: fpsarena.Scenario{Imported: c.Level, Epoch: c.Epoch, TraceMode: "mesh", AllowSprint: c.AllowSprint}, Mode: fpsrep.TieredDelta, Tokens: c.Tokens, nativeSeats: c.NativeSeats, Start: c.Start, Telemetry: c.Telemetry, QueueDepth: c.QueueDepth, WriteTimeout: c.WriteTimeout, Navigation: &NavigationHooks{Manager: c.Navigation, RequireWalkSurface: true, Before: c.Before, After: c.After}})
}

// AuthorityMapConfig 接受 roost.navsource v1 碰撞源，以及下列两种导航输入之一：
// 已导出的 roost.navmesh v1（静态，仅加载），或本机可信 Recast helper 的绝对路径
// （从同一碰撞源生成，可局部重烘）。不能把可走面当作阻挡子弹的墙体。
type AuthorityMapConfig struct {
	Collision     io.Reader
	StaticMesh    io.Reader
	RecastHelper  string
	Players, NPCs []fpsarena.Vec3
	GateID        string
	Workers       navmanager.Options // 只指定 worker/队列与采样；初始源及 Bake 由构造函数设置。
}

// AuthorityMap 是每局的导航版本域。不要让两局独立开关门却共享一个 Manager。
type AuthorityMap struct {
	Level      *fpsarena.ImportedLevel
	Navigation *navmanager.Manager
	backend    navbake.Backend
	gate       *navbake.Object
}

func LoadAuthorityMap(ctx context.Context, c AuthorityMapConfig) (*AuthorityMap, error) {
	if ctx == nil || c.Collision == nil || ((c.StaticMesh != nil) == (c.RecastHelper != "")) || c.Workers.InitialBake != nil || c.Workers.InitialSource != nil {
		return nil, errors.New("fpsroom: supply collision and exactly one of static NavMesh or Recast helper, without another initial version")
	}
	if err := ctx.Err(); err != nil {
		return nil, context.Cause(ctx)
	}
	source, err := navbake.Read(c.Collision)
	if err != nil {
		return nil, fmt.Errorf("fpsroom: collision import: %w", err)
	}
	lev, err := fpsarena.NewAuthorityLevel(source, c.Players, c.NPCs, c.GateID)
	if err != nil {
		return nil, err
	}
	m := &AuthorityMap{Level: lev, backend: navbake.Backend{Executable: c.RecastHelper}}
	if gate, ok := source.Object(c.GateID); ok {
		m.gate = &gate
	}
	opts := c.Workers
	var mesh *navasset.Mesh
	if c.StaticMesh != nil {
		mesh, err = navasset.Load(c.StaticMesh)
	} else {
		opts.InitialBake, err = m.backend.Full(ctx, source)
	}
	if err != nil {
		return nil, fmt.Errorf("fpsroom: navigation import: %w", err)
	}
	if ctx.Err() != nil {
		return nil, context.Cause(ctx)
	}
	m.Navigation, err = navmanager.New(mesh, opts)
	if err != nil {
		return nil, err
	}
	return m, nil
}

// TryGateMesh 仅提交与原始可变门对应的导航编辑（非阻塞）。调用者仍须在 owner
// 用 SetImportedGate 判定物理开关；不让后台 worker 写 World。切图期间以本步
// 已发布走面与实时碰撞共同约束角色。受理不等于已发布：必须检查 Done，冲突不自动重放。
func (m *AuthorityMap) TryGateMesh(ctx context.Context, base *navmanager.Snapshot, closed bool) (navmanager.Ticket[navmanager.BuildResult], error) {
	if m == nil || m.Navigation == nil || m.backend.Executable == "" || m.gate == nil {
		return navmanager.Ticket[navmanager.BuildResult]{}, errors.New("fpsroom: gate rebake requires source-backed navigation with a gate")
	}
	return m.Navigation.TryRebuild(ctx, base, func(run context.Context, s *navmanager.Snapshot) (navmanager.Candidate, error) {
		b := s.Bake()
		if b == nil {
			return navmanager.Candidate{}, navmanager.ErrInvalidBake
		}
		source := b.Source()
		_, exists := source.Object(m.gate.ID)
		if exists == closed {
			return navmanager.Candidate{}, errors.New("fpsroom: requested gate navigation state already present")
		}
		var next *navbake.Object
		if closed {
			next = m.gate
		}
		op, err := source.Change(m.gate.ID, next)
		if err != nil {
			return navmanager.Candidate{}, err
		}
		updated, err := m.backend.Update(run, b, op)
		return navmanager.Candidate{Bake: updated}, err
	})
}

// Close 不关闭已启动的 Server；先取消并等待 Serve 返回，再回收本局 worker。
func (m *AuthorityMap) Close() {
	if m != nil && m.Navigation != nil {
		m.Navigation.Close()
	}
}
