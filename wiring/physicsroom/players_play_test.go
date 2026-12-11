package physicsroom

import (
	"bytes"
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	"google.golang.org/protobuf/encoding/protowire"
)

func playPayload(seq uint64, x, z float32, attack, roll uint64) []byte {
	data := inputPayload(seq)
	data = protowire.AppendFixed32(protowire.AppendTag(data, 2, protowire.Fixed32Type), math.Float32bits(x))
	data = protowire.AppendFixed32(protowire.AppendTag(data, 3, protowire.Fixed32Type), math.Float32bits(z))
	data = protowire.AppendVarint(protowire.AppendTag(data, 4, protowire.VarintType), attack)
	return protowire.AppendVarint(protowire.AppendTag(data, 5, protowire.VarintType), roll)
}

func TestPlayInputProtobuf(t *testing.T) {
	for _, tc := range []struct {
		payload []byte
		want    domain.Input
	}{
		{inputPayload(math.MaxInt64), domain.Input{Sequence: math.MaxInt64}},
		{playPayload(1, -.6, .8, 1, 0), domain.Input{Sequence: 1, Play: domain.PlayInput{X: -.6, Z: .8, Attack: true}}},
		{playPayload(9, 0, 1.000009, 0, 1), domain.Input{Sequence: 9, Play: domain.PlayInput{Z: 1.000009, Roll: true}}},
	} {
		if got, err := decodeInput(tc.payload, true); err != nil || got != tc.want {
			t.Fatalf("%x: got %+v, %v; want %+v", tc.payload, got, err, tc.want)
		}
	}
	for name, bad := range map[string][]byte{
		"no sequence": {32, 1}, "zero": inputPayload(0), "overflow": inputPayload(uint64(math.MaxInt64) + 1),
		"unknown field": {8, 1, 48, 0}, "duplicate roll": {8, 1, 40, 0, 40, 1}, "wrong x type": {8, 1, 16, 0},
		"truncated z": {8, 1, 29, 0}, "truncated varint": {8, 128},
		"not bool attack": playPayload(1, 0, 0, 2, 0), "not bool roll": playPayload(1, 0, 0, 0, 2),
		"nan x": playPayload(1, float32(math.NaN()), 0, 0, 0), "infinite z": playPayload(1, 0, float32(math.Inf(-1)), 0, 0),
		"outside tolerance": playPayload(1, -1.000011, 0, 0, 0), "diagonal": playPayload(1, .8, .8, 0, 0),
	} {
		if _, err := decodeInput(bad, true); !errors.Is(err, domain.ErrRequestInvalid) {
			t.Errorf("%s (%x): %v", name, bad, err)
		}
	}
}

// singleFrameRooms 模拟 owner：ack=0 重发同一份冻结的字节；ack=1 后没有新帧。
type singleFrameRooms struct {
	fakeRooms
	payload []byte
	ack     atomic.Uint64
	polls   atomic.Int64
	input   domain.Input // Dispatch 同步提交，返回后即可读取。
}

func (r *singleFrameRooms) Submit(ctx context.Context, m domain.Member, in domain.Input) error {
	r.input = in
	return r.fakeRooms.Submit(ctx, m, in)
}
func (r *singleFrameRooms) Poll(_ context.Context, m domain.Member, ack uint64) (domain.Delivery, error) {
	r.polls.Add(1)
	r.ack.Store(ack)
	if ack == 0 {
		return domain.Delivery{Room: m.Room, Sequence: 1, Payload: r.payload}, nil
	}
	return domain.Delivery{Room: m.Room, Sequence: ack}, nil
}

func (g *recordingGame) checkOnlyPush(t *testing.T, want push) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.pushes) != 1 || g.pushes[0] != want {
		t.Fatalf("pushes=%+v; want only %+v", g.pushes, want)
	}
}

