package relay

import (
	"sync"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 整个 FC1 房的普通 FIFO 另有硬顶。按收件人逐份计费，即使某个不可变 RS 在内存中共享。
// 取队列不是释放额度：writer 已拿走、还在等 socket 的批仍计费。关房/换任不能替老 writer 清账。
const frameRoomQueueBytes = 8 << 20
const frameRoomQueueFrames = 32 << 10

type frameQueueBudget struct {
	mu            sync.Mutex
	frames, bytes int
	members       map[*conn]struct{} // 绑定到本房额度、writer 还没退出的连接；额度满时从中挑让位者
}
type frameQueueCharge struct {
	room          *frameQueueBudget
	frames, bytes int
}

func (c *conn) bindFrameQueue(b *frameQueueBudget) {
	c.mu.Lock()
	c.fc.charge.room = b
	c.mu.Unlock()
	b.mu.Lock()
	if b.members == nil {
		b.members = make(map[*conn]struct{})
	}
	b.members[c] = struct{}{}
	b.mu.Unlock()
}

// frameQueueShareLocked 是本连接尚未交给 writer 的占用，按字节与帧数两维里较满的一维折算，便于跨连接比较。
func (c *conn) frameQueueShareLocked() int64 {
	q := c.fc.charge
	return max(int64(q.bytes)*frameRoomQueueFrames, int64(q.frames)*frameRoomQueueBytes)
}

// evictLargerFrameQueueHolder 决定全房额度占满时谁让位：断开同房里占用比请求者多的最大持有者，
// 同步归还它还没交给 writer 的额度，请求者随后重试入队。没有比请求者占得多的连接时返回 false，
// 请求者自己就是最慢的那个，按慢消费者处理。这样几个卡住的成员占满额度时，断开的是卡住的成员，
// 而不是此刻碰上额度、自己队列为空的健康成员。
//
// 调用方不得持有任何 conn.mu。入队只在房间锁下或无锁时发生，这里同一时刻只持有一把 conn.mu，
// 房间锁 → conn.mu → 额度锁的顺序不变。让位者已交给 writer 的在途批仍计费，
// 它的 writer 因 socket 关闭返回时才归还。
func (c *conn) evictLargerFrameQueueHolder() bool {
	c.mu.Lock()
	var b *frameQueueBudget
	var own int64
	if c.fc != nil && c.fc.charge.room != nil {
		b, own = c.fc.charge.room, c.frameQueueShareLocked()
	}
	c.mu.Unlock()
	if b == nil {
		return false
	}
	b.mu.Lock()
	members := make([]*conn, 0, len(b.members))
	for m := range b.members {
		if m != c {
			members = append(members, m)
		}
	}
	b.mu.Unlock()
	var victim *conn
	most := own
	for _, m := range members {
		m.mu.Lock()
		if m.holdsFrameQueueLocked(b) {
			if share := m.frameQueueShareLocked(); share > most {
				victim, most = m, share
			}
		}
		m.mu.Unlock()
	}
	if victim == nil {
		return false
	}
	victim.mu.Lock()
	evicted := victim.holdsFrameQueueLocked(b)
	if evicted {
		victim.yieldFrameQueueLocked()
	}
	victim.mu.Unlock()
	if evicted && victim.deliveryQ == nil {
		_ = victim.netConn.Close()
	}
	victim.signal()
	return evicted
}

func (c *conn) holdsFrameQueueLocked(b *frameQueueBudget) bool {
	return !c.closing && c.fc != nil && c.fc.charge.room == b && !c.fc.dlSlow && c.fc.charge.frames > 0
}

// yieldFrameQueueLocked 让本连接按慢消费者让出全房额度。DL1 会话只停掉 FC 流：已接纳的严格、恢复与控制工作照常排空，
// 之后由 writer 显式按慢消费者断开（与它自己溢出时相同）。普通会话立即结束，丢弃还没交给 writer 的积压。
func (c *conn) yieldFrameQueueLocked() {
	if c.deliveryQ != nil {
		c.retireFrameLaneLocked()
		return
	}
	c.closing, c.reason = true, wire.RelayReasonSlowConsumer
	for _, data := range c.queue {
		c.queuedBytes -= len(data)
	}
	c.queuedFrames -= len(c.queue)
	c.queue = nil
	c.detachFrameChargeLocked().release()
}

func (c *conn) reserveFrameQueueLocked(size int) bool {
	if c.fc == nil || c.fc.charge.room == nil {
		return true
	}
	q := &c.fc.charge
	b := q.room
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.frames >= frameRoomQueueFrames || size > frameRoomQueueBytes-b.bytes {
		return false
	}
	b.frames++
	b.bytes += size
	q.frames++
	q.bytes += size
	return true
}

func (c *conn) detachFrameChargeLocked() frameQueueCharge {
	if c.fc == nil {
		return frameQueueCharge{}
	}
	old := c.fc.charge
	c.fc.charge.frames = 0
	c.fc.charge.bytes = 0
	return old
}
func (q frameQueueCharge) release() {
	if q.frames == 0 {
		return
	}
	b := q.room
	b.mu.Lock()
	b.frames -= q.frames
	b.bytes -= q.bytes
	b.mu.Unlock()
}
func (c *conn) releaseUnwrittenFrameQueue() {
	c.mu.Lock()
	c.discardFrameDLLocked()
	q := c.detachFrameChargeLocked()
	q.release()
	c.mu.Unlock()
	if b := q.room; b != nil {
		b.mu.Lock()
		delete(b.members, c)
		b.mu.Unlock()
	}
}
