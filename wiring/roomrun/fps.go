package roomrun

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

// ErrNodeCapacity 可用于把开房资源拒绝映射为稳定的业务码，无需引入具体 NATS 适配器。
var ErrNodeCapacity = managed.ErrNodeCapacity

// FPSConfig 是可信部署对一个 mode 的声明，不从客户端选择 owner、席位、地图或预算。
// Profile 是冻结协议目录的完整摘要，不是仅有组名。Owner 指向固定 SID 的控制客户端。
type FPSConfig struct {
	Mode, Profile                 string
	OwnerSID                      int32
	MinPlayers                    int
	SlotSeats                     map[int32]uint64
	Timeout, OpenWindow, Lifetime time.Duration
	Shots                         bool
	// MaxAdmissions 限制此 Game 进程中本模式尚未结束/到期的绑定入席账本，0 为 4096。
	MaxAdmissions int
}

// FPSGateControl 的 caller 是可信控制面，而不是外部 RS 入口。Install 重试返回原 tag；
// Revoke 对准 Grant 及其安装版本，连 Install 应答丢失/迟到也必须能撤销。真正断开的 Binding 等价于已撤销。
type FPSGateControl interface {
	InstallGrant(context.Context, gateway.ProcessIdentity, managed.Grant, string) (uint16, error)
	RevokeGrant(context.Context, gateway.ProcessIdentity, managed.Grant, string) error
}

// FPSDeployment 放入 Config.FPS；每种模式显式提供自己的 owner，未启用 FPS 的工程没有新依赖或后台任务。
type FPSDeployment struct {
	Config FPSConfig
	Owner  managed.Owner
	Gates  FPSGateControl
}

type FPS struct {
	cfg      FPSConfig
	configID string
	owner    managed.Owner
	gates    FPSGateControl
	mu       sync.Mutex
	entries  map[fpsEntryKey]*fpsEntry
}
type fpsEntryKey struct {
	run    string
	player int64
}
type fpsEntry struct {
	turn            chan struct{}
	until           int64
	grant           managed.Grant
	admission, from string
	retiring        bool
	seatEpoch       uint64
	binding         gateway.Binding
}
type fpsReceipt struct {
	Plan string
	Ref  managed.Ref
}

// 跨 mode 按 Game 进程分配：同一 Binding 只属于一次 Game incarnation，重启不接管旧绑定。
// 每个安装预留相邻撤销版本，迟到的旧撤销小于后续安装；不会把旧局的通知应用到新局。
var fpsControlVersion atomic.Uint64

func NewFPS(owner managed.Owner, gates FPSGateControl, c FPSConfig) (*FPS, error) {
	if c.MaxAdmissions == 0 {
		c.MaxAdmissions = 4096
	}
	if nilValue(owner) || nilValue(gates) || !modeKey.MatchString(c.Mode) || !strings.HasPrefix(c.Profile, sessroute.Group+"@") || len(c.Profile) != len(sessroute.Group)+65 || c.OwnerSID <= 0 || c.MinPlayers < 0 || c.MinPlayers > len(c.SlotSeats) || len(c.SlotSeats) == 0 || len(c.SlotSeats) > 100 || c.Timeout <= 0 || c.OpenWindow < time.Millisecond || c.Lifetime < time.Second || c.Lifetime > 24*time.Hour || c.Timeout >= c.Lifetime || c.OpenWindow >= c.Lifetime-c.Timeout || c.MaxAdmissions < 1 || c.MaxAdmissions > 1<<20 {
		return nil, ErrInvalid
	}
	seen := map[uint64]bool{}
	for slot, seat := range c.SlotSeats {
		if slot <= 0 || seat == 0 || seat > 100 || seen[seat] {
			return nil, ErrInvalid
		}
		seen[seat] = true
	}
	c.SlotSeats = maps.Clone(c.SlotSeats)
	raw, err := encode(c)
	if err != nil {
		return nil, err
	}
	return &FPS{cfg: c, configID: digest("fps/v1:" + raw), owner: owner, gates: gates, entries: make(map[fpsEntryKey]*fpsEntry)}, nil
}
func (b *FPS) Plan(ctx context.Context, req Request) (string, error) {
	req, err := canonical(req, b.cfg.Mode, b.cfg.MinPlayers)
	if err != nil {
		return "", err
	}
	for _, s := range req.Seats {
		if b.cfg.SlotSeats[s.Slot] == 0 {
			return "", ErrInvalid
		}
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	instance, err := b.owner.Describe(ctx)
	if err != nil {
		return "", err
	}
	if (gateway.ProcessIdentity{ServerID: b.cfg.OwnerSID, Incarnation: instance}).Validate() != nil {
		return "", ErrInvalid
	}
	return encode(savedPlan{Version: 1, Config: b.configID, Request: req, Created: time.Now().UnixNano(), OwnerSID: b.cfg.OwnerSID, Instance: instance})
}
func (b *FPS) spec(plan string) (savedPlan, managed.Spec, error) {
	p, err := readPlan(plan, b.configID, b.cfg.Mode, b.cfg.MinPlayers)
	s := managed.Spec{}
	if err != nil || p.OwnerSID != b.cfg.OwnerSID || len(p.Accounts) != 0 || (gateway.ProcessIdentity{ServerID: b.cfg.OwnerSID, Incarnation: p.Instance}).Validate() != nil {
		return p, s, ErrInvalid
	}
	s = managed.Spec{Instance: p.Instance, ID: runID(p.Request), Profile: b.cfg.Profile, CreateBeforeUnixMilli: p.until(b.cfg.OpenWindow).UnixMilli(), UntilUnixMilli: p.until(b.cfg.Lifetime).UnixMilli(), Seats: make(map[int64]uint64, len(p.Request.Seats))}
	for _, seat := range p.Request.Seats {
		v := b.cfg.SlotSeats[seat.Slot]
		if v == 0 {
			return p, s, ErrInvalid
		}
		s.Seats[seat.PlayerID] = v
	}
	return p, s, nil
}
func fpsRef(plan, receipt string, s managed.Spec) (managed.Ref, error) {
	var r fpsReceipt
	if len(receipt) > 1024 || json.Unmarshal([]byte(receipt), &r) != nil || r.Plan != digest(plan) || r.Ref.ID != s.ID || r.Ref.Epoch == 0 {
		return managed.Ref{}, ErrInvalid
	}
	return r.Ref, nil
}
func (b *FPS) Open(ctx context.Context, plan string) (string, error) {
	p, s, err := b.spec(plan)
	if err != nil {
		return "", err
	}
	ctx, cancel, err := p.openContext(ctx, b.cfg.Lifetime)
	if err != nil {
		return "", err
	}
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, b.cfg.Timeout)
	defer stop()
	r, err := b.owner.Open(ctx, s)
	if err != nil {
		return "", err
	}
	if r.ID != s.ID || r.Epoch == 0 {
		return "", ErrInvalid
	}
	return encode(fpsReceipt{digest(plan), r})
}

