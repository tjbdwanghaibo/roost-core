//go:build linux && single_room_study && repair_measure && rolling_history && lockstep_history5 && !repair_oracle

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

func TestLS5CanonicalFullFrameDigest(t *testing.T) {
	first := lockstep.Input{Player: 1, Payload: []byte{9}}
	other := lockstep.Input{Player: 2, Payload: []byte{8, 7}}
	frames := []lockstep.Frame{
		{ID: 1}, {ID: 2}, {ID: 1, Inputs: []lockstep.Input{first, other}},
		{ID: 1, Inputs: []lockstep.Input{other, first}},
		{ID: 1, Inputs: []lockstep.Input{first, {Player: 3, Payload: other.Payload}}},
		{ID: 1, Inputs: []lockstep.Input{first, {Player: other.Player, Payload: []byte{7, 8}}}},
	}
	seen := make(map[string]bool)
	for _, f := range frames {
		r := ls5FrameRecord(f, 9)
		if seen[r.SHA256] || len(r.SHA256) != 64 || r.SHA256 != fmt.Sprintf("%x", sha256.Sum256(lockstep.EncodeBroadcast([]lockstep.Frame{f}))) || r.Frame != f.ID || r.Ops != len(f.Inputs) || r.NS != 9 {
			t.Fatalf("frame ID, operation order, seat, payload or empty-frame evidence lost: %+v", r)
		}
		seen[r.SHA256] = true
	}
	// Independent wire vector, including the single-frame C7 header.
	if !seen[fmt.Sprintf("%x", sha256.Sum256([]byte{0xc7, 1, 1, 1, 0}))] {
		t.Fatal("empty frame is not the canonical single-frame broadcast")
	}
}

