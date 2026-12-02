package main

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

func TestSnapshotDownloadDoesNotRewindLiveObserver(t *testing.T) {
	s := lockstepTestScenario(t, 128)
	if err := s.Input(context.Background(), 1, 1); err != nil {
		t.Fatal(err)
	}
	lockstepTestTick(t, s)
	image, err := s.snapshot(context.Background(), lockstep.SnapshotRequest{MinFrame: 0, MaxFrame: 1})
	if err != nil {
		t.Fatal(err)
	}
	consumer, _ := newLockstepObserver(1)
	input := make([]byte, 8)
	binary.BigEndian.PutUint64(input, 2)
	frames := []lockstep.Frame{{ID: 1}, {ID: 2, Inputs: []lockstep.Input{{Player: 1, Payload: input}}}}
	if _, err := consumer.Observe(&wire.Packet{MsgID: stateMessage, Flags: wire.FlagLockstep | wire.FlagPush, Payload: lockstep.EncodeBroadcast(frames)}); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(image.Data)
	for offset := 0; offset < len(image.Data); offset += 64 {
		chunk, err := lockstep.EncodeSnapshotChunk(lockstep.SnapshotChunk{Transfer: 1, Offset: offset, Frame: image.Frame,
			Total: len(image.Data), StateHash: image.StateHash, HasStateHash: true, Digest: digest, Data: image.Data[offset : offset+64]})
		if err != nil {
			t.Fatal(err)
		}
		got, err := consumer.Observe(&wire.Packet{MsgID: snapshotDownloadMessage, Flags: wire.FlagLockstep | wire.FlagPush, Payload: chunk})
		if err != nil {
			t.Fatal(err)
		}
		if got.Frame != 0 || len(got.InputSequences) != 0 {
			t.Fatalf("download fabricated live progress: %+v", got)
		}
		if got.SnapshotComplete != (offset == 64) {
			t.Fatal("download completion")
		}
	}
	o := consumer.(*lockstepObserver)
	if o.assembler.Next() != 3 || o.lastInput != 2 {
		t.Fatal("background checkpoint rewound active state")
	}
}

// 这些小测试只核对场景指标和真实 codec，不声称替代 root 驱动的网络压测。
// Runtime 未启动，因此发送明确失败；正式 Match 的切帧事实仍可从 History 读取。
type lockstepTestSession struct{}

func (lockstepTestSession) Principal() gateway.Principal {
	return gateway.Principal{PlayerID: 1, SessionID: "seat-1"}
}
func (lockstepTestSession) Reply(context.Context, any) error { return gateway.ErrTransportUnavailable }
func (lockstepTestSession) Close(error) error                { return nil }
func (lockstepTestSession) ConnectionID() string             { return "connection-1" }
func (lockstepTestSession) Admission() uint64                { return 1 }
func (lockstepTestSession) Generation() uint64               { return 1 }
func (lockstepTestSession) WritePacket(context.Context, uint32, uint32, wire.PayloadKind, bool, []byte) error {
	panic("scenario must use the formal TCPRuntime sender")
}

func lockstepTestScenario(t *testing.T, size int) *lockstepScenario {
	t.Helper()
	scenario, err := newLockstepScenario(scenarioConfig{Players: 1, SnapshotBytes: size, Period: 50 * time.Millisecond,
		Runtime: gateway.NewTCPRuntime(nil, time.Second)})
	if err != nil {
		t.Fatal(err)
	}
	s := scenario.(*lockstepScenario)
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Join(context.Background(), 1, lockstepTestSession{}); err != nil {
		t.Fatal(err)
	}
	return s
}

func lockstepTestTick(t *testing.T, s *lockstepScenario) {
	t.Helper()
	if err := s.Tick(context.Background()); err != nil && !errors.Is(err, gateway.ErrTransportUnavailable) {
		t.Fatal(err)
	}
}

