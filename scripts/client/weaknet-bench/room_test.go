package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/chunksync"
	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

func TestRoomRelayErrorsSurviveTickForFinalReport(t *testing.T) {
	failure := errors.New("outbound rejected")
	s := &roomScenario{relayErrors: []error{failure}}
	if err := s.Tick(context.Background()); !errors.Is(err, failure) {
		t.Fatalf("missing relay failure: %v", err)
	}
	if err := s.Tick(context.Background()); err != nil {
		t.Fatalf("reported the same failure twice: %v", err)
	}
	// 最后一次 Tick 后发生的失败也必须进入 Details；早先的记录不能被 Tick 清掉。
	s.relayErrors = append(s.relayErrors, errors.New("late relay failure"))
	got := s.Details()["relay_errors"].([]string)
	if len(got) != 2 || got[0] != failure.Error() || got[1] != "late relay failure" {
		t.Fatalf("incomplete final relay errors: %v", got)
	}
}

func TestRoomContentIsRealBoundedLevel(t *testing.T) {
	l, data, digest, err := roomBenchmarkLevel(20)
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Bodies) != 256 || len(l.Players) != 20 || len(data) >= gamephysics.MaxLevelBytes {
		t.Fatalf("invalid level: bodies=%d players=%d bytes=%d", len(l.Bodies), len(l.Players), len(data))
	}
	observer, _ := newRoomObserver(1)
	packet := &wire.Packet{MsgID: snapshotDataMessage, Flags: wire.FlagPush, Payload: roomContentPacket(data, digest, 51)}
	got, err := observer.Observe(packet)
	if err != nil || !got.SnapshotComplete || got.SnapshotBytes != len(packet.Payload) {
		t.Fatalf("content: %+v %v", got, err)
	}
	t.Logf("actual RoomLevel protobuf=%d bytes, validated JSON=%d bytes, Level limit=%d bytes", len(packet.Payload), len(data), gamephysics.MaxLevelBytes)
	for _, bad := range [][]byte{roomContentPacket(data, digest, 52), roomContentPacket(data, "bad", 51), packet.Payload[:len(packet.Payload)-1]} {
		packet.Payload = bad
		if _, err := observer.Observe(packet); err == nil {
			t.Fatal("accepted invalid content")
		}
	}
}

func TestRoomObserverUsesAppliedChunkAndPrivateInputAck(t *testing.T) {
	observer, _ := newRoomObserver(1)
	var cursor chunksync.Cursor
	for i := uint64(1); i <= 3; i++ {
		frame := gamephysics.InitialFrame(7, []physx.Body{{ID: 51, Shape: physx.Sphere, Position: physx.Vec3{float32(i), 1, 0}, Dimensions: physx.Vec3{.5}, Mass: 5}})
		frame.Tick = i
		snapshot, err := gamephysics.QuantizedSnapshot(frame)
		if err != nil {
			t.Fatal(err)
		}
		plan, err := cursor.PlanFields(snapshot, gamephysics.QuantizedLayout())
		if err != nil {
			t.Fatal(err)
		}
		seq := uint64(5)
		if i == 3 {
			seq = 9
		} // 输入可在服务端被后来的输入覆盖；不能把 6..8 假报为已应用。
		payload, err := gamephysics.RoomPayload(plan.Data, gamephysics.InputAck{Sequence: seq, Generation: 12, Active: i < 3}, gamephysics.JointDelta{})
		if err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			if _, err := observer.Observe(&wire.Packet{MsgID: stateMessage, Flags: wire.FlagPush | wire.FlagSync, Payload: payload[:len(payload)-1]}); err == nil {
				t.Fatal("accepted truncated delta")
			}
		}
		got, err := observer.Observe(&wire.Packet{MsgID: stateMessage, Flags: wire.FlagPush | wire.FlagSync, Payload: payload})
		if err != nil || got.Frame != i {
			t.Fatalf("apply frame %d: %+v %v", i, got, err)
		}
		if i == 2 {
			if len(got.InputSequences) != 0 {
				t.Fatalf("counted repeated ack: %+v", got)
			}
		} else if len(got.InputSequences) != 1 || got.InputSequences[0] != seq {
			t.Fatalf("wrong input observation: %+v", got)
		}
		if err := cursor.Commit(plan); err != nil {
			t.Fatal(err)
		}
	}
}

