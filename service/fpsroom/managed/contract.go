// Package managed 托管多局 FPS 权威世界。接口只对经认证的服务适配器开放，
// 不向玩家暴露监听地址、token 或可选择的后端。
package managed

import (
	"context"
	"errors"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
)

// Spec 固定 owner 进程、业务局键、部署档案、不可滑动的绝对期限及真人名单。
type Spec struct {
	Instance, ID, Profile                 string
	Seats                                 map[int64]uint64
	CreateBeforeUnixMilli, UntilUnixMilli int64
}
type Ref struct {
	ID    string
	Epoch uint64
}

// Grant 是内部不可变路由句柄；安全适配器必须另外验证 RPC 来源。Version 在同一
// Binding/Group 上递增；同 Grant 的数据、回调和撤销必须始终携带完整原句柄。
type Grant struct {
	Instance, GrantID, AdmissionID, Group, Profile string
	Ref                                            Ref
	Binding                                        gateway.Binding
	Seat, Version                                  uint64
	UntilUnixMilli                                 int64
	Shots                                          bool
}

type Frame struct {
	Grant    Grant
	Seq      uint64
	Baseline bool
	Body     []byte
}

// Freeze 设置不可逆的 Ending 栅栏再返回所有未确认 Gate 撤销的预留；对外部
// Gate 安装结果未知的项也在其中。先确认 Gate 撤销，再 Revoke 删除清单项，
// 全部成功才 End。Ref{} 处理未知 Open：即使尚未创建也须挡迟到创建。
type Owner interface {
	Describe(context.Context) (string, error)
	Open(context.Context, Spec) (Ref, error)
	SeatGrant(context.Context, Spec, Ref, int64) (Grant, bool, error)
	Prepare(context.Context, Grant) (fpsroom.Welcome, error)
	Freeze(context.Context, Spec, Ref) ([]Grant, error)
	Revoke(context.Context, Grant) error
	End(context.Context, Spec, Ref) error
	Ready(context.Context, Grant) error
	Input(context.Context, Grant, []byte) error
}

// Config 的 LoadMap 每次创建本局独占地图（包括导航 manager；由 Host 关闭）。
// Push 必须在 ctx 结束时解阻塞，只推给 Grant.Binding.Gate。推送失败终止本流，
// 不重放或跳增量。Instance 不填则随机生成；手工传值必须为此次进程独有。
type Config struct {
	Instance, Profile              string
	MaxRuns, MaxRecords, MaxGrants int
	PushTimeout                    time.Duration
	LoadMap                        func(context.Context, Spec) (*fpsroom.AuthorityMap, error)
	Push                           func(context.Context, Frame) error
	AllowSprint                    bool
	// Simulation is trusted, process-local wiring, never an RPC field. Nil keeps the
	// ordinary native authority path unchanged. Each run gets its own hooks and lifetime.
	Simulation func(context.Context, Spec, *fpsroom.AuthorityMap) SimulationHooks
}

var (
	ErrInvalid = errors.New("managed FPS: invalid request or conflicting specification")
	ErrOwner   = errors.New("managed FPS: different owner incarnation")
	ErrExpired = errors.New("managed FPS: operation expired")
	ErrEnded   = errors.New("managed FPS: run ended or missing")
	ErrMember  = errors.New("managed FPS: player not in frozen roster")
	ErrBusy    = errors.New("managed FPS: capacity exhausted or cleanup pending")
	// ErrNodeCapacity 是可选分布式预算的确定性拒绝；不同于 RPC 超时/结果未知。
	ErrNodeCapacity = errors.New("fpsroute: capacity not available")
	ErrClosed       = errors.New("managed FPS: owner is shutting down")
	ErrGrant        = errors.New("managed FPS: inactive or conflicting grant")
)
