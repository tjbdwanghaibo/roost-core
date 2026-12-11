package physicsroom

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	domain "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
)

func TestMixedIngressMessageIDs(t *testing.T) {
	base := PlayerIngressConfig{InputMessageID: 1, FrameMessageID: 2, ContentMessageID: 3, LevelMessageID: 4,
		Seat:    func(context.Context, gateway.Binding) (domain.Ref, uint64, error) { return domain.Ref{}, 0, nil },
		Content: func(context.Context, gateway.Binding) (RoomContent, error) { return RoomContent{}, nil },
	}
	for _, pair := range [][2]uint32{{5, 0}, {0, 6}, {5, 5}, {1, 6}, {2, 6}, {3, 6}, {4, 6}, {5, 1}, {5, 2}, {5, 3}, {5, 4}} {
		cfg := base
		cfg.PlayInputMessageID, cfg.PlayFrameMessageID = pair[0], pair[1]
		if _, err := NewPlayerIngress(cfg); !errors.Is(err, domain.ErrRequestInvalid) {
			t.Errorf("conflicting or unpaired play ids %v: %v", pair, err)
		}
	}
	base.PlayInputMessageID, base.PlayFrameMessageID = 5, 6
	if _, err := NewPlayerIngress(base); err != nil {
		t.Fatal(err)
	}
	base.Play = true
	if _, err := NewPlayerIngress(base); !errors.Is(err, domain.ErrRequestInvalid) {
		t.Fatalf("pure Play and mixed-mode ids: %v", err)
	}
}

// 一个 owner 能力承载两个房间，各自保留输入、帧和成员游标记录。
type mixedRooms struct {
	domain.Rooms
	byRoom map[domain.Ref]*singleFrameRooms
}

func (r mixedRooms) Join(ctx context.Context, ref domain.Ref, b gateway.Binding, body uint64) (domain.Member, error) {
	return r.byRoom[ref].Join(ctx, ref, b, body)
}
func (r mixedRooms) Submit(ctx context.Context, m domain.Member, in domain.Input) error {
	return r.byRoom[m.Room].Submit(ctx, m, in)
}
func (r mixedRooms) Poll(ctx context.Context, m domain.Member, ack uint64) (domain.Delivery, error) {
	return r.byRoom[m.Room].Poll(ctx, m, ack)
}
func (r mixedRooms) Leave(ctx context.Context, m domain.Member) error {
	return r.byRoom[m.Room].Leave(ctx, m)
}

type mixedGame map[string]*recordingGame

func (g mixedGame) SessionReceiver(id string) (gateway.Binding, uint64, bool) {
	if peer := g[id]; peer != nil {
		return peer.SessionReceiver(id)
	}
	return gateway.Binding{}, 0, false
}
func (g mixedGame) PushBound(ctx context.Context, b gateway.Binding, id uint32, kind wire.PayloadKind, payload []byte) error {
	if peer := g[b.SessionID]; peer != nil {
		return peer.PushBound(ctx, b, id, kind, payload)
	}
	return gateway.ErrBindingStale
}

