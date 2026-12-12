// Package roomhost 把既有 Jolt 演示场的席位与动作接到 Rooms；不启动 HTTP、时钟或第二条连接。
package roomhost

import (
	"encoding/json"
	"math"
	"time"

	rooms "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	"google.golang.org/protobuf/encoding/protowire"
)

// Arena 由每次 OpenPlay 单独创建。回调由 Rooms 串行执行，不与旧 HTTP 入口共享实例。
// JoinSeat 必须精确占用指定席；LeaveSeat 只解绑，不能在同一房间 Epoch 内重置世界。
type Arena[T any] struct {
	TickInterval time.Duration
	HasSeat      func(uint64) bool
	JoinSeat     func(uint64) (string, int)
	LeaveSeat    func(string)
	Input        func(string, int64, float64, float64, bool, bool) int
	Snapshot     func(string) (T, int)
	Advance      func(time.Time) error
	Shutdown     func()
}

type world[T any] struct {
	Arena[T]
	// 旧演示场的私有占席凭据，既不是 PlayerID 也不是 Rooms.Member.Token，绝不发到客户端。
	keys map[uint64]string
}

func Bind[T any](a Arena[T]) rooms.PlayWorld {
	return &world[T]{Arena: a, keys: make(map[uint64]string)}
}

func (w *world[T]) Interval() time.Duration    { return w.TickInterval }
func (w *world[T]) ValidSeat(seat uint64) bool { return w.HasSeat(seat) }
func (w *world[T]) Join(seat uint64) error {
	if !w.HasSeat(seat) || w.keys[seat] != "" {
		return rooms.ErrMember
	}
	token, status := w.JoinSeat(seat)
	if status != 200 {
		return roomError(status)
	}
	w.keys[seat] = token
	return nil
}
func (w *world[T]) Leave(seat uint64) {
	if token := w.keys[seat]; token != "" {
		w.LeaveSeat(token)
		delete(w.keys, seat)
	}
}
func (w *world[T]) Submit(seat, sequence uint64, in rooms.PlayInput) error {
	if sequence == 0 || sequence > math.MaxInt64 {
		return rooms.ErrRequestInvalid
	}
	if w.keys[seat] == "" {
		return rooms.ErrMember
	}
	return roomError(w.Input(w.keys[seat], int64(sequence), float64(in.X), float64(in.Z), in.Attack, in.Roll))
}
func (w *world[T]) Step(now time.Time) error { return w.Advance(now) }
func (w *world[T]) Frame(seat uint64) ([]byte, error) {
	if w.keys[seat] == "" {
		return nil, rooms.ErrMember
	}
	f, status := w.Snapshot(w.keys[seat])
	if status != 200 {
		return nil, roomError(status)
	}
	// PB 信封：1 为本连接的玩法席号；2 是该玩法原有格式的完整权威帧。不是 RP4 差量。
	data, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	b := protowire.AppendVarint(protowire.AppendTag(nil, 1, protowire.VarintType), seat)
	return protowire.AppendBytes(protowire.AppendTag(b, 2, protowire.BytesType), data), nil
}
func (w *world[T]) Close() { w.Shutdown(); clear(w.keys) }
func roomError(status int) error {
	switch status {
	case 200:
		return nil
	case 400:
		return rooms.ErrRequestInvalid
	case 401, 409:
		return rooms.ErrMember
	default:
		return rooms.ErrStopping
	}
}
