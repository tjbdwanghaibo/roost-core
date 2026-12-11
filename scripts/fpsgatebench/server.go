package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/infra/network/nats/driver"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
)

const (
	serverAccessID  = 10400
	serverRoomID    = 74001
	serverRound     = 1
	serverSeatEpoch = 1
)

// 只有 Gate ↔ Game 的绑定/固定 RPC 用这个独立的临时 loopback broker；
// 所有 FPS 控制与数据都由 cfg.Node 的角色鉴权连接承载。
func serverRaw(cfg benchConfig, role fpsroute.Role, ch gateway.Config) (fnats.RawClient, func(), error) {
	u, err := url.Parse(cfg.RawURL)
	if err != nil || strings.Contains(cfg.RawURL, ",") || u.Scheme != "nats" || !net.ParseIP(u.Hostname()).IsLoopback() || u.Port() == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, nil, errors.New("private loopback Gate/Game NATS URL required")
	}
	prefix, err := gateway.InboxPrefix(ch.Namespace, string(role), cfg.Peer(role))
	if err != nil {
		return nil, nil, err
	}
	c, err := driver.NewClient(fnats.DefaultConfig(cfg.RawURL), driver.ClientOptions{IgnoreDiscoveredServers: true, ReconnectBufferBytes: -1})
	if err != nil {
		return nil, nil, err
	}
	raw, err := c.ForInbox(prefix)
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return raw, c.Close, nil
}

func serverAuth(cfg benchConfig) (gateway.Authenticator, error) {
	if cfg.Players < 1 || cfg.Players > 100 || len(cfg.Tickets) != cfg.Players*cfg.roomCount() {
		return nil, errors.New("invalid frozen roster")
	}
	byTicket := make(map[string]gateway.Principal, len(cfg.Tickets))
	for i, t := range cfg.Tickets {
		if _, dup := byTicket[t]; dup || t == "" {
			return nil, errors.New("empty or duplicate roster ticket")
		}
		byTicket[t] = gateway.Principal{PlayerID: int64(i + 1), ServerID: cfg.Peer(fpsroute.Game).ServerID, SessionID: fmt.Sprintf("bench-seat-%d", i+1)}
	}
	return gateway.AuthenticatorFunc(func(ctx context.Context, t string, _ net.Addr) (gateway.Principal, error) {
		if err := ctx.Err(); err != nil {
			return gateway.Principal{}, err
		}
		p, ok := byTicket[t]
		if !ok {
			return gateway.Principal{}, gateway.ErrUnauthenticated
		}
		return p, nil
	}), nil
}

func serverPeers(cfg benchConfig) func(context.Context, string, gateway.ProcessIdentity) (bool, error) {
	return func(_ context.Context, role string, p gateway.ProcessIdentity) (bool, error) {
		r := fpsroute.Role(role)
		return (r == fpsroute.Gate || r == fpsroute.Game) && p == cfg.Peer(r), nil
	}
}

func serverStop(label string, f func(context.Context) error, ret *error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := f(ctx); err != nil {
		*ret = errors.Join(*ret, fmt.Errorf("%s: %w", label, err))
	}
}

func serverFlush(ctx context.Context, raw fnats.RawClient, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return raw.FlushContext(ctx)
}

func serverResult(cfg benchConfig, name string, data map[string]any, ret *error) {
	if *ret != nil {
		data["error"] = (*ret).Error()
	}
	if err := cfg.Publish(name, data); err != nil {
		*ret = errors.Join(*ret, fmt.Errorf("publish %s: %w", name, err))
	}
}

// 有限的、可分开统计的错误标签；不序列化账号、绑定或票据。
func serverFailure(err error) string {
	for _, e := range []error{fpsroute.ErrCapacity, context.Canceled, context.DeadlineExceeded, fpsroute.ErrBusy, fpsroute.ErrClosed, fpsroute.ErrDenied, fpsroute.ErrWire, fpsroute.ErrRemote, managed.ErrBusy, managed.ErrGrant, managed.ErrInvalid, managed.ErrOwner, managed.ErrExpired, managed.ErrEnded, managed.ErrMember, managed.ErrClosed, gateway.ErrRouteFencePending, gateway.ErrRouteUnsupported, gateway.ErrAdmissionFull, gateway.ErrDraining, gateway.ErrBindingStale, gateway.ErrInvalidRequest, gateway.ErrUnauthenticated} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return fmt.Sprintf("other:%T", err)
}

type serverFailures struct {
	mu     sync.Mutex
	counts map[string]uint64
}

func (f *serverFailures) add(label string, err error) {
	if err == nil {
		return
	}
	k := label + ": " + serverFailure(err)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.counts == nil {
		f.counts = make(map[string]uint64)
	}
	f.counts[k]++
}
func (f *serverFailures) snapshot() map[string]uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	m := map[string]uint64{}
	maps.Copy(m, f.counts)
	return m
}

// 核心现有指标同时覆盖进入 Forward wrapper 以前的拒绝、writer 过期等。
func serverChannelCounters(role string) map[string]int64 {
	out := map[string]int64{}
	for _, m := range metrics.Snapshot() {
		if m.Labels["role"] != role || (m.Name != "gate.channel.result_total" && m.Name != "gate.channel.failure_total") {
			continue
		}
		key := m.Name + ":" + m.Labels["phase"]
		if r := m.Labels["result"]; r != "" {
			key += ":" + r
		}
		out[key] = m.Value
	}
	return out
}

// 一次统计对应真实一次调用；不重试、排队、限流，也不更改错误返回。
type serverCalls struct{ calls, failed, active, peak atomic.Int64 }

func (s *serverCalls) enter() {
	s.calls.Add(1)
	n := s.active.Add(1)
	for top := s.peak.Load(); n > top; top = s.peak.Load() {
		if s.peak.CompareAndSwap(top, n) {
			break
		}
	}
}
func (s *serverCalls) leave(err error) {
	s.active.Add(-1)
	if err != nil {
		s.failed.Add(1)
	}
}
func (s *serverCalls) snapshot() map[string]int64 {
	return map[string]int64{"calls": s.calls.Load(), "failed": s.failed.Load(), "active": s.active.Load(), "peak": s.peak.Load()}
}