func TestMixedIngressBindsBothCodecsWithoutSwitchingSeats(t *testing.T) {
	ctx := context.Background()
	physics, hunt := ingressBinding(), ingressBinding()
	hunt.PlayerID, hunt.SessionID = 2, "hunt-session"
	hunt.ConnectionNonce, hunt.BindID = "2123456789abcdef0123456789abcdef", "3123456789abcdef0123456789abcdef"
	type peer struct {
		binding gateway.Binding
		playKey string
		inputID uint32
		otherID uint32
		frame   push
	}
	peers := []peer{
		{physics, "", 1, 11, push{2, wire.PayloadSync, "RP4\x00"}},
		{hunt, "hunt", 11, 1, push{12, wire.PayloadProtobuf, "\x08\x2a"}},
	}
	rooms := mixedRooms{byRoom: make(map[domain.Ref]*singleFrameRooms)}
	game := mixedGame{}
	refs := map[gateway.Binding]domain.Ref{}
	for _, c := range peers {
		r := domain.Ref{ID: c.binding.SessionID, Epoch: 7}
		refs[c.binding] = r
		rooms.byRoom[r] = &singleFrameRooms{fakeRooms: fakeRooms{play: c.playKey}, payload: []byte(c.frame.payload)}
		game[c.binding.SessionID] = &recordingGame{fakeGame: fakeGame{binding: c.binding}}
	}
	p, err := NewPlayerIngress(PlayerIngressConfig{InputMessageID: 1, FrameMessageID: 2, PlayInputMessageID: 11, PlayFrameMessageID: 12,
		Seat: func(_ context.Context, b gateway.Binding) (domain.Ref, uint64, error) { return refs[b], 1, nil }})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Attach(rooms, game); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if err := p.Close(stop); err != nil {
			t.Error(err)
		}
	})
	// 两种协议都接受这些字节，但语义不同，不能靠 payload 猜类型。
	dispatch := func(c peer, id uint32, seq uint32) (any, error) {
		return p.Dispatch(ctx, fakeSession{id: c.binding.SessionID}, id, seq+20, wire.PayloadProtobuf, playPayload(uint64(seq), .5, -.25, 1, 1))
	}
	send := func(c peer, id uint32, seq uint32) error {
		t.Helper()
		reply, err := dispatch(c, id, seq)
		if err == nil {
			ack, ok := reply.(*gateway.TCPResponse)
			if !ok || ack.MessageID != id || ack.Sequence != seq+20 || !bytes.Equal(ack.Payload, []byte{8, 9}) {
				t.Fatalf("binding %s: generation ack %+v", c.binding.SessionID, reply)
			}
		}
		return err
	}
	for _, c := range peers {
		if err := p.OnActive(c.binding, 1); err != nil {
			t.Fatal(err)
		}
		room := rooms.byRoom[refs[c.binding]]
		if err := send(c, c.otherID, 1); !errors.Is(err, domain.ErrRequestInvalid) || room.leaves.Load() != 1 || room.submits.Load() != 0 {
			t.Fatalf("%s: wrong type on Join: %v, leaves=%d submits=%d", c.binding.SessionID, err, room.leaves.Load(), room.submits.Load())
		}
		// 首次 Join 错配是 Dispatch 错误，Gate 会关闭连接。在新连接上按正确类型入席。
		p.OnClosed(c.binding, 1)
		if err := p.OnActive(c.binding, 2); err != nil {
			t.Fatal(err)
		}
		if err := send(c, c.inputID, 1); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range peers {
		room := rooms.byRoom[refs[c.binding]]
		waitFor(t, func() bool { return room.ack.Load() == 1 })
		game[c.binding.SessionID].checkOnlyPush(t, c.frame)
		// 不回输入 ack，也不能报 Dispatch 错误（否则真实 Gate 会关闭连接）。
		if reply, err := dispatch(c, c.otherID, 2); reply != nil || err != nil {
			t.Fatalf("%s: wrong id on an existing seat: reply=%+v err=%v", c.binding.SessionID, reply, err)
		}
		if err := send(c, c.inputID, 2); err != nil {
			t.Fatalf("%s: correct input after wrong message id: %v", c.binding.SessionID, err)
		}
		want := domain.Input{Sequence: 2, Acceleration: [3]float32{.5, 0, -.25}, Jump: true, GrabTarget: 1}
		if c.playKey != "" {
			want = domain.Input{Sequence: 2, Play: domain.PlayInput{X: .5, Z: -.25, Attack: true, Roll: true}}
		}
		if room.input != want || room.joins.Load() != 2 || room.leaves.Load() != 1 || room.submits.Load() != 2 {
			t.Fatalf("%s: input=%+v joins=%d leaves=%d submits=%d", c.binding.SessionID, room.input, room.joins.Load(), room.leaves.Load(), room.submits.Load())
		}
	}
	p.OnClosed(physics, 2)
	waitFor(t, func() bool { return rooms.byRoom[refs[physics]].leaves.Load() == 2 })
	if err := send(peers[1], peers[1].inputID, 3); err != nil || rooms.byRoom[refs[hunt]].leaves.Load() != 1 {
		t.Fatalf("physical disconnect disrupted play seat: %v", err)
	}
	p.OnClosed(hunt, 2)
	waitFor(t, func() bool { return rooms.byRoom[refs[hunt]].leaves.Load() == 2 })
}
