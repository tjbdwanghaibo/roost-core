package lockstep100

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
)

// Unit checks only. They do not dial, set clocks/profiles, make application
// claims about a network run or emit a formal verdict/evidence document.
func TestGameUnitFrozenData(t *testing.T) {
	tr, err := decodeGameTrace(embeddedTrace)
	if err != nil {
		t.Fatal(err)
	}
	bad := bytes.Clone(embeddedTrace)
	bad[len(bad)-1] ^= 1
	if _, err := decodeGameTrace(bad); err == nil {
		t.Fatal("modified trace admitted")
	}
	players := make([]lockstep.PlayerID, roomSeatCount)
	for i := range players {
		players[i] = lockstep.PlayerID(i + 1)
	}
	s, err := lockstep.NewSequencer(lockstep.SequencerConfig{Players: players, MaxInputBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	chain := sha256.New()
	e := lockstep.NewRedundantEncoder(gameDepth)
	var total, scored, empty, broadcastBytes, scoredBytes int
	for i, ops := range tr {
		id := lockstep.FrameID(i + 1)
		for _, op := range ops {
			var p [8]byte
			binary.BigEndian.PutUint64(p[:], uint64(op.seq))
			if n, err := s.SubmitInput(lockstep.PlayerID(op.player), id, p[:]); err != nil || n != id {
				t.Fatalf("frame %d: %d %v", id, n, err)
			}
		}
		f := s.Advance()
		h, err := hex.DecodeString(digestFrame(f))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = chain.Write(h)
		packet := e.Push(f)
		broadcastBytes += len(packet)
		total += len(f.Inputs)
		if len(f.Inputs) == 0 {
			empty++
		}
		if id >= 41 && id <= 200 {
			scored += len(f.Inputs)
			scoredBytes += len(packet)
		}
	}
	// This ordered SHA-of-320-digests comes from the independent frozen JSON manifest,
	// NOT from the test's embedded binary or from an earlier run of this code.
	if fmt.Sprintf("%x", chain.Sum(nil)) != "e3e4b32ac82653ad96582a1fae064157e2857e058beb527b03e887d410f98cb9" || total != 8473 || scored != 6294 || empty != 105 || broadcastBytes != 257640 || scoredBytes != 190546 {
		t.Fatalf("unexpected fixed-frame/hash/three-deep byte contract: %x %d/%d, %d empty, %d/%d B", chain.Sum(nil), total, scored, empty, broadcastBytes, scoredBytes)
	}
}

type unitGamePacket struct {
	reliable bool
	b        []byte
	ns       int64
}

var errUnitSeatDelivery = errors.New("unit-only seat 2 send failure")

type unitGameLanes struct {
	ch    chan unitGamePacket
	now   func() int64
	fault bool
}

func (l *unitGameLanes) send(id nettransport.SessionID, b []byte, reliable bool) error {
	if id == 5001 {
		l.ch <- unitGamePacket{reliable, bytes.Clone(b), l.now()}
	}
	if !reliable && l.fault && id == 5002 {
		return errUnitSeatDelivery
	}
	return nil
}
func (l *unitGameLanes) SendDatagram(_ context.Context, id nettransport.SessionID, b []byte) error {
	return l.send(id, b, false)
}
func (l *unitGameLanes) SendReliable(_ context.Context, id nettransport.SessionID, b []byte) error {
	return l.send(id, b, true)
}
func (l *unitGameLanes) MaxDatagramPayload() int                                     { return 1 << 20 }
func (l *unitGameLanes) MaxReliableBytes() int                                       { return 1 << 20 }
func (l *unitGameLanes) PacesReliableToLink() bool                                   { return true }
func (l *unitGameLanes) FlushReliable(context.Context, nettransport.SessionID) error { return nil }
func (l *unitGameLanes) packet(t *testing.T) unitGamePacket {
	t.Helper()
	select {
	case p := <-l.ch:
		return p
	case <-time.After(time.Second):
		t.Fatal("expected product page/broadcast for the test seat")
		return unitGamePacket{}
	}
}

func TestGameUnitMatchHistoryGapAndNoOffer(t *testing.T) {
	var counter atomic.Int64
	now := func() int64 { return counter.Add(1) }
	l := &unitGameLanes{ch: make(chan unitGamePacket, 16), now: now}
	r, err := newGameRoom(l, l, embeddedTrace, now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	ctx := context.Background()
	for i := 1; i <= roomSeatCount; i++ {
		if err := r.attach(i, uint64(i+5000)); err != nil {
			t.Fatal(err)
		}
		if i == 99 && r.tick(ctx) == nil {
			t.Fatal("started after only 99 bindings")
		}
	}
	if r.attach(1, 9999) == nil || r.attach(2, 5001) == nil || r.detach(1, 5002) {
		t.Fatal("stale/aliased admission accepted")
	}
	var commands []lockstep.Command
	seat, err := newGameSeat(1, func(b []byte) error {
		c, e := lockstep.DecodeCommand(b)
		if e != nil {
			return e
		}
		commands = append(commands, c)
		return r.command(1, 5001, b)
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	for id := 1; id <= 6; id++ {
		if err := r.tick(ctx); err != nil {
			t.Fatal(err)
		}
		p := l.packet(t)
		rows := r.authority()
		cut := rows[id-1]
		if cut.NS < cut.BeforeTickNS || cut.NS >= p.ns {
			t.Fatalf("commit bracket %d..%d crosses actual send at %d", cut.BeforeTickNS, cut.NS, p.ns)
		}
		if id == 1 && (!p.reliable || *cut.LiveOffers != 0 || cut.ObservedAt != "before_reliable_offer" || cut.LiveBytes != 0 || cut.LiveSHA256 != "") {
			t.Fatalf("first frame was not the actual initial page-only commit: %+v", cut)
		}
		if id == 5 && (p.reliable || cut.LiveOffers == nil || *cut.LiveOffers == 0 || cut.LiveBytes == 0 || cut.LiveSHA256 == "") {
			t.Fatal("missing real live-offer witness")
		}
		// Only this in-memory unit withholds these three packets from its single
		// consumer. Formal player dispatch has no such manipulation/alternative.
		if id == 2 || id == 3 || id == 4 {
			continue
		}
		if id == 6 && !p.reliable {
			t.Fatal("C8 not answered on the actual reliable page lane")
		}
		if err := seat.receivePush(p.b, p.reliable); err != nil {
			t.Fatal(err)
		}
		if id == 5 {
			a, _ := seat.samples()
			if len(a) != 1 || len(commands) != 1 || commands[0].Operation != lockstep.OpCatchup || commands[0].Frame != 2 {
				t.Fatalf("unapplied gap or wrong C8: %d %+v", len(a), commands)
			}
		}
		if id == 6 {
			if err := seat.receive(p.b); err != nil {
				t.Fatal(err)
			}
		} // redundant copy, no repeated business operation
	}
	a, installed := seat.samples()
	rows := r.authority()
	st := seat.stats()
	if len(a) != 6 || len(installed) != 0 || st.FramesApplied != 6 || st.CatchupsRequested != 1 || st.DuplicatesDropped == 0 || st.InputsSubmitted != 0 || st.HashesReported != 0 {
		t.Fatalf("wrong actual product result: %d/%d %+v", len(a), len(installed), st)
	}
	for i, x := range a {
		if x.ReleaseLane != "reliable" || x.Frame != rows[i].Frame || x.Hash != rows[i].Hash || x.Ops != rows[i].Ops || x.NS < rows[i].NS || (i > 0 && x.NS <= a[i-1].NS) {
			t.Fatalf("room/client disagreed at %d: %+v / %+v", i, x, rows[i])
		}
	}
	bad, _ := lockstep.EncodeCommand(lockstep.Command{Operation: lockstep.OpCatchup, Frame: 1})
	if !errors.Is(r.command(2, 5001, bad), lockstep.ErrPlayerDetached) {
		t.Fatal("catch-up accepted another seat's admission")
	}
	bad, _ = lockstep.EncodeCommand(lockstep.Command{Operation: lockstep.OpInput, Frame: 7, Payload: []byte{1}})
	if r.command(1, 5001, bad) == nil {
		t.Fatal("allowed outside live input into fixed authority trace")
	}
	// One failed fanout receiver cannot erase the authority or stop a healthy
	// seat. Preserve the original cause under the validated post-commit type.
	originalMatch := r.match
	l.fault = true
	tickErr := r.tick(ctx)
	var committed *committedTickError
	if !errors.As(tickErr, &committed) || committed.Frame != 7 || !errors.Is(committed.Unwrap(), errUnitSeatDelivery) || !errors.Is(tickErr, errUnitSeatDelivery) {
		t.Fatalf("wrong post-commit classification/original error: %v", tickErr)
	}
	if onlyDeliveryErrors(errors.Join(committed.Unwrap(), errors.New("independent history error"))) {
		t.Fatal("a mixed Match error was classified delivery-only")
	}
	rows = r.authority()
	if len(rows) != 7 || rows[6].Frame != 7 || rows[6].ObservedAt != "before_live_offer" {
		t.Fatal("failed fanout hid committed history")
	}
	p := l.packet(t)
	if err := seat.receivePush(p.b, p.reliable); err != nil {
		t.Fatal(err)
	}
	l.fault = false
	if err := r.tick(ctx); err != nil {
		t.Fatalf("same room did not continue: %v", err)
	}
	p = l.packet(t)
	if err := seat.receivePush(p.b, p.reliable); err != nil {
		t.Fatal(err)
	}
	rows = r.authority()
	a, _ = seat.samples()
	if r.match != originalMatch || len(rows) != 8 || rows[7].Frame != 8 || len(a) != 8 || a[7].Hash != rows[7].Hash || a[6].Hash != rows[6].Hash {
		t.Fatal("healthy seat/authority did not continue on same Match after seat 2 failed")
	}
	for i := 1; i <= roomSeatCount; i++ {
		if !r.detach(i, uint64(5000+i)) {
			t.Fatal("did not actually detach", i)
		}
	}
	if err := r.tick(ctx); err != nil {
		t.Fatal(err)
	}
	last := r.authority()[8]
	if last.ObservedAt != "tick_return_no_offer_yet" || *last.LiveOffers != 0 || last.NS < last.BeforeTickNS || last.LiveSHA256 != "" {
		t.Fatalf("invented no-offer observation: %+v", last)
	}
	future := counter.Load() + int64(time.Second)
	if err := r.tickAt(ctx, future); err == nil || errors.As(err, &committed) || len(r.authority()) != 9 {
		t.Fatal("committed an early time slot")
	}
	counter.Add(int64(time.Second))
	if err := r.tickAt(ctx, 1); err == nil || errors.As(err, &committed) || len(r.authority()) != 9 {
		t.Fatal("committed an expired time slot")
	}
	target := now()
	if err := r.tickAt(ctx, target); err != nil {
		t.Fatal(err)
	}
	row := r.authority()[9]
	if row.TargetNS != target || row.BeforeTickNS < target || row.BeforeTickNS >= target+int64(50*time.Millisecond) {
		t.Fatal("lost actual target/pre-Tick bracket")
	}
}

func TestGameUnitRejectedApplyAndSnapshot(t *testing.T) {
	newSeat := func() *gameSeat {
		var clock int64
		s, err := newGameSeat(7, func([]byte) error { return errors.New("unexpected outbound command") }, func() int64 { clock++; return clock })
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := newSeat()
	seq := func(n uint64) []byte { var v [8]byte; binary.BigEndian.PutUint64(v[:], n); return v[:] }
	f1 := lockstep.Frame{ID: 1, Inputs: []lockstep.Input{{Player: 4, Payload: seq(33)}}}
	f2 := lockstep.Frame{ID: 2, Inputs: []lockstep.Input{{Player: 8, Payload: []byte{1}}}}
	if err := s.receive(lockstep.EncodeBroadcast([]lockstep.Frame{f1, f2, {ID: 3}})); err == nil {
		t.Fatal("bad business payload should fail real simulation")
	}
	a, im := s.samples()
	if len(a) != 1 || a[0].Hash != digestFrame(f1) || len(im) != 0 || s.stats().FramesApplied != 1 || s.state.seq[3] != 33 || s.state.frame != 1 {
		t.Fatal("ineligible or rejected frames counted as applied")
	}
	if err := s.receive(lockstep.EncodeBroadcast([]lockstep.Frame{{ID: 2}})); err == nil {
		t.Fatal("post-terminal frame admitted")
	}

	s = newSeat()
	data := make([]byte, gameSnapshotSize)
	state := gameState{frame: 6}
	state.seq[3] = 9
	state.writeHeader(data)
	chunks := func(h uint64) [][]byte {
		var out [][]byte
		digest := sha256.Sum256(data)
		for off := 0; off < len(data); off += lockstep.DefaultSnapshotChunkBytes {
			p, err := lockstep.EncodeSnapshotChunk(lockstep.SnapshotChunk{Transfer: 1, Offset: off, Frame: state.frame, Total: len(data), HasStateHash: true, StateHash: h, Digest: digest, Data: data[off:min(len(data), off+lockstep.DefaultSnapshotChunkBytes)]})
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
		return out
	}
	correct := chunks(gameHeaderHash(data))
	if len(correct) != 64 {
		t.Fatal("not 16KiB product chunks")
	}
	for i, p := range correct {
		if err := s.receive(p); err != nil {
			t.Fatal(err)
		}
		a, im = s.samples()
		if len(a) != 0 || (i < len(correct)-1 && len(im) != 0) {
			t.Fatal("snapshot created frame application or premature install")
		}
	}
	if len(im) != 1 || im[0].Frame != 6 || s.stats().SnapshotsRestored != 1 || s.state.seq[3] != 9 {
		t.Fatal("real snapshot restoration not recorded")
	}
	page := lockstep.EncodeBroadcast([]lockstep.Frame{{ID: 7}, {ID: 8, Inputs: []lockstep.Input{{Player: 4, Payload: seq(10)}}}})
	if err := s.receive(page); err != nil {
		t.Fatal(err)
	}
	a, im = s.samples()
	if len(a) != 2 || len(im) != 1 || a[0].Frame != 7 || a[0].Ops != 0 || a[1].Frame != 8 || a[0].NS <= im[0].NS {
		t.Fatal("snapshot filled skipped rows or first empty frame missing")
	}
	invalid := newSeat()
	for i, p := range chunks(gameHeaderHash(data) ^ 1) {
		err := invalid.receive(p)
		if (err != nil) != (i == len(correct)-1) {
			t.Fatalf("unexpected snapshot result at %d: %v", i, err)
		}
	}
	a, im = invalid.samples()
	if len(a) != 0 || len(im) != 0 || invalid.stats().SnapshotsRestored != 0 {
		t.Fatal("failed installation counted")
	}
}

func TestGameUnitFrameDigestContract(t *testing.T) {
	a := lockstep.Input{Player: 1, Payload: []byte{4, 3}}
	b := lockstep.Input{Player: 2, Payload: []byte{5}}
	original := lockstep.Frame{ID: 19, Inputs: []lockstep.Input{a, b}}
	seen := map[string]bool{}
	for _, f := range []lockstep.Frame{original, {ID: 20, Inputs: original.Inputs}, {ID: 19, Inputs: []lockstep.Input{b, a}}, {ID: 19, Inputs: []lockstep.Input{{Player: 1, Payload: []byte{4}}, {Player: 2, Payload: []byte{3, 5}}}}, {ID: 19, Inputs: []lockstep.Input{{Player: 3, Payload: a.Payload}, b}}, {ID: 19}, {ID: 20}} {
		h := digestFrame(f)
		if seen[h] {
			t.Fatalf("digest lost frame number, op order, player, payload length, or empty-frame content at %+v", f)
		}
		seen[h] = true
	}
	if digestFrame(lockstep.Frame{ID: 19, Inputs: slices.Clone(original.Inputs)}) != digestFrame(original) {
		t.Fatal("digest depends on slice identity")
	}
}