func TestPlayIngressSubmitsPushesAndLeaves(t *testing.T) {
	ctx := context.Background()
	const inputID, frameID uint32 = 101, 102
	binding := ingressBinding()
	var seats int
	p, err := NewPlayerIngress(PlayerIngressConfig{Play: true, InputMessageID: inputID, FrameMessageID: frameID, Seat: func(_ context.Context, b gateway.Binding) (domain.Ref, uint64, error) {
		if b != binding {
			t.Fatalf("unexpected seat binding %+v", b)
		}
		seats++
		return domain.Ref{ID: "play", Epoch: 7}, 1, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	// 不属于输入布局的已编码 protobuf；Game 必须逐字节转发，不解释它。
	frame := protowire.AppendString(protowire.AppendTag(nil, 17, protowire.BytesType), "\x00play")
	rooms := &singleFrameRooms{fakeRooms: fakeRooms{play: "hunt"}, payload: frame}
	game := &recordingGame{fakeGame: fakeGame{binding: binding}}
	if err := p.Attach(rooms, game); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if err := p.Close(stop); err != nil {
			t.Error(err)
		}
	})
	s := fakeSession{id: binding.SessionID, closed: make(chan error, 1)}
	if err := p.OnActive(binding, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Dispatch(ctx, s, inputID, 1, wire.PayloadProtobuf, playPayload(1, .8, .8, 1, 1)); !errors.Is(err, domain.ErrRequestInvalid) || seats != 0 {
		t.Fatalf("invalid input: err=%v seats=%d", err, seats)
	}
	for seq := uint64(1); seq <= 2; seq++ {
		packetSeq := uint32(seq + 10)
		reply, err := p.Dispatch(ctx, s, inputID, packetSeq, wire.PayloadProtobuf, playPayload(seq, .5, -.25, 1, 1))
		if err != nil {
			t.Fatal(err)
		}
		ack, ok := reply.(*gateway.TCPResponse)
		if !ok || ack.MessageID != inputID || ack.Sequence != packetSeq || !bytes.Equal(ack.Payload, []byte{8, 9}) {
			t.Fatalf("input generation ack=%+v", reply)
		}
		if want := (domain.Input{Sequence: seq, Play: domain.PlayInput{X: .5, Z: -.25, Attack: true, Roll: true}}); rooms.input != want {
			t.Fatalf("owner input=%+v, want %+v", rooms.input, want)
		}
	}
	waitFor(t, func() bool { return rooms.ack.Load() == 1 })
	p.OnClosed(binding, 1)
	waitFor(t, func() bool { return rooms.leaves.Load() == 1 })
	if _, err := p.Dispatch(ctx, s, inputID, 13, wire.PayloadProtobuf, inputPayload(3)); !errors.Is(err, gateway.ErrBindingStale) {
		t.Fatalf("input after disconnect: %v", err)
	}
	game.checkOnlyPush(t, push{frameID, wire.PayloadProtobuf, string(frame)})
	if seats != 1 || rooms.joins.Load() != 1 || rooms.submits.Load() != 2 {
		t.Fatalf("seats=%d joins=%d submits=%d", seats, rooms.joins.Load(), rooms.submits.Load())
	}
}

// 只有 Join 才能知道 Seat 实际选中的房间类型。类型不符要归还成员，不能推进连接的 joined 状态。
func TestPlayerIngressRejectsWrongRoomCodec(t *testing.T) {
	for _, tc := range []struct {
		name string
		play bool
		key  string
	}{{"play ingress to physics", true, ""}, {"physics ingress to play", false, "hunt"}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			binding := ingressBinding()
			rooms := &singleFrameRooms{fakeRooms: fakeRooms{play: tc.key}, payload: []byte{8, 7}}
			game := &recordingGame{fakeGame: fakeGame{binding: binding}}
			p, err := NewPlayerIngress(PlayerIngressConfig{Play: tc.play, InputMessageID: 2, FrameMessageID: 1,
				Seat: func(context.Context, gateway.Binding) (domain.Ref, uint64, error) {
					return domain.Ref{ID: "seat", Epoch: 1}, 1, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			if err := p.Attach(rooms, game); err != nil {
				t.Fatal(err)
			}
			if err := p.OnActive(binding, 1); err != nil {
				t.Fatal(err)
			}
			s := fakeSession{id: binding.SessionID}
			// 再试时应该重新选房，不得复用错误类型的成员。
			for attempt := int64(1); attempt <= 2; attempt++ {
				_, err = p.Dispatch(ctx, s, 2, uint32(attempt), wire.PayloadProtobuf, inputPayload(uint64(attempt)))
				if !errors.Is(err, domain.ErrRequestInvalid) || rooms.joins.Load() != attempt || rooms.leaves.Load() != attempt || rooms.submits.Load() != 0 {
					t.Fatalf("mismatch: err=%v joins=%d leaves=%d submits=%d", err, rooms.joins.Load(), rooms.leaves.Load(), rooms.submits.Load())
				}
			}
			stop, cancel := context.WithTimeout(ctx, time.Second)
			defer cancel()
			if err := p.Close(stop); err != nil || rooms.leaves.Load() != 2 || rooms.polls.Load() != 0 || len(game.pushes) != 0 {
				t.Fatalf("drain: err=%v leaves=%d polls=%d pushes=%+v", err, rooms.leaves.Load(), rooms.polls.Load(), game.pushes)
			}
		})
	}
}

func TestPublicRelayStillSendsSync(t *testing.T) {
	binding := ingressBinding()
	m := domain.Member{Room: domain.Ref{ID: "physics", Epoch: 1}, PlayerID: binding.PlayerID}
	rooms := &singleFrameRooms{payload: []byte("RP4\x00")}
	game := &recordingGame{fakeGame: fakeGame{binding: binding}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Relay(ctx, rooms, game, binding, m, 1, 0) }()
	waitFor(t, func() bool { return rooms.ack.Load() == 1 })
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) || rooms.leaves.Load() != 1 {
			t.Fatalf("relay exit=%v leaves=%d", err, rooms.leaves.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("public Relay did not stop on cancellation")
	}
	game.checkOnlyPush(t, push{1, wire.PayloadSync, string(rooms.payload)})
}
