// Package roomrun 把已提交的业务开局接到部署登记的后端。这里不管理业务房间、认证、事务或客户端协议。
package roomrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
)

const Capability = "roomrun.backends"

// Slot 是从 1 起算的稳定业务席号，不是 PlayerID、账号号或刚体号。
type Seat struct {
	PlayerID int64
	Slot     int32
}

// Key 必须是服务端分配的、全部署唯一且不复用的局标识（不是可复用的房间号）。
type Request struct {
	Key, Mode string
	HostID    int64
	Seats     []Seat
}

// Backend 的 plan/receipt 是仅供服务端持久化的私有数据，不能接受客户端回传。
// Plan 只读；必须先提交一个胜出的计划才能 Open。Access 只取本次认证玩家的入场信息，不能广播或持久化。
// End 允许 receipt 为空（Create 的回包丢失）。任何错误都不代表已清理，可用原计划重试。
type Backend interface {
	Plan(context.Context, Request) (string, error)
	Open(context.Context, string) (string, error)
	Access(context.Context, string, string, int64) (string, error)
	End(context.Context, string, string) error
}

var (
	ErrInvalid = errors.New("roomrun: invalid configuration, request or saved run")
	ErrMember  = errors.New("roomrun: not a member of this run")
	ErrExpired = errors.New("roomrun: run operation window expired")
	ErrOwner   = errors.New("roomrun: owner incarnation changed")
	modeKey    = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]{0,63}$`)
)

// Registry 在本 App 实例内只读；不会在进程级覆盖其他 Game 的配置。
type Registry struct{ byMode map[string]Backend }

func NewRegistry(backends map[string]Backend) (*Registry, error) {
	r := &Registry{byMode: make(map[string]Backend, len(backends))}
	for mode, b := range backends {
		if !modeKey.MatchString(mode) || nilValue(b) {
			return nil, fmt.Errorf("%w: backend for %q", ErrInvalid, mode)
		}
		r.byMode[mode] = b
	}
	return r, nil
}

func (r *Registry) Lookup(mode string) (Backend, bool) {
	if r == nil {
		return nil, false
	}
	b, ok := r.byMode[mode]
	return b, ok
}

// Register 供业务 Mod.Provide 调用；重复提供能力由 app.Registry 拒绝。
func (r *Registry) Register(capabilities *app.Registry) error {
	if r == nil || capabilities == nil {
		return ErrInvalid
	}
	return capabilities.Register(Capability, r)
}

func nilValue(x any) bool {
	if x == nil {
		return true
	}
	v := reflect.ValueOf(x)
	switch v.Kind() {
	case reflect.Ptr, reflect.Func, reflect.Interface, reflect.Map, reflect.Slice, reflect.Chan:
		return v.IsNil()
	}
	return false
}

func canonical(req Request, mode string, minPlayers int) (Request, error) {
	if req.Mode != mode || len(req.Key) == 0 || len(req.Key) > 256 || strings.TrimSpace(req.Key) != req.Key || !utf8.ValidString(req.Key) || req.HostID <= 0 || len(req.Seats) < max(1, minPlayers) || len(req.Seats) > 1024 {
		return Request{}, ErrInvalid
	}
	players := make(map[int64]bool, len(req.Seats))
	req.Seats = slices.Clone(req.Seats)
	slices.SortFunc(req.Seats, func(a, b Seat) int {
		if a.Slot < b.Slot {
			return -1
		}
		if a.Slot > b.Slot {
			return 1
		}
		return 0
	})
	for i, s := range req.Seats {
		if s.PlayerID <= 0 || s.Slot <= 0 || players[s.PlayerID] || i > 0 && req.Seats[i-1].Slot == s.Slot {
			return Request{}, ErrInvalid
		}
		players[s.PlayerID] = true
	}
	if !players[req.HostID] {
		return Request{}, ErrInvalid
	}
	return req, nil
}

func member(req Request, player int64) (Seat, bool) {
	for _, s := range req.Seats {
		if s.PlayerID == player {
			return s, true
		}
	}
	return Seat{}, false
}

func digest(raw string) string {
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

// 隔离普通房号空间；ID 只从服务端 run key 与 mode 得到，不从玩家可指定的 owner、路径或地址得到。
func runID(req Request) string { return "run-" + digest(req.Mode + "\x00" + req.Key)[:32] }

func encode(v any) (string, error) { raw, err := json.Marshal(v); return string(raw), err }

// savedPlan 只解码由本业务从私有持久记录读出的值。SHA 用来识别配置漂移及意外串局，不是签名。
type savedPlan struct {
	Version  int
	Config   string
	Request  Request
	Created  int64    // Unix 纳秒，调用方各 Game 使用同步的系统时钟
	OwnerSID int32    `json:",omitempty"`
	Instance string   `json:",omitempty"`
	Accounts []string `json:",omitempty"` // 与按 Slot 排序的 Seats 一一对应；没有票据
}

func readPlan(raw, config, mode string, minPlayers int) (savedPlan, error) {
	var p savedPlan
	if len(raw) > 1<<20 || json.Unmarshal([]byte(raw), &p) != nil || p.Version != 1 || p.Created <= 0 || p.Config != config {
		return p, ErrInvalid
	}
	req, err := canonical(p.Request, mode, minPlayers)
	if err != nil || !slices.Equal(req.Seats, p.Request.Seats) {
		return p, ErrInvalid
	}
	return p, nil
}

func (p savedPlan) until(window time.Duration) time.Time { return time.Unix(0, p.Created).Add(window) }

// openContext 不允许晚到的重试获得新的时间预算，已过绝对窗口则连 RPC 也不发。
func (p savedPlan) openContext(ctx context.Context, window time.Duration) (context.Context, context.CancelFunc, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	until := p.until(window)
	if !time.Now().Before(until) {
		return nil, nil, ErrExpired
	}
	ctx, cancel := context.WithDeadline(ctx, until)
	return ctx, cancel, nil
}
