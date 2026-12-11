package physicsroom

import (
	"context"
	"slices"
	"time"
)

func (s *Service) validatePlaySpec(spec Spec) error {
	if s.cfg.OpenPlay == nil || len(spec.Play) > 128 || len(spec.Seats) == 0 ||
		len(spec.Bodies) != 0 || len(spec.Motions) != 0 || len(spec.Joints) != 0 || len(spec.Rigs) != 0 ||
		len(spec.Players) != 0 || len(spec.Regions) != 0 || len(spec.Spawns) != 0 || spec.DefaultSpawn != "" || len(spec.Flow) != 0 {
		return ErrRequestInvalid
	}
	if len(spec.Seats) > s.cfg.MaxPlayers {
		return ErrCapacity
	}
	used := make(map[uint64]bool, len(spec.Seats))
	for player, seat := range spec.Seats {
		if player == 0 || seat == 0 || used[seat] {
			return ErrRequestInvalid
		}
		used[seat] = true
	}
	return nil
}

func (s *Service) openPlay(r *room) error {
	world, err := s.cfg.OpenPlay(r.spec.Play)
	if err != nil {
		return err
	}
	if world == nil {
		return ErrRequestInvalid
	}
	interval := world.Interval()
	if interval <= 0 {
		world.Close()
		return ErrRequestInvalid
	}
	if checker, ok := world.(interface{ ValidSeat(uint64) bool }); ok {
		for _, seat := range r.spec.Seats {
			if !checker.ValidSeat(seat) {
				world.Close()
				return ErrRequestInvalid
			}
		}
	}
	r.play, r.interval = world, interval
	return nil
}

func (s *Service) runPlay(ctx context.Context, r *room) error {
	steps := time.NewTicker(r.interval)
	defer steps.Stop()
	// 步长比租期更长的玩法，也不能让断线席位等下一次 Step 才释放。
	var sweep <-chan time.Time
	if r.interval > s.cfg.MemberTTL {
		t := time.NewTicker(s.cfg.MemberTTL)
		defer t.Stop()
		sweep = t.C
	}
	for {
		step := false
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-steps.C:
			step = true
		case <-sweep:
		}
		r.mu.Lock()
		err := ctx.Err()
		if err == nil {
			now := time.Now()
			for _, v := range r.members {
				s.expireMember(r, v, now)
			}
			if step {
				err = r.play.Step(now)
				if err != nil {
					r.stopped.Store(true) // 不发布失败步的部分状态。
				}
			}
		}
		r.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

func (s *Service) planPlayFrame(r *room, v *memberState) error {
	payload, err := r.play.Frame(v.body)
	if err != nil {
		return err
	}
	if len(payload) > s.cfg.MaxFrameBytes {
		return ErrCapacity
	}
	if len(payload) == 0 { // 空载荷是 Poll 的“尚未到下一帧”信号，不能用来交付基线。
		return ErrRequestInvalid
	}
	// 玩法可在 Step/Frame 时复用输出缓冲；未 ACK 的成员保有自己的冻结副本。
	v.pendingPayload = slices.Clone(payload)
	return nil
}