// Access 无完整 Binding 时绝不产生席位或裸 TCP 入场 token。
func (b *FPS) Access(context.Context, string, string, int64) (string, error) {
	return "", fmt.Errorf("%w: FPS needs bound RoomAccess", ErrInvalid)
}

func grantAdmission(g managed.Grant) string { return digest("admission/v1:" + g.GrantID)[:32] }
func (b *FPS) peer(g managed.Grant) gateway.ProcessIdentity {
	return gateway.ProcessIdentity{ServerID: b.cfg.OwnerSID, Incarnation: g.Instance}
}
func (b *FPS) entry(key fpsEntryKey, until int64, create bool) (*fpsEntry, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if e := b.entries[key]; e != nil {
		return e, nil
	}
	if !create {
		return nil, managed.ErrGrant
	}
	if len(b.entries) >= b.cfg.MaxAdmissions {
		now := time.Now().UnixMilli()
		for k, e := range b.entries {
			if e.until <= now {
				delete(b.entries, k)
			}
		}
		if len(b.entries) >= b.cfg.MaxAdmissions {
			return nil, managed.ErrBusy
		}
	}
	e := &fpsEntry{turn: make(chan struct{}, 1), until: until}
	b.entries[key] = e
	return e, nil
}
func (e *fpsEntry) lock(ctx context.Context) error {
	select {
	case e.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (e *fpsEntry) unlock() { <-e.turn }
func (b *FPS) revoke(ctx context.Context, g managed.Grant) error {
	// Gate 只有在核实该代际已撤销/不可能再安装时才返回成功。协议错误、
	// 版本冲突或网络结果未知都不在 Game 侧擅自翻译为“清理完成”。
	if err := b.gates.RevokeGrant(ctx, b.peer(g), g, grantAdmission(g)); err != nil {
		return err
	}
	err := b.owner.Revoke(ctx, g)
	if errors.Is(err, managed.ErrEnded) {
		return nil
	}
	return err
}

// AccessBinding 的账本只服务于同一 Game incarnation 的活连接。未获回执的 Prepare/Install 均保留完整意图；
// 重试原 grant 而不是另造一个。跨 Game 的 End 则从 owner 的 Freeze 清单回收，不依赖本地账本。
func (b *FPS) AccessBinding(ctx context.Context, plan, receipt string, a BoundAccess) (string, error) {
	p, s, err := b.spec(plan)
	if err != nil {
		return "", err
	}
	ref, err := fpsRef(plan, receipt, s)
	if err != nil {
		return "", err
	}
	if a.Binding.Validate() != nil || a.Round == 0 || a.SeatEpoch == 0 || a.Profile != b.cfg.Profile || len(a.ReplaceAdmission) > 64 {
		return "", ErrInvalid
	}
	seat := s.Seats[a.Binding.PlayerID]
	if seat == 0 {
		return "", ErrMember
	}
	ctx, cancel, err := p.openContext(ctx, b.cfg.Lifetime)
	if err != nil {
		return "", err
	}
	defer cancel()
	ctx, stop := context.WithTimeout(ctx, b.cfg.Timeout)
	defer stop()
	e, err := b.entry(fpsEntryKey{ref.ID, a.Binding.PlayerID}, s.UntilUnixMilli, true)
	if err != nil {
		return "", err
	}
	if err = e.lock(ctx); err != nil {
		return "", err
	}
	defer e.unlock()
	// RoomReconnect 在实体内换发更大的席位代际。迟到的旧 Access 即使已过第一次 Nest 校验，
	// 也不得抢回新绑定。断线通知未到时，在新绑定入席前先精确清理旧授权。
	if a.SeatEpoch < e.seatEpoch || (a.SeatEpoch == e.seatEpoch && e.binding != a.Binding) {
		return "", gateway.ErrBindingStale
	}
	if a.SeatEpoch > e.seatEpoch {
		if a.ReplaceAdmission != "" {
			return "", ErrInvalid
		}
		if e.grant.GrantID != "" {
			e.retiring = true
			if err = b.revoke(ctx, e.grant); err != nil {
				return "", err
			}
		}
		e.seatEpoch = a.SeatEpoch
		e.binding = a.Binding
		e.grant = managed.Grant{}
		e.admission = ""
		e.from = ""
		e.retiring = false
	}
	if a.ReplaceAdmission != "" && e.from != a.ReplaceAdmission {
		if e.grant.GrantID == "" || grantAdmission(e.grant) != a.ReplaceAdmission {
			return "", ErrInvalid
		}
		e.retiring = true
		if err = b.revoke(ctx, e.grant); err != nil {
			return "", err
		}
		e.grant = managed.Grant{}
		e.admission = ""
		e.from = a.ReplaceAdmission
		e.retiring = false
	}
	if e.retiring {
		return "", managed.ErrGrant
	}
	if e.grant.GrantID == "" {
		v := fpsControlVersion.Add(2)
		if v < 2 {
			return "", ErrInvalid
		}
		e.grant = managed.Grant{Instance: s.Instance, GrantID: rand.Text(), Group: sessroute.Group, Profile: b.cfg.Profile, Ref: ref, Binding: a.Binding, Seat: seat, Version: v, UntilUnixMilli: s.UntilUnixMilli, Shots: b.cfg.Shots}
		e.grant.AdmissionID = grantAdmission(e.grant)
	}
	g := e.grant
	w, err := b.owner.Prepare(ctx, g)
	if err != nil {
		return "", err
	}
	if w.Epoch != ref.Epoch || w.Seat != seat {
		return "", ErrInvalid
	}
	tag, err := b.gates.InstallGrant(ctx, b.peer(g), g, grantAdmission(g))
	if err != nil {
		return "", err
	}
	if tag == 0 || tag > 16383 {
		return "", ErrInvalid
	}
	if e.admission != "" {
		return e.admission, nil
	}
	frame := sessroute.FrameNormal
	if g.Shots {
		frame = sessroute.FrameShots
	}
	data, err := encode(sessroute.Admission{Group: g.Group, Profile: g.Profile, RouteTag: tag, AdmissionID: grantAdmission(g), Round: a.Round, Seat: seat, WorldEpoch: w.Epoch, LastAcceptedSeq: w.LastAcceptedSeq, FrameMode: frame})
	if err == nil {
		e.admission = data
	}
	return data, err
}
func (b *FPS) AbortAccess(ctx context.Context, plan, receipt string, a BoundAccess, data string) error {
	_, s, err := b.spec(plan)
	if err != nil {
		return err
	}
	r, err := fpsRef(plan, receipt, s)
	if err != nil {
		return err
	}
	e, err := b.entry(fpsEntryKey{r.ID, a.Binding.PlayerID}, 0, false)
	if errors.Is(err, managed.ErrGrant) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = e.lock(ctx); err != nil {
		return err
	}
	defer e.unlock()
	if e.binding != a.Binding || data == "" || data != e.admission {
		return nil
	}
	e.retiring = true
	return b.revoke(ctx, e.grant)
}
func (b *FPS) End(ctx context.Context, plan, receipt string) error {
	_, s, err := b.spec(plan)
	if err != nil {
		return err
	}
	var r managed.Ref
	if receipt != "" {
		r, err = fpsRef(plan, receipt, s)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, b.cfg.Timeout)
	defer cancel()
	grants, err := b.owner.Freeze(ctx, s, r)
	if err != nil {
		// 旧 owner 消失时仍可能有已安装的 Gate 授权。没有清单就保守等其绝对期限，不冒称已清理。
		if !(errors.Is(err, managed.ErrOwner) && time.Now().UnixMilli() >= s.UntilUnixMilli) {
			return err
		}
	} else {
		for _, g := range grants {
			if g.Instance != s.Instance || g.Ref.ID != s.ID || g.Group != sessroute.Group || g.Profile != b.cfg.Profile || s.Seats[g.Binding.PlayerID] != g.Seat || g.Seat == 0 {
				return ErrInvalid
			}
			if err = b.revoke(ctx, g); err != nil {
				return err
			}
		}
		if err = b.owner.End(ctx, s, r); err != nil {
			return err
		}
	}
	b.mu.Lock()
	for k := range b.entries {
		if k.run == s.ID {
			delete(b.entries, k)
		}
	}
	b.mu.Unlock()
	return nil
}

var _ BoundBackend = (*FPS)(nil)
