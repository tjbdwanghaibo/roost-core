package roomrun

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
)

// 只替代 Gate 控制面的应答，world/席位/水位/回收均走真实托管 owner。
type faultGates struct {
	mu                      sync.Mutex
	items                   map[managed.Grant]uint16
	installed, released     int
	loseInstall, loseRevoke bool
}

func (f *faultGates) InstallGrant(_ context.Context, peer gateway.ProcessIdentity, g managed.Grant, id string) (uint16, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if peer.Incarnation != g.Instance || id != g.AdmissionID || id == g.GrantID {
		return 0, ErrInvalid
	}
	tag := f.items[g]
	if tag == 0 {
		f.installed++
		tag = uint16(f.installed)
		f.items[g] = tag
	}
	if f.loseInstall {
		f.loseInstall = false
		return 0, context.DeadlineExceeded
	}
	return tag, nil
}
func (f *faultGates) RevokeGrant(_ context.Context, _ gateway.ProcessIdentity, g managed.Grant, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.items[g] != 0 {
		delete(f.items, g)
		f.released++
	}
	if f.loseRevoke {
		f.loseRevoke = false
		return context.DeadlineExceeded
	}
	return nil
}
func businessFPS(t *testing.T) (*FPS, *managed.Host, *faultGates, Request) {
	t.Helper()
	cat, err := sessroute.Freeze(sessroute.DefaultIDs(), 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	profile := cat.Profile()
	read := func(n string) []byte {
		p, e := os.ReadFile("../../service/fpsroom/testdata/authority-lane/" + n)
		if e != nil {
			t.Fatal(e)
		}
		return p
	}
	source := read("lane.navsource.json")
	mesh := read("lane.navmesh.json")
	h, err := managed.New(managed.Config{Profile: profile, LoadMap: func(c context.Context, s managed.Spec) (*fpsroom.AuthorityMap, error) {
		return fpsroom.LoadAuthorityMap(c, fpsroom.AuthorityMapConfig{Collision: bytes.NewReader(source), StaticMesh: bytes.NewReader(mesh), GateID: "lane-shutter", Players: []fpsarena.Vec3{{X: -17.4}, {X: 8}}, NPCs: []fpsarena.Vec3{{X: 3, Z: 4}}})
	}, Push: func(context.Context, managed.Frame) error { return nil }})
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
	g := &faultGates{items: map[managed.Grant]uint16{}}
	b, err := NewFPS(h, g, FPSConfig{Mode: "duel", Profile: profile, OwnerSID: 71, Timeout: time.Second, OpenWindow: 3 * time.Second, Lifetime: time.Minute, SlotSeats: map[int32]uint64{1: 2, 3: 1}})
	if err != nil {
		t.Fatal(err)
	}
	return b, h, g, Request{Mode: "duel", Key: "private-round-1", HostID: 93, Seats: []Seat{{93, 3}, {57, 1}}}
}
func fpsAccess(b *FPS) BoundAccess {
	return BoundAccess{Binding: gateway.Binding{PlayerID: 93, SessionID: "session-1", ConnectionNonce: strings.Repeat("a", 32), BindID: strings.Repeat("b", 32), Gate: gateway.ProcessIdentity{ServerID: 91, Incarnation: strings.Repeat("f", 16)}, Game: gateway.ProcessIdentity{ServerID: 81, Incarnation: strings.Repeat("e", 16)}}, Profile: b.cfg.Profile, Round: 1, SeatEpoch: 10}
}
func TestFPSBusinessLostInstallAndConditionalRestore(t *testing.T) {
	b, h, g, q := businessFPS(t)
	ctx := t.Context()
	plan, err := b.Plan(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	route, err := b.Open(ctx, plan)
	if err != nil {
		t.Fatal(err)
	}
	replayed, err := b.Open(ctx, plan)
	if err != nil || replayed != route {
		t.Fatalf("open replay: %v", err)
	}
	a := fpsAccess(b)
	if _, err = b.Access(ctx, plan, route, 93); err == nil {
		t.Fatal("unbound admission accepted")
	}
	outsider := a
	outsider.Binding.PlayerID = 555
	if _, err = b.AccessBinding(ctx, plan, route, outsider); !errors.Is(err, ErrMember) {
		t.Fatal(err)
	}
	wrong := a
	wrong.Profile += "!"
	if _, err = b.AccessBinding(ctx, plan, route, wrong); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	g.loseInstall = true
	if _, err = b.AccessBinding(ctx, plan, route, a); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	data, err := b.AccessBinding(ctx, plan, route, a)
	if err != nil || g.installed != 1 {
		t.Fatalf("install replay n=%d err=%v", g.installed, err)
	}
	first, err := sessroute.ParseAdmission([]byte(data), b.cfg.Profile, 1, sessroute.FrameNormal)
	if err != nil || first.Seat != 1 || first.LastAcceptedSeq != 0 || first.RouteTag != 1 {
		t.Fatalf("admission: %+v %v", first, err)
	}
	for grant := range g.items {
		if strings.Contains(data, grant.GrantID) || strings.Contains(data, grant.Instance) {
			t.Fatal("private identity in Admission")
		}
	}
	a.ReplaceAdmission = first.AdmissionID
	restored, err := b.AccessBinding(ctx, plan, route, a)
	if err != nil || restored == data {
		t.Fatal(err)
	}
	again, err := b.AccessBinding(ctx, plan, route, a)
	if err != nil || again != restored || g.installed != 2 {
		t.Fatalf("conditional replay n=%d err=%v", g.installed, err)
	}
	if err = b.AbortAccess(ctx, plan, route, a, data); err != nil || len(g.items) != 1 {
		t.Fatalf("stale abort: %v", err)
	}
	// 丢掉整个 Game 侧账本；另一后端实例仍须冻结 owner，并从所有未知/已完成安装回收。
	recovery, err := NewFPS(h, g, b.cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.loseRevoke = true
	if err = recovery.End(ctx, plan, ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("unknown End claimed complete: %v", err)
	}
	if _, err = b.AccessBinding(ctx, plan, route, a); err == nil {
		t.Fatal("admitted after Ending")
	}
	if err = recovery.End(ctx, plan, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = b.Open(ctx, plan); err == nil {
		t.Fatal("late Open resurrected run")
	}
	if err = recovery.End(ctx, plan, route); err != nil {
		t.Fatal(err)
	}
}
func TestFPSBusinessReconnectEpochFencesDelayedAccess(t *testing.T) {
	b, _, g, q := businessFPS(t)
	ctx := t.Context()
	p, e := b.Plan(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	r, e := b.Open(ctx, p)
	if e != nil {
		t.Fatal(e)
	}
	a := fpsAccess(b)
	_, e = b.AccessBinding(ctx, p, r, a)
	if e != nil {
		t.Fatal(e)
	}
	reg, _ := NewRegistry(map[string]Backend{"duel": b})
	n := a
	n.SeatEpoch++
	n.Binding.ConnectionNonce = strings.Repeat("c", 32)
	n.Binding.BindID = strings.Repeat("d", 32)
	n.Binding.SessionID = "replacement"
	s, e := b.AccessBinding(ctx, p, r, n)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = b.AccessBinding(ctx, p, r, a); !errors.Is(e, gateway.ErrBindingStale) {
		t.Fatalf("late old Access: %v", e)
	}
	if e = reg.ReleaseFPSConnection(ctx, a.Binding.PlayerID, a.Binding.ConnectionNonce); e != nil {
		t.Fatal(e)
	}
	v, e := b.AccessBinding(ctx, p, r, n)
	if e != nil || s != v || g.installed != 2 || len(g.items) != 1 {
		t.Fatal("late close affected new seat", e)
	}
	if e = reg.ReleaseFPSConnection(ctx, n.Binding.PlayerID, n.Binding.ConnectionNonce); e != nil || len(g.items) != 0 {
		t.Fatal("current close failed", e)
	}
	if e = b.End(ctx, p, r); e != nil {
		t.Fatal(e)
	}
}
func TestFPSBusinessEndBeatsFirstOpen(t *testing.T) {
	b, _, _, q := businessFPS(t)
	p, e := b.Plan(t.Context(), q)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.End(t.Context(), p, ""); e != nil {
		t.Fatal(e)
	}
	if _, e = b.Open(t.Context(), p); !errors.Is(e, managed.ErrEnded) {
		t.Fatalf("want tombstone, got %v", e)
	}
}
