package managed_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	m "github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

func fixture(t *testing.T) (m.Config, m.Spec) {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile("../testdata/authority-lane/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	collision, mesh := read("lane.navsource.json"), read("lane.navmesh.json")
	c := m.Config{Instance: "fps-owner-test-instance", Profile: "fps.play/v1@" + strings.Repeat("a", 64), Push: func(context.Context, m.Frame) error { return nil }, LoadMap: func(ctx context.Context, s m.Spec) (*fpsroom.AuthorityMap, error) {
		return fpsroom.LoadAuthorityMap(ctx, fpsroom.AuthorityMapConfig{Collision: bytes.NewReader(collision), StaticMesh: bytes.NewReader(mesh), Players: []fpsarena.Vec3{{X: -17.4}, {X: 8}}, GateID: "lane-shutter"})
	}}
	now := time.Now()
	return c, m.Spec{Instance: c.Instance, ID: "business-run", Profile: c.Profile, Seats: map[int64]uint64{1001: 1, 1002: 2}, CreateBeforeUnixMilli: now.Add(3 * time.Second).UnixMilli(), UntilUnixMilli: now.Add(15 * time.Second).UnixMilli()}
}
func host(t *testing.T, c m.Config) *m.Host {
	t.Helper()
	h, err := m.New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return h
}
func grant(s m.Spec, r m.Ref, player int64, id string, v uint64) m.Grant {
	return m.Grant{Instance: s.Instance, Group: "fps.play/v1", Profile: s.Profile, Ref: r, GrantID: "grant-" + id, AdmissionID: "admit-" + id, Version: v, Seat: s.Seats[player], UntilUnixMilli: s.UntilUnixMilli, Binding: gateway.Binding{PlayerID: player, SessionID: "login", Gate: gateway.ProcessIdentity{ServerID: 8, Incarnation: "gate-process-1234567"}, Game: gateway.ProcessIdentity{ServerID: 7, Incarnation: "game-process-1234567"}, ConnectionNonce: strings.Repeat("a", 32), BindID: strings.Repeat("c", 32)}}
}
func expect(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestManagedControlCapacityCancelAndConflict(t *testing.T) {
	c, s := fixture(t)
	c.MaxRuns = 1
	c.MaxRecords = 2
	var builds atomic.Int32
	load := c.LoadMap
	c.LoadMap = func(ctx context.Context, s m.Spec) (*fpsroom.AuthorityMap, error) { builds.Add(1); return load(ctx, s) }
	h := host(t, c)
	ctx := t.Context()
	r, err := h.Open(ctx, s)
	expect(t, err, nil)
	again, err := h.Open(ctx, s)
	expect(t, err, nil)
	if again != r || builds.Load() != 1 {
		t.Fatal("non-idempotent open")
	}
	bad := s
	bad.Seats = map[int64]uint64{1002: 1}
	_, err = h.Open(ctx, bad)
	expect(t, err, m.ErrInvalid)
	bad = s
	bad.Instance = "restarted"
	_, err = h.Open(ctx, bad)
	expect(t, err, m.ErrOwner)
	b := s
	b.ID = "cancel-before-open"
	_, err = h.Open(ctx, b)
	expect(t, err, m.ErrBusy)
	expect(t, h.End(ctx, b, m.Ref{}), nil)
	_, err = h.Open(ctx, b)
	expect(t, err, m.ErrEnded)
	c3 := s
	c3.ID = "over-budget"
	expect(t, h.End(ctx, c3, m.Ref{}), m.ErrBusy)
	wrong := r
	wrong.Epoch++
	expect(t, h.End(ctx, s, wrong), m.ErrInvalid)
	expect(t, h.End(ctx, s, r), nil)
	expect(t, h.End(ctx, s, r), nil)
	_, err = h.Open(ctx, c3)
	expect(t, err, m.ErrBusy)
	if builds.Load() != 1 {
		t.Fatal("unexpected recreation")
	}
}

func TestManagedOpeningCanceledAndFailedWorldReclaimed(t *testing.T) {
	c, s := fixture(t)
	load := c.LoadMap
	c.MaxRuns = 1
	entered := make(chan struct{})
	c.LoadMap = func(ctx context.Context, v m.Spec) (*fpsroom.AuthorityMap, error) {
		if v.ID == s.ID {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		if v.ID == "bad" {
			return nil, errors.New("invalid static map")
		}
		return load(ctx, v)
	}
	h := host(t, c)
	ctx := t.Context()
	opened := make(chan error, 1)
	go func() { _, err := h.Open(ctx, s); opened <- err }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("build did not start")
	}
	expect(t, h.End(ctx, s, m.Ref{}), nil)
	if err := <-opened; err == nil {
		t.Fatal("late open succeeded")
	}
	b := s
	b.ID = "bad"
	if _, err := h.Open(ctx, b); err == nil {
		t.Fatal("bad map accepted")
	}
	expect(t, h.End(ctx, b, m.Ref{}), nil)
	b.ID = "good"
	_, err := h.Open(ctx, b)
	expect(t, err, nil)
}

func TestManagedFramesReconnectAndDistributedCleanup(t *testing.T) {
	c, s := fixture(t)
	out := make(chan m.Frame, 64)
	c.Push = func(ctx context.Context, f m.Frame) error {
		select {
		case out <- f:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h := host(t, c)
	ctx := t.Context()
	r, err := h.Open(ctx, s)
	expect(t, err, nil)
	g := grant(s, r, 1001, "a", 2)
	w, err := h.Prepare(ctx, g)
	expect(t, err, nil)
	if w.Seat != 1 || w.Epoch != r.Epoch || w.LastAcceptedSeq != 0 {
		t.Fatal(w)
	}
	w2, err := h.Prepare(ctx, g)
	expect(t, err, nil)
	if w2 != w {
		t.Fatal(w2)
	}
	body := make([]byte, 53)
	binary.BigEndian.PutUint32(body, 4)
	binary.BigEndian.PutUint64(body[13:], math.Float64bits(.5))
	expect(t, h.Input(ctx, g, body), m.ErrGrant)
	select {
	case <-out:
		t.Fatal("sent pre-ready frame")
	case <-time.After(70 * time.Millisecond):
	}
	expect(t, h.Ready(ctx, g), nil)
	expect(t, h.Ready(ctx, g), nil)
	read := func(g m.Grant, seq uint64, d *fpsrep.Decoder) {
		t.Helper()
		for {
			select {
			case f := <-out:
				if f.Grant != g {
					continue
				}
				if f.Seq != seq || f.Baseline != (seq == 1) {
					t.Fatal("wrong internal frame metadata", f.Seq, f.Baseline)
				}
				p := f.Body
				if g.Shots {
					if len(p) < 2 {
						t.Fatal("missing shots")
					}
					p = p[2+45*int(binary.BigEndian.Uint16(p)):]
				}
				if len(p) < 14 {
					t.Fatal("framing")
				}
				n := binary.BigEndian.Uint32(p[8:])
				if uint64(n) > uint64(len(p)-14) {
					t.Fatal("wrong raw update body")
				}
				rep := p[14 : 14+n]
				if err := d.Apply(rep); err != nil {
					t.Fatal(err)
				}
				if (rep[6] == 1) != f.Baseline || binary.LittleEndian.Uint64(rep[32:]) != g.Seat || d.Epoch != g.Ref.Epoch || d.Objects[g.Seat].SourceTick != d.Tick {
					t.Fatal("wrong decoded seat, epoch or full/delta bit")
				}
				return
			case <-time.After(time.Second):
				t.Fatal("frame timeout")
			}
		}
	}
	var d fpsrep.Decoder
	read(g, 1, &d)
	expect(t, h.Input(ctx, g, body), nil)
	read(g, 2, &d)
	read(g, 3, &d)
	fresh := grant(s, r, 1001, "b", 1)
	fresh.Binding.BindID = strings.Repeat("d", 32)
	fresh.Shots = true
	_, err = h.Prepare(ctx, fresh)
	expect(t, err, m.ErrGrant)
	old, ok, err := h.SeatGrant(ctx, s, r, 1001)
	if err != nil || !ok || old != g {
		t.Fatal(old, ok, err)
	}
	expect(t, h.Revoke(ctx, old), nil)
	expect(t, h.Ready(ctx, g), m.ErrGrant)
	expect(t, h.Input(ctx, g, body), m.ErrGrant)
	w, err = h.Prepare(ctx, fresh)
	expect(t, err, nil)
	if w.LastAcceptedSeq != 4 || w.Epoch != r.Epoch || w.Seat != g.Seat {
		t.Fatal("world did not preserve accepted input", w)
	}
	expect(t, h.Ready(ctx, fresh), nil)
	d = fpsrep.Decoder{}
	read(fresh, 1, &d)
	read(fresh, 2, &d)
	other := grant(s, r, 1002, "c", 4)
	_, err = h.Prepare(ctx, other)
	expect(t, err, nil)
	snap, err := h.Freeze(ctx, s, m.Ref{})
	expect(t, err, nil)
	if !slices.Equal(snap, []m.Grant{fresh, other}) {
		t.Fatal("lost unknown/active installation", snap)
	}
	_, err = h.Prepare(ctx, other)
	expect(t, err, m.ErrEnded)
	expect(t, h.Input(ctx, fresh, body), m.ErrEnded)
	expect(t, h.End(ctx, s, r), m.ErrBusy)
	expect(t, h.Revoke(ctx, fresh), nil)
	again, err := h.Freeze(ctx, s, r)
	expect(t, err, nil)
	if !slices.Equal(again, []m.Grant{other}) {
		t.Fatal(again)
	}
	expect(t, h.Revoke(ctx, other), nil)
	expect(t, h.End(ctx, s, r), nil)
	expect(t, h.End(ctx, s, m.Ref{}), nil)
}

func TestManagedAbsoluteExpiryAndGrantBudgets(t *testing.T) {
	c, s := fixture(t)
	c.MaxRuns, c.MaxRecords, c.MaxGrants = 1, 1, 1
	now := time.Now()
	s.CreateBeforeUnixMilli = now.Add(350 * time.Millisecond).UnixMilli()
	s.UntilUnixMilli = now.Add(650 * time.Millisecond).UnixMilli()
	h := host(t, c)
	ctx := t.Context()
	r, err := h.Open(ctx, s)
	expect(t, err, nil)
	g := grant(s, r, 1001, "budget", 1)
	_, err = h.Prepare(ctx, g)
	expect(t, err, nil)
	other := grant(s, r, 1002, "budget-b", 1)
	_, err = h.Prepare(ctx, other)
	expect(t, err, m.ErrBusy)
	time.Sleep(time.Until(time.UnixMilli(s.CreateBeforeUnixMilli)))
	again, err := h.Open(ctx, s)
	expect(t, err, nil)
	if again != r {
		t.Fatal("recreated after creation window")
	}
	time.Sleep(time.Until(time.UnixMilli(s.UntilUnixMilli)))
	if h.Ready(ctx, g) == nil {
		t.Fatal("expired grant ready")
	}
	deadline := time.Now().Add(time.Second)
	for {
		st := h.Stats()
		if st == (m.Stats{}) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("expired world/lease not reclaimed", st)
		}
		time.Sleep(time.Millisecond)
	}
	_, err = h.Open(ctx, s)
	expect(t, err, m.ErrExpired)
	fresh := s
	fresh.ID = "new-run"
	fresh.CreateBeforeUnixMilli = time.Now().Add(time.Second).UnixMilli()
	fresh.UntilUnixMilli = time.Now().Add(3 * time.Second).UnixMilli()
	_, err = h.Open(ctx, fresh)
	expect(t, err, nil)
}

func TestManagedUnknownRevokeInvalidIdentityAndRetiredStream(t *testing.T) {
	c, s := fixture(t)
	failed := make(chan struct{})
	c.Push = func(context.Context, m.Frame) error { close(failed); return errors.New("transport unavailable") }
	h := host(t, c)
	ctx := t.Context()
	r, err := h.Open(ctx, s)
	expect(t, err, nil)
	g := grant(s, r, 1001, "early", 4)
	expect(t, h.Revoke(ctx, g), nil)
	_, err = h.Prepare(ctx, g)
	expect(t, err, m.ErrGrant)
	late := grant(s, r, 1001, "late", 3)
	_, err = h.Prepare(ctx, late)
	expect(t, err, m.ErrGrant)
	g = grant(s, r, 1001, "real", 6)
	_, err = h.Prepare(ctx, g)
	expect(t, err, nil)
	for _, f := range []func(*m.Grant){func(x *m.Grant) { x.Seat = 2 }, func(x *m.Grant) { x.Binding.BindID = strings.Repeat("b", 32) }, func(x *m.Grant) { x.AdmissionID += "x" }, func(x *m.Grant) { x.UntilUnixMilli-- }, func(x *m.Grant) { x.Instance += "bad" }, func(x *m.Grant) { x.Shots = true }, func(x *m.Grant) { x.Version++ }} {
		bad := g
		f(&bad)
		if h.Ready(ctx, bad) == nil || h.Input(ctx, bad, make([]byte, 53)) == nil || h.Revoke(ctx, bad) == nil {
			t.Fatal("accepted forged Grant")
		}
	}
	expect(t, h.Ready(ctx, g), nil)
	select {
	case <-failed:
	case <-time.After(time.Second):
		t.Fatal("missing push")
	}
	limit := time.Now().Add(time.Second)
	for h.Ready(ctx, g) == nil {
		if time.Now().After(limit) {
			t.Fatal("failed push did not retire stream")
		}
		time.Sleep(time.Millisecond)
	}
	gs, err := h.Freeze(ctx, s, r)
	expect(t, err, nil)
	if !slices.Equal(gs, []m.Grant{g}) {
		t.Fatal("failed stream lost cleanup identity", gs)
	}
	expect(t, h.Revoke(ctx, g), nil)
	expect(t, h.End(ctx, s, r), nil)
	st := h.Stats()
	if st.StreamFailures != 1 || st.LiveRuns != 0 || st.GrantRecords != 0 {
		t.Fatal("incomplete failure/cleanup accounting", st)
	}
}

// 慢席的 Push 阻塞直到发布队列取消它；同局正常席及另一权威局必须继续跑。
func TestManagedSlowSeatIsolatedAcrossSeatsAndWorlds(t *testing.T) {
	c, s := fixture(t)
	progress := make(chan m.Frame, 128)
	stalled := make(chan struct{})
	ended := make(chan struct{})
	c.PushTimeout = 2 * time.Second
	c.Push = func(ctx context.Context, f m.Frame) error {
		if f.Grant.GrantID == "grant-stall" {
			close(stalled)
			<-ctx.Done()
			close(ended)
			return ctx.Err()
		}
		select {
		case progress <- f:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	h := host(t, c)
	ctx := t.Context()
	a, err := h.Open(ctx, s)
	expect(t, err, nil)
	s2 := s
	s2.ID = "independent"
	b, err := h.Open(ctx, s2)
	expect(t, err, nil)
	if a.Epoch == b.Epoch || h.Stats().LiveRuns != 2 {
		t.Fatal("worlds not independent")
	}
	g := grant(s, a, 1001, "stall", 1)
	peer := grant(s, a, 1002, "peer", 2)
	other := grant(s2, b, 1001, "other", 1)
	other.Binding.BindID = strings.Repeat("f", 32)
	for _, v := range []m.Grant{g, peer, other} {
		_, err := h.Prepare(ctx, v)
		expect(t, err, nil)
		expect(t, h.Ready(ctx, v), nil)
	}
	select {
	case <-stalled:
	case <-time.After(time.Second):
		t.Fatal("slow writer did not start")
	}
	select {
	case <-ended:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("unbounded slow stream")
	}
	seen := map[m.Grant]uint64{}
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	for seen[peer] < 11 || seen[other] < 11 {
		select {
		case f := <-progress:
			if f.Seq != seen[f.Grant]+1 {
				t.Fatal("broken healthy stream")
			}
			seen[f.Grant] = f.Seq
		case <-timer.C:
			t.Fatal("slow seat blocked healthy worlds", seen)
		}
	}
	if st := h.Stats(); st.StreamFailures != 1 || st.FramesPushed < 20 {
		t.Fatal(st)
	}
	expect(t, h.Ready(ctx, g), m.ErrGrant)
}