func TestLockstepBenchmarkCountsInputsThatNeverEnterFrame(t *testing.T) {
	s := lockstepTestScenario(t, 0)
	for _, sequence := range []uint64{1, 2} {
		if err := s.Input(context.Background(), 1, sequence); err != nil {
			t.Fatal(err)
		}
	}
	lockstepTestTick(t, s)
	details := s.Details()
	if details["inputs_submitted"] != uint64(2) || details["inputs_applied"] != uint64(1) ||
		details["inputs_not_selected"] != uint64(1) || details["inputs_pending"] != 0 {
		t.Fatalf("incorrect input accounting: %#v", details)
	}
	consumer, _ := newLockstepObserver(1)
	data := lockstep.EncodeBroadcast(s.match.History().ReadRange(1, 1))
	got, err := consumer.Observe(&wire.Packet{MsgID: stateMessage, Flags: wire.FlagLockstep | wire.FlagPush, Payload: data})
	if err != nil || got.Frame != 1 || len(got.InputSequences) != 1 || got.InputSequences[0] != 1 {
		t.Fatalf("the second accepted input must not be reported applied: %#v, %v", got, err)
	}
	duplicate, err := consumer.Observe(&wire.Packet{MsgID: stateMessage, Flags: wire.FlagLockstep | wire.FlagPush, Payload: data})
	if err != nil || len(duplicate.InputSequences) != 0 || duplicate.Frame != 0 {
		t.Fatalf("redundant frame counted twice: %#v, %v", duplicate, err)
	}
}

func TestLockstepBenchmarkSnapshotReassemblyAndResume(t *testing.T) {
	for _, size := range []int{1 << 20, 4 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			s := lockstepTestScenario(t, size)
			if err := s.Input(context.Background(), 1, 1); err != nil {
				t.Fatal(err)
			}
			lockstepTestTick(t, s)
			image, err := s.snapshot(context.Background(), lockstep.SnapshotRequest{MinFrame: 0, MaxFrame: 1})
			if err != nil {
				t.Fatal(err)
			}
			if len(image.Data) != size {
				t.Fatalf("snapshot bytes=%d", len(image.Data))
			}
			consumer, _ := newLockstepObserver(1)
			corruptConsumer, _ := newLockstepObserver(1)
			digest := sha256.Sum256(image.Data)
			var last observed
			for offset := 0; offset < size; offset += lockstep.DefaultSnapshotChunkBytes {
				end := min(size, offset+lockstep.DefaultSnapshotChunkBytes)
				encoded, err := lockstep.EncodeSnapshotChunk(lockstep.SnapshotChunk{
					Transfer: 1, Offset: offset, Frame: image.Frame, Total: size,
					HasStateHash: image.HasStateHash, StateHash: image.StateHash,
					Digest: digest, Data: image.Data[offset:end],
				})
				if err != nil {
					t.Fatal(err)
				}
				last, err = consumer.Observe(&wire.Packet{MsgID: snapshotDataMessage, Flags: wire.FlagLockstep | wire.FlagPush, Payload: encoded})
				if err != nil {
					t.Fatal(err)
				}
				if end != size && last.SnapshotComplete {
					t.Fatal("partial snapshot reported complete")
				}
				damaged := append([]byte(nil), encoded...)
				if end == size {
					damaged[len(damaged)-1] ^= 1
				}
				_, corrupt := corruptConsumer.Observe(&wire.Packet{MsgID: snapshotDataMessage, Flags: wire.FlagLockstep | wire.FlagPush, Payload: damaged})
				if (end == size && !errors.Is(corrupt, lockstep.ErrSnapshotCorrupt)) || (end != size && corrupt != nil) {
					t.Fatalf("corrupt snapshot accepted or rejected before the checksum: %v", corrupt)
				}
			}
			if !last.SnapshotComplete || last.RecoveryResumed || last.SnapshotBytes != size || last.Frame != 1 || len(last.InputSequences) != 1 || last.InputSequences[0] != 1 {
				t.Fatalf("snapshot result %#v", last)
			}
			if err := s.Input(context.Background(), 1, 3); err != nil {
				t.Fatal(err)
			}
			lockstepTestTick(t, s)
			resumed, err := consumer.Observe(&wire.Packet{MsgID: stateMessage, Flags: wire.FlagLockstep | wire.FlagPush,
				Payload: lockstep.EncodeBroadcast(s.match.History().ReadRange(2, 1))})
			if err != nil || !resumed.RecoveryResumed || resumed.Frame != 2 || len(resumed.InputSequences) != 1 || resumed.InputSequences[0] != 3 {
				t.Fatalf("failed to resume real frames after snapshot: %#v %v", resumed, err)
			}
		})
	}
}