// 小型正确性回归，不输出性能结论；网络/socket 与弱网注入由整个 benchmark 验证。
func TestRoomNativeRoundTrip(t *testing.T) {
	if physx.Version() == "unavailable" {
		t.Skip("build native PhysX and run with -tags physx")
	}
	var eventsMu sync.Mutex
	applied := make(map[int]uint64)
	scenario, err := newRoomScenario(scenarioConfig{Players: 20, Period: 50 * time.Millisecond, SnapshotBytes: 1 << 20,
		Record: func(event string, player int, seq uint64, _ time.Time) {
			if event == "input_applied" {
				eventsMu.Lock()
				applied[player] = seq
				eventsMu.Unlock()
			}
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := scenario.Close(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sessions := make([]*roomTestSession, 20)
	observers := make([]observer, 20)
	seen := make(map[int]bool)
	for i := range sessions {
		p := i + 1
		sessions[i] = &roomTestSession{player: p}
		observers[i], _ = newRoomObserver(p)
		if err := scenario.Join(ctx, p, sessions[i]); err != nil {
			t.Fatal(err)
		}
		if err := scenario.Input(ctx, p, 1); err != nil {
			t.Fatal(err)
		}
	}
	ticker := time.NewTicker(55 * time.Millisecond)
	defer ticker.Stop()
	for len(seen) != 20 {
		select {
		case <-ctx.Done():
			t.Fatalf("timed out with %d applied players", len(seen))
		case <-ticker.C:
		}
		if err := scenario.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		for i, session := range sessions {
			for _, packet := range session.take() {
				got, err := observers[i].Observe(packet)
				if err != nil {
					t.Fatal(err)
				}
				if got.Frame == 0 {
					t.Fatal("no committed physics frame")
				}
				if len(got.InputSequences) == 1 && got.InputSequences[0] == 1 {
					seen[i+1] = true
				}
			}
		}
	}
	eventsMu.Lock()
	if len(applied) != 20 {
		t.Errorf("commit did not observe every player: %v", applied)
	}
	eventsMu.Unlock()
	if err := scenario.Snapshot(ctx, 1); err != nil {
		t.Fatal(err)
	}
	packets := sessions[0].take()
	var snapshot observed
	for _, packet := range packets {
		got, err := observers[0].Observe(packet)
		if err != nil {
			t.Fatal(err)
		}
		if got.SnapshotComplete {
			snapshot = got
		}
	}
	if !snapshot.SnapshotComplete {
		t.Fatal("content snapshot missing")
	}
	if scenario.Details()["actual_snapshot_bytes"] != snapshot.SnapshotBytes {
		t.Fatalf("wrong reported snapshot size: %v", scenario.Details())
	}
}

type roomTestSession struct {
	player  int
	mu      sync.Mutex
	packets []*wire.Packet
}

func (s *roomTestSession) Principal() gateway.Principal {
	return gateway.Principal{PlayerID: int64(s.player), SessionID: fmt.Sprintf("room-%d", s.player), ServerID: 1}
}
func (s *roomTestSession) ConnectionID() string             { return fmt.Sprintf("%032d", s.player) }
func (s *roomTestSession) Admission() uint64                { return uint64(s.player) }
func (s *roomTestSession) Generation() uint64               { return 1 }
func (s *roomTestSession) Reply(context.Context, any) error { return nil }
func (s *roomTestSession) Close(error) error                { return nil }
func (s *roomTestSession) WritePacket(_ context.Context, id, seq uint32, kind wire.PayloadKind, push bool, data []byte) error {
	flags := byte(kind) << 1
	if push {
		flags |= wire.FlagPush
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.packets = append(s.packets, &wire.Packet{MsgID: id, Seq: seq, Flags: flags, Payload: append([]byte(nil), data...)})
	return nil
}
func (s *roomTestSession) take() []*wire.Packet {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.packets
	s.packets = nil
	return out
}
