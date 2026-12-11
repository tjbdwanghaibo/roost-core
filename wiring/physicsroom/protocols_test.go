package physicsroom

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/network/playeraccess"
	rooms "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
)

// 已有业务请求、玩法请求共用 Seal 后的注册表。不直接调用 Dispatch 来绕过中间件。
func TestRegisteredRoomInputsShareBusinessRegistry(t *testing.T) {
	const business, physics, frame, play, playFrame, content = 11, 12, 13, 14, 15, 16
	b := ingressBinding()
	g := &recordingGame{fakeGame: fakeGame{binding: b}}
	r := &singleFrameRooms{fakeRooms: fakeRooms{play: "test-play"}, payload: []byte{8, 1}}
	p, err := NewPlayerIngress(PlayerIngressConfig{
		InputMessageID: physics, FrameMessageID: frame, PlayInputMessageID: play, PlayFrameMessageID: playFrame,
		Seat: func(context.Context, gateway.Binding) (rooms.Ref, uint64, error) {
			return rooms.Ref{ID: "test-world", Epoch: 1}, 1, nil
		}, ContentMessageID: content, Content: func(context.Context, gateway.Binding) (RoomContent, error) {
			return RoomContent{Data: []byte("content"), SHA256: "hash", Body: 1}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Attach(r, g); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := p.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	reg := playeraccess.NewProtocolRegistry()
	var allowed bool
	denied := errors.New("test write gate closed")
	if err := reg.Use(func(next playeraccess.HandlerFunc) playeraccess.HandlerFunc {
		return func(ctx *playeraccess.Context, req any) (any, error) {
			if !allowed && ctx.MsgID == play {
				return nil, denied
			}
			return next(ctx, req)
		}
	}); err != nil {
		t.Fatal(err)
	}
	unchanged := func(value []byte) ([]byte, error) { return value, nil }
	if err := playeraccess.RegisterProtocol(reg, business, business, unchanged, unchanged, func(_ *playeraccess.Context, value []byte) ([]byte, error) { return value, nil }); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterInputs(reg); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterInputs(reg); err == nil {
		t.Fatal("duplicate ingress registration succeeded")
	}
	if err := reg.Seal(); err != nil {
		t.Fatal(err)
	}
	if err := p.RegisterInputs(reg); !errors.Is(err, playeraccess.ErrRegistrySealed) {
		t.Fatal("unexpected late registration result", err)
	}
	if err := p.OnActive(b, 1); err != nil {
		t.Fatal(err)
	}
	call := func(id uint32, data []byte) (*playeraccess.Response, error) {
		return reg.DispatchPayload(t.Context(), fakeSession{id: b.SessionID}, id, 71, wire.PayloadProtobuf, data)
	}
	if a, err := call(business, []byte("existing")); err != nil || a == nil || !bytes.Equal(a.Payload, []byte("existing")) {
		t.Fatal("existing business handler changed", err)
	}
	if _, err := call(play, inputPayload(1)); !errors.Is(err, denied) || r.joins.Load() != 0 {
		t.Fatal("write gate did not stop play before Join", err)
	}
	allowed = true
	if a, err := call(content, nil); err != nil || a == nil || a.MessageID != content || a.Sequence != 71 || len(a.Payload) == 0 || r.joins.Load() != 0 {
		t.Fatal("content reply did not retain its request identity", err)
	}
	if a, err := call(play, inputPayload(1)); err != nil || a == nil || a.MessageID != play || a.Sequence != 71 || !bytes.Equal(a.Payload, []byte{8, 9}) || r.submits.Load() != 1 {
		t.Fatal("wrong play generation ack or missing submit", err)
	}
	// 已绑定玩法席位的连接错发原物理号，不应拿到空壳 ack 或改变房间。
	if a, err := call(physics, inputPayload(2)); err != nil || a != nil || r.submits.Load() != 1 {
		t.Fatal("unexpected reply to wrong input route", err)
	}
	for _, id := range []uint32{frame, playFrame} {
		if _, err := call(id, nil); !errors.Is(err, playeraccess.ErrProtocolNotFound) {
			t.Fatal("server push registered as player request", id, err)
		}
	}
}
