package dualconn

import (
	"context"
	"net"
	"time"
)

// 仅在已验证 UDP、且备用 TCP 的 Confirm 尚未发出时登记。网络恢复后可补齐备用路径，
// 业务 UDP 不等拨号；存在确认歧义时必须用下一代主路径重新建链。
type roamStandbyRepair struct {
	generation uint64
	after      time.Time
	delay      time.Duration
	attempt    func(context.Context) bool
}

func (c *Conn) scheduleRoamStandby(serial chan struct{}, address string, local *net.UDPAddr, generation uint64, limit time.Duration) {
	task := &roamStandbyRepair{generation: generation, after: time.Now().Add(time.Second), delay: time.Second}
	task.attempt = func(ctx context.Context) bool {
		ctx, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		select {
		case serial <- struct{}{}:
			defer func() { <-serial }()
		case <-ctx.Done():
			return true
		}
		s := c.Stats()
		if s.PathGeneration != generation || s.Active != UDP {
			return false
		}
		retry, err := c.dialRoamTCP(ctx, address, local, generation, standbyRole)
		return err != nil && retry
	}
	c.roam.repair.Store(task)
}

// 只能由 Session.run 调用。健康链路只读一个空指针，重试协程沿用 Session 的关闭与回收边界。
func (c *Conn) repairRoamStandby(now time.Time) {
	r := c.roam
	task := r.repair.Load()
	if task == nil || now.Before(task.after) || !r.repair.CompareAndSwap(task, nil) {
		return
	}
	if c.active != UDP || c.pathGeneration != task.generation || c.standbyAttached {
		return
	}
	c.workers.Go(func() {
		if !task.attempt(c.recovery.lifetime) || c.recovery.lifetime.Err() != nil {
			return
		}
		next := *task
		next.delay = min(2*task.delay, 8*time.Second)
		next.after = time.Now().Add(next.delay)
		r.repair.CompareAndSwap(nil, &next)
	})
}
