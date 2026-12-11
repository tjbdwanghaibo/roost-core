package fpsroom

import (
	"context"
	"io"
	"time"

	"github.com/tjbdwanghaibo/roost-core/infra/base/goroutine"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
)

// 唯一固定 worker 只跑 accept。长期阻塞的 session / writer 走 TryGo，
// 不依赖哈希槽或 CPU worker 数。空键准入不排队；每个 session 只可启动
// 一个 writer，且退出前先等回它，所以两类 I/O 各自最多 limit 个。
type roomIO struct {
	pool     *worker.Pool[roomJob]
	sessions *worker.KeyedDispatcher
}

type roomJob func()

func (roomJob) OnRelease() {}
func runRoomJob(j roomJob) { j() }

func newRoomIO(limit int) *roomIO {
	p := worker.NewPool(worker.PoolConfig{Name: "fpsroom.io", WorkerNum: 1, QueueCap: 1}, runRoomJob)
	p.Start()
	return &roomIO{pool: p, sessions: worker.NewKeyedDispatcher(limit)}
}

func (r *roomIO) start(f func()) error { return r.pool.TryGo(roomJob(f), runRoomJob) }

// 取消是唯一关闭入口。调用方等到 Close 返回，而非仅注销 AfterFunc；
// 这也避免重复 Close 或 worker 返回后还有回调在操作 socket。
func closeOnCancel(ctx context.Context, c io.Closer) <-chan struct{} {
	done := make(chan struct{})
	context.AfterFunc(ctx, func() {
		defer close(done)
		closeRoomIO(c)
	})
	return done
}

// 若自定义 socket 在 Close 内部出错或 panic，仍尽力用已过期的 deadline
// 唤醒正在等待的读写；饱和时关闭额外连接也不能让它的 panic 终止 accept。
func closeRoomIO(c io.Closer) {
	var closed bool
	goroutine.SafeFunc(func() { closed = c.Close() == nil })
	if !closed {
		if d, ok := c.(interface{ SetDeadline(time.Time) error }); ok {
			goroutine.SafeFunc(func() { _ = d.SetDeadline(time.Now()) })
		}
	}
}
