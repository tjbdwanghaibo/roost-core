package relay

import "sync"

// 整个 FC1 房的普通 FIFO 另有硬顶。按收件人逐份计费，即使某个不可变 RS 在内存中共享。
// 取队列不是释放额度：writer 已拿走、还在等 socket 的批仍计费。关房/换任不能替老 writer 清账。
const frameRoomQueueBytes = 8 << 20
const frameRoomQueueFrames = 32 << 10

type frameQueueBudget struct {
	mu            sync.Mutex
	frames, bytes int
}
type frameQueueCharge struct {
	room          *frameQueueBudget
	frames, bytes int
}

func (c *conn) bindFrameQueue(b *frameQueueBudget) { c.mu.Lock(); c.fc.charge.room = b; c.mu.Unlock() }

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
	c.detachFrameChargeLocked().release()
	c.mu.Unlock()
}
