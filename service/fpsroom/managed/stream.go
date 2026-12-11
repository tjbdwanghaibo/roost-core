package managed

import (
	"context"
	"time"

	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
)

// 一条预留最多一个 worker；保留、等待 Ready、编码、实际推送串行复用它。
// 退役条目仍在 Freeze 清单，直到可信 Game 确认 Gate 已清理再 Revoke。
type lease struct {
	g                                   Grant
	ctx                                 context.Context
	cancel                              context.CancelFunc
	prepared, ready, done               chan struct{}
	welcome                             fpsroom.Welcome
	seat                                *fpsroom.NativeSeat
	started, baseline, retired, revoked bool
}

func (h *Host) Prepare(ctx context.Context, g Grant) (fpsroom.Welcome, error) {
	var zero fpsroom.Welcome
	if err := req(ctx); err != nil {
		return zero, err
	}
	if err := h.check(g); err != nil {
		return zero, err
	}
	h.mu.Lock()
	now := time.Now().UnixMilli()
	h.collect(now)
	r, err := h.lookup(g)
	if err != nil {
		h.mu.Unlock()
		return zero, err
	}
	if r.frozen || r.world == nil {
		h.mu.Unlock()
		return zero, ErrEnded
	}
	if now >= g.UntilUnixMilli {
		h.mu.Unlock()
		return zero, ErrExpired
	}
	l := r.leases[g.GrantID]
	if l != nil {
		if l.g != g || l.revoked || l.retired || h.high[g.Binding].version > g.Version {
			h.mu.Unlock()
			return zero, ErrGrant
		}
	} else {
		old, exists := h.high[g.Binding]
		if exists && old.version >= g.Version {
			h.mu.Unlock()
			return zero, ErrGrant
		}
		if h.leases >= h.cfg.MaxGrants || !exists && len(h.high) >= h.cfg.MaxGrants {
			h.mu.Unlock()
			return zero, ErrBusy
		}
		// 必须先确认撤销旧席，包括断线后仍有未知 Gate 安装的席。拒绝同时持有、隐式顶替。
		for _, world := range h.runs {
			for _, v := range world.leases {
				if v.g.GrantID == g.GrantID || !v.revoked && (world == r && v.g.Seat == g.Seat || v.g.Binding == g.Binding) {
					h.mu.Unlock()
					return zero, ErrGrant
				}
			}
		}
		life, cancel := context.WithDeadline(r.ctx, time.UnixMilli(g.UntilUnixMilli))
		l = &lease{g: g, ctx: life, cancel: cancel, prepared: make(chan struct{}), ready: make(chan struct{}), done: make(chan struct{})}
		r.leases[g.GrantID] = l
		h.leases++
		r.wg.Add(1)
		world := r.world
		if err = h.pool.TryGo(job(func() { h.serveLease(r, l, world) }), execute); err != nil {
			r.wg.Done()
			cancel()
			delete(r.leases, g.GrantID)
			h.leases--
			h.mu.Unlock()
			return zero, err
		}
		h.mark(g)
	}
	h.mu.Unlock()
	if err = wait(ctx, l.prepared); err != nil {
		return zero, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.frozen || l.revoked || l.retired || l.seat == nil || l.ctx.Err() != nil {
		return zero, ErrGrant
	}
	return l.welcome, ctx.Err()
}
func (h *Host) serveLease(r *run, l *lease, w *fpsroom.NativeWorld) {
	var seat *fpsroom.NativeSeat
	var ok bool
	defer r.wg.Done()
	defer func() {
		if seat != nil {
			seat.Close()
		}
		h.mu.Lock()
		if !r.frozen && !l.revoked && l.ctx.Err() == nil {
			h.streamFailures.Add(1)
		}
		l.retired = true
		l.seat = nil
		l.cancel()
		if !ok {
			close(l.prepared)
		}
		close(l.done)
		h.mu.Unlock()
	}()
	var welcome fpsroom.Welcome
	var err error
	seat, welcome, err = w.Reserve(l.ctx, l.g.Seat, l.g.Shots)
	if err != nil {
		return
	}
	h.mu.Lock()
	if r.frozen || l.revoked || l.ctx.Err() != nil {
		h.mu.Unlock()
		return
	}
	l.seat = seat
	l.welcome = welcome
	close(l.prepared)
	ok = true
	h.mu.Unlock()
	select {
	case <-l.ctx.Done():
		return
	case <-l.ready:
	}
	var seq uint64
	_ = seat.Stream(func(life context.Context, body []byte) error {
		h.mu.Lock()
		if r.frozen || l.revoked || life.Err() != nil || time.Now().UnixMilli() >= l.g.UntilUnixMilli {
			h.mu.Unlock()
			return ErrGrant
		}
		seq++
		l.baseline = true
		h.mu.Unlock()
		// 不持任何 owner 锁做 I/O。Fence 后仍在途的回调绑定旧 Grant，Gate 要二次核对。
		ctx, cancel := context.WithTimeout(life, h.cfg.PushTimeout)
		defer cancel()
		err := h.cfg.Push(ctx, Frame{Grant: l.g, Seq: seq, Baseline: seq == 1, Body: body})
		if err == nil {
			err = ctx.Err()
		}
		if err == nil {
			h.framesPushed.Add(1)
		}
		return err
	})
}
func (h *Host) stream(g Grant) (*lease, error) {
	r, err := h.lookup(g)
	if err != nil {
		return nil, err
	}
	if r.frozen {
		return nil, ErrEnded
	}
	if time.Now().UnixMilli() >= g.UntilUnixMilli {
		return nil, ErrExpired
	}
	l := r.leases[g.GrantID]
	if l == nil || l.g != g || l.revoked || l.retired || l.seat == nil || l.ctx.Err() != nil {
		return nil, ErrGrant
	}
	return l, nil
}
func (h *Host) Ready(ctx context.Context, g Grant) error {
	if err := req(ctx); err != nil {
		return err
	}
	if err := h.check(g); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	l, err := h.stream(g)
	if err != nil {
		return err
	}
	if !l.started {
		close(l.ready)
		l.started = true
	}
	return nil
}
func (h *Host) Input(ctx context.Context, g Grant, body []byte) error {
	if err := req(ctx); err != nil {
		return err
	}
	if err := h.check(g); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	l, err := h.stream(g)
	if err != nil {
		return err
	}
	if !l.baseline {
		return ErrGrant
	}
	return l.seat.Input(body)
}

// Revoke 精确撤销同一不可变授权。若它先于 Prepare 到达，同一版本不能复活。
// 对已存在的预留，调用方作此确认前必须先向 Gate 撤销，不能把应答未知当成功。
func (h *Host) Revoke(ctx context.Context, g Grant) error {
	if err := req(ctx); err != nil {
		return err
	}
	if err := h.check(g); err != nil {
		return err
	}
	h.mu.Lock()
	now := time.Now().UnixMilli()
	h.collect(now)
	r, err := h.lookup(g)
	if err != nil {
		h.mu.Unlock()
		return err
	}
	l := r.leases[g.GrantID]
	if l == nil {
		defer h.mu.Unlock()
		if r.frozen || now >= g.UntilUnixMilli {
			return nil
		}
		old, exists := h.high[g.Binding]
		if exists && old.version >= g.Version {
			if old.grant == g {
				return nil
			}
			return ErrGrant
		}
		if h.leases >= h.cfg.MaxGrants || !exists && len(h.high) >= h.cfg.MaxGrants {
			return ErrBusy
		}
		for _, world := range h.runs {
			if world.leases[g.GrantID] != nil {
				return ErrGrant
			}
		}
		r.leases[g.GrantID] = &lease{g: g, revoked: true, retired: true}
		h.leases++
		h.mark(g)
		return nil
	}
	if l.g != g {
		h.mu.Unlock()
		return ErrGrant
	}
	l.revoked = true
	if l.cancel != nil {
		l.cancel()
	}
	if l.seat != nil {
		l.seat.Close()
	}
	done := l.done
	h.mu.Unlock()
	if done != nil {
		return wait(ctx, done)
	}
	return nil
}