func TestLS5AuthorityCountsRealMatchesAndUsesRecorderOrigin(t *testing.T) {
	r := &serverRecorder{start: time.Now().Add(-4 * time.Second)}
	cfg := scenarioConfig{SingleRoomStudy: true, Players: 100, Runtime: gateway.NewTCPRuntime(nil, time.Second), Period: 50 * time.Millisecond, ls5: newLS5Authority(r.start)}
	bad := cfg
	bad.Players = 0
	if _, err := newLockstepScenario(bad); err == nil || cfg.ls5.MatchesCreated != 0 {
		t.Fatal("counted unsuccessful scenario creation")
	}
	scene, err := newLockstepScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := scene.(*lockstepScenario)
	defer s.Close()
	if err := s.Join(t.Context(), 1, lockstepTestSession{}); err != nil {
		t.Fatal(err)
	}
	if err := s.Input(t.Context(), 1, 23); err != nil {
		t.Fatal(err)
	}
	before := time.Since(r.start).Nanoseconds()
	lockstepTestTick(t, s)
	lockstepTestTick(t, s)
	after := time.Since(r.start).Nanoseconds()
	a := cfg.ls5
	if a.MatchesCreated != 1 || a.Seats != 100 || a.GameBroadcastDepth != lockstep.NormalizeRedundancyDepth(0) || a.GameBroadcastDepth != 3 || len(a.Committed) != 2 || a.Committed[0].Ops != 1 || a.Committed[1].Ops != 0 {
		t.Fatalf("wrong actual match evidence: %+v", a)
	}
	for i, f := range s.match.History().ReadRange(1, 2) {
		got := a.Committed[i]
		if got.NS < before || got.NS > after || got != ls5FrameRecord(f, got.NS) {
			t.Fatalf("mismatched authority, origin or payload: %+v", got)
		}
	}
	if _, ok := s.Details()["lockstep_ledger"]; ok {
		t.Fatal("live /stats should not serialize the in-progress ledger")
	}
	fields := reportFields(t, r.snapshotWithClock(a.terminalDetails(s.Details()), &rollingFrameClock{OriginNS: 47}))
	var details struct {
		Ledger *ls5Authority `json:"lockstep_ledger"`
	}
	if err := json.Unmarshal(fields["Details"], &details); err != nil || details.Ledger == nil || details.Ledger.Schema != ls5Schema || len(details.Ledger.Committed) != 2 || !bytes.Contains(fields["frame_clock"], []byte(`"origin_ns":47`)) || bytes.Contains(fields["Details"], []byte(`"Payload"`)) {
		t.Fatal("terminal Details.lockstep_ledger, root clock or payload privacy contract failed")
	}
	second, err := newLockstepScenario(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if a.MatchesCreated != 2 {
		t.Fatal("hard-coded single match instead of counting creations in the run")
	}
}

func ls5TestObserver(t *testing.T) (*lockstepObserver, *benchClient) {
	t.Helper()
	consumer, err := newLockstepObserver(1)
	if err != nil {
		t.Fatal(err)
	}
	o := consumer.(*lockstepObserver)
	c := &benchClient{player: 1, observe: o, start: time.Now().Add(-2 * time.Second)}
	o.ls5 = newLS5Consumer(c.start)
	return o, c
}

func ls5TestSend(t *testing.T, o *lockstepObserver, id uint32, encoded []byte) observed {
	t.Helper()
	got, err := o.Observe(&wire.Packet{MsgID: id, Flags: wire.FlagLockstep | wire.FlagPush, Payload: encoded})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestLS5ActualReleaseAcrossLiveRedundancyAndReliablePages(t *testing.T) {
	o, client := ls5TestObserver(t)
	l := o.ls5
	f := []lockstep.Frame{{ID: 1}, {ID: 2, Inputs: []lockstep.Input{{Player: 2, Payload: binary.BigEndian.AppendUint64(nil, 32)}}}, {ID: 3}, {ID: 4}, {ID: 5}, {ID: 6}}
	// Ahead-of-gap frames, including an on-wire duplicate, release nothing.
	for range 2 {
		ls5TestSend(t, o, stateMessage, lockstep.EncodeBroadcast(f[2:4]))
	}
	if len(l.Applied) != 0 || len(l.Gaps) != 1 || !l.Gaps[0].Open || l.Gaps[0].Next != 1 {
		t.Fatal("buffered-but-not-released frames or repeated gap edges")
	}
	before := time.Since(client.start).Nanoseconds()
	got := ls5TestSend(t, o, snapshotDataMessage, lockstep.EncodeBroadcast(f[:2]))
	after := time.Since(client.start).Nanoseconds()
	// Legacy observation has only a maximum and sees no own input. The new
	// ledger must instead include every page AND buffered frame, in order.
	if got.Frame != 4 || len(got.InputSequences) != 0 || len(l.Applied) != 4 || len(l.Gaps) != 2 || l.Gaps[1].Open || l.Gaps[1].Next != 5 || l.Gaps[1].NS != l.Applied[3].NS {
		t.Fatalf("incorrect page release or gap close: %+v", l.ls5Events)
	}
	for _, entry := range l.Applied {
		if entry.NS < before || entry.NS > after {
			t.Fatal("application not bracketed by formal consumer call in client.start coordinates")
		}
	}
	ls5TestSend(t, o, stateMessage, lockstep.EncodeBroadcast(f[1:4]))
	ls5TestSend(t, o, stateMessage, lockstep.EncodeBroadcast(f[3:6]))
	if len(l.Applied) != len(f) || len(l.Gaps) != 2 || o.assembler.Duplicates() == 0 {
		t.Fatal("wire redundancy counted as repeated application")
	}
	for i, entry := range l.Applied {
		if entry != ls5FrameRecord(f[i], entry.NS) {
			t.Fatalf("released identity %d lost or inferred: %+v", i+1, entry)
		}
	}
	client.captureEndNS = time.Since(client.start).Nanoseconds()
	row := reportFields(t, client.result(options{Players: 1}))
	var report ls5ClientReport
	if err := json.Unmarshal(row["lockstep_ledger"], &report); err != nil || report.Schema != ls5Schema || len(report.Applied) != 6 || len(report.Gaps) != 2 || report.Snapshots == nil || report.AfterCaptureEnd != nil || bytes.Contains(row["lockstep_ledger"], []byte("Payload")) {
		t.Fatal("client row JSON lost the ledger or included a raw payload")
	}
}

func TestLS5SnapshotIsAnInstallNotAReleasedFrame(t *testing.T) {
	o, _ := ls5TestObserver(t)
	ls5TestSend(t, o, stateMessage, lockstep.EncodeBroadcast([]lockstep.Frame{{ID: 1}, {ID: 3}}))
	if len(o.ls5.Gaps) != 1 || o.ls5.Gaps[0].Next != 2 || !o.ls5.Gaps[0].Open {
		t.Fatal("missing observed gap")
	}
	data := append([]byte("WLS1"), binary.BigEndian.AppendUint32(nil, 6)...)
	data = binary.BigEndian.AppendUint32(data, 1)
	data = binary.BigEndian.AppendUint64(data, 42)
	stateHash := lockstepStateHash(data)
	digest := sha256.Sum256(data)
	for _, msg := range []uint32{snapshotDownloadMessage, snapshotDataMessage} {
		for offset := 0; offset < len(data); offset += 10 {
			chunk, err := lockstep.EncodeSnapshotChunk(lockstep.SnapshotChunk{Transfer: 3, Offset: offset, Frame: 6, Total: len(data), HasStateHash: true, StateHash: stateHash, Digest: digest, Data: data[offset : offset+10]})
			if err != nil {
				t.Fatal(err)
			}
			ls5TestSend(t, o, msg, chunk)
			if (msg == snapshotDownloadMessage || offset == 0) && (len(o.ls5.Snapshots) != 0 || len(o.ls5.Gaps) != 1) {
				t.Fatal("download or partial snapshot was mistaken for ResumeAfterSnapshot")
			}
		}
	}
	l := o.ls5
	if len(l.Snapshots) != 1 || l.Snapshots[0].Frame != 6 || len(l.Applied) != 1 || l.Applied[0].Frame != 1 || len(l.Gaps) != 2 || l.Gaps[1].Open || l.Gaps[1].Next != 7 || l.Gaps[1].NS != l.Snapshots[0].NS {
		t.Fatalf("snapshot synthesized frames, failed to close gap, or lost installation: %+v", l.ls5Events)
	}
	ls5TestSend(t, o, snapshotDataMessage, lockstep.EncodeBroadcast([]lockstep.Frame{{ID: 7}, {ID: 8}}))
	if len(l.Applied) != 3 || l.Applied[1].Frame != 7 || l.Applied[2].Frame != 8 || len(l.Gaps) != 2 {
		t.Fatal("did not record every actual post-install release")
	}
}

func TestLS5CommonCutoffRetainsOriginalTailAndBoundary(t *testing.T) {
	l := newLS5Consumer(time.Now())
	l.Applied = []ls5Frame{{Frame: 1, NS: 10}, {Frame: 2, NS: 10}, {Frame: 3, NS: 11}}
	l.Gaps = []ls5Gap{{NS: 8, Open: true, Next: 1}, {NS: 11, Open: false, Next: 4}}
	l.Snapshots = []frameEvent{{Frame: 9, NS: 12}}
	r := l.report(10)
	if len(r.Applied) != 2 || len(r.Gaps) != 1 || len(r.Snapshots) != 0 || r.AfterCaptureEnd == nil || len(r.AfterCaptureEnd.Applied) != 1 || r.AfterCaptureEnd.Applied[0] != l.Applied[2] || r.AfterCaptureEnd.Gaps[0] != l.Gaps[1] || r.AfterCaptureEnd.Snapshots[0] != l.Snapshots[0] || len(l.Applied) != 3 {
		t.Fatalf("common cutoff counted, discarded or rewrote tail evidence: %+v", r)
	}
	if r := l.report(12); r.AfterCaptureEnd != nil || len(r.Applied) != 3 || len(r.Gaps) != 2 || len(r.Snapshots) != 1 {
		t.Fatal("end-inclusive partition lost a boundary record")
	}
}

func TestLS5CapacityNeverSilentlyReplaces(t *testing.T) {
	a := newLS5Authority(time.Now())
	c := newLS5Consumer(time.Now())
	assembler := lockstep.NewFrameAssembler(0)
	for i := 1; i <= ls5RecordLimit+2; i++ {
		f := lockstep.Frame{ID: lockstep.FrameID(i)}
		a.commit(f, int64(i))
		c.consumed(lockstep.Delivery{Frames: []lockstep.Frame{f}}, assembler)
	}
	for _, proof := range []struct {
		coverage ls5Coverage
		entries  []ls5Frame
	}{{a.ls5Coverage, a.Committed}, {c.ls5Coverage, c.Applied}} {
		if !proof.coverage.Overflow || proof.coverage.DroppedRecords != 2 || len(proof.entries) != ls5RecordLimit || proof.entries[0].Frame != 1 || proof.entries[ls5RecordLimit-1].Frame != ls5RecordLimit {
			t.Fatal("capacity overflow overwrote a retained entry or looked complete")
		}
	}
}
