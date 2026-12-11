package fpsroute

import "encoding/json"

// 冷控制不能借用数据额度，也不能在调用方超时后立即复用已发请求的信用。
// 每对端与节点同时限制：每边 24 个普通 + 8 个回收信用，节点的 32 个
// 活跃等待槽中至少给回收留 8 个。独立额度不代表独立的 broker/连接服务时间。
const capCleanupSlots = maxCtl / 4

type controlCredit struct {
	id                      uint64
	peer                    Peer
	op                      method
	until                   int64
	cleanup, value, waiting bool
}
type controlUsage struct{ normal, cleanup int }

func cleanupCall(m method) bool {
	switch m {
	case freeze, end, revoke, uninstall, capDropGate:
		return true
	}
	return false
}

func (c *capacityLedger) takeControl(dst Peer, p packet, value bool) (*controlCredit, error) {
	u := c.controlEdges[dst]
	cleanup := cleanupCall(p.op)
	if cleanup {
		if u.cleanup >= capCleanupSlots {
			return nil, ErrCapacity
		}
		u.cleanup++
	} else {
		if u.normal >= maxCtl-capCleanupSlots || c.normalWait >= maxCtl-capCleanupSlots {
			return nil, ErrCapacity
		}
		u.normal++
		c.normalWait++
	}
	x := &controlCredit{id: p.id, peer: dst, op: p.op, until: p.until, cleanup: cleanup, value: value, waiting: true}
	c.control[p.id] = x
	c.controlEdges[dst] = u
	return x, nil
}

func (c *capacityLedger) settleControl(x *controlCredit) {
	delete(c.control, x.id)
	u := c.controlEdges[x.peer]
	if x.cleanup {
		u.cleanup--
	} else {
		u.normal--
	}
	c.controlEdges[x.peer] = u
	if !x.waiting {
		c.controlDebt--
	}
}

func (c *capacityLedger) finishControl(x *controlCredit, attempted bool) {
	x.waiting = false
	if !x.cleanup {
		c.normalWait--
	}
	if c.control[x.id] != nil {
		c.controlDebt++
		if !attempted {
			c.settleControl(x)
		}
	}
}

func (c *capacityLedger) controlACK(l permission, p packet) bool {
	x := c.control[p.id]
	if l.ch != "ackc" || x == nil || p.op != x.op || p.until != x.until || l.src != x.peer || int(p.code) >= len(codes) || len(p.body) != 0 {
		c.invalidACK++
		return false
	}
	// An error/no-value ACK has no metadata; a successful value ACK must carry
	// a JSON value. Match before releasing its physical credit, even if late.
	if p.code == 0 && x.value {
		if !json.Valid(p.meta) {
			c.invalidACK++
			return false
		}
	} else if len(p.meta) != 0 {
		c.invalidACK++
		return false
	}
	if !x.waiting {
		c.late++
	}
	c.settleControl(x)
	return true
}
