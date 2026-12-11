//go:build integration

package fpsroute_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
	r "github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute/routetest"
)

func ck(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}

var game = r.Peer{Role: r.Game, Process: gateway.ProcessIdentity{ServerID: 1, Incarnation: "testgame00000001"}}
var gate = r.Peer{Role: r.Gate, Process: gateway.ProcessIdentity{ServerID: 2, Incarnation: "testgate00000001"}}
var owner = r.Peer{Role: r.FPS, Process: gateway.ProcessIdentity{ServerID: 3, Incarnation: "testowner0000001"}}
var other = r.Peer{Role: r.Gate, Process: gateway.ProcessIdentity{ServerID: 4, Incarnation: "testgate00000002"}}

func conf(t *testing.T, local r.Peer) r.Config {
	t.Helper()
	cat, e := sessroute.Freeze(sessroute.DefaultIDs(), 32<<10)
	ck(t, e)
	c := r.Config{Namespace: "test.process", Local: local, Catalog: cat, Timeout: time.Second}
	for _, p := range []r.Peer{game, gate, owner, other} {
		if p.Role != local.Role {
			c.Peers = append(c.Peers, p)
		}
	}
	return c
}
func stop(t *testing.T, f func(context.Context) error) {
	t.Cleanup(func() {
		ctx, done := context.WithTimeout(context.Background(), 3*time.Second)
		defer done()
		if e := f(ctx); e != nil {
			t.Error(e)
		}
	})
}

// This Gate endpoint is the probe: it records what the adapter actually passed to the
// Gate API. Gateway's own socket, fence/writer and tag policy are tested by the generated e2e.
type probe struct {
	mu        sync.Mutex
	installed gateway.RouteGrant
	frames    chan gateway.RouteFrame
	hold      <-chan struct{}
	entered   chan struct{}
}

// Test double: this package observes the transport boundary; socket recovery
// and the fixed-cadence watchdog belong to the real Gate integration tests.
func (p *probe) EnableStateStreamRecovery(group string, silence time.Duration) error {
	if group != sessroute.Group || silence != 2*time.Second {
		return gateway.ErrInvalidRequest
	}
	return nil
}
func (p *probe) DisconnectStateRoute(src gateway.RoutePeer, f gateway.RouteFrame) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.installed != f.Grant || src != f.Grant.Owner {
		return false
	}
	p.installed = gateway.RouteGrant{}
	return true
}

func (p *probe) InstallRoute(_ context.Context, src gateway.ProcessIdentity, g gateway.RouteGrant, replace string, v uint64) (uint16, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if src != game.Process || replace != "" || g.InstallVersion != v {
		return 0, gateway.ErrInvalidRequest
	}
	p.installed = g
	return 127, nil
}
func (p *probe) RevokeRoute(_ context.Context, src gateway.ProcessIdentity, b gateway.Binding, group, id string, v uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	g := p.installed
	if src != b.Game || b != g.Binding || group != g.Group || id != g.GrantID || v != g.InstallVersion+1 {
		return gateway.ErrBindingStale
	}
	p.installed = gateway.RouteGrant{}
	return nil
}
func (p *probe) DeliverRoute(ctx context.Context, src gateway.RoutePeer, f gateway.RouteFrame) error {
	p.mu.Lock()
	ok := f.Grant == p.installed && src == p.installed.Owner
	hold, entered := p.hold, p.entered
	p.mu.Unlock()
	if !ok {
		return gateway.ErrBindingStale
	}
	if hold != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	select {
	case p.frames <- f:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (p *probe) grant() gateway.RouteGrant { p.mu.Lock(); defer p.mu.Unlock(); return p.installed }

type login struct{ URL, User, Pass string }

func ownerProcess(t *testing.T) {
	in := bufio.NewReader(os.Stdin)
	line, e := in.ReadBytes('\n')
	ck(t, e)
	var creds login
	ck(t, json.Unmarshal(line, &creds))
	nc, e := nats.Connect(creds.URL, nats.UserInfo(creds.User, creds.Pass), nats.NoReconnect(), nats.FlusherTimeout(25*time.Millisecond))
	ck(t, e)
	t.Cleanup(nc.Close)
	cfg := conf(t, owner)
	n, e := r.New(nc, cfg)
	ck(t, e)
	load := func(ctx context.Context, _ managed.Spec) (*fpsroom.AuthorityMap, error) {
		read := func(s string) ([]byte, error) {
			return os.ReadFile("../../service/fpsroom/testdata/authority-lane/lane." + s + ".json")
		}
		geom, e := read("navsource")
		if e != nil {
			return nil, e
		}
		mesh, e := read("navmesh")
		if e != nil {
			return nil, e
		}
		return fpsroom.LoadAuthorityMap(ctx, fpsroom.AuthorityMapConfig{Collision: bytes.NewReader(geom), StaticMesh: bytes.NewReader(mesh), GateID: "lane-shutter", Players: []fpsarena.Vec3{{X: -17.4}, {X: 8}}, NPCs: []fpsarena.Vec3{{X: 3, Z: 4}}, Workers: navmanager.Options{QueryWorkers: 1, QueryQueue: 4, BuildWorkers: 1, BuildQueue: 2}})
	}
	host, e := managed.New(managed.Config{Instance: owner.Process.Incarnation, Profile: cfg.Catalog.Profile(), LoadMap: load, Push: n.Push})
	ck(t, e)
	stop(t, host.Close)
	ck(t, n.Start(t.Context(), r.Handlers{Owner: host}))
	stop(t, n.Close)
	fmt.Println("OWNER-READY")
	_, e = io.Copy(io.Discard, in)
	ck(t, e)
}
func launchOwner(t *testing.T, b *routetest.Broker) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestRealBrokerAndOwnerProcess$")
	cmd.Env = append(os.Environ(), "ROOST_FPSROUTE_CHILD=owner")
	cmd.Stderr = os.Stderr
	stdin, e := cmd.StdinPipe()
	ck(t, e)
	stdout, e := cmd.StdoutPipe()
	ck(t, e)
	ck(t, cmd.Start())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		s := bufio.NewScanner(stdout)
		for s.Scan() {
			if s.Text() == "OWNER-READY" {
				close(started)
			}
		}
		done <- cmd.Wait()
	}()
	t.Cleanup(func() {
		_ = stdin.Close()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-done
			t.Error("owner subprocess did not stop")
		}
	})
	u, p := b.Credentials(t, owner)
	ck(t, json.NewEncoder(stdin).Encode(login{b.URL, u, p}))
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("owner process did not become ready")
	}
}

type identityOnly struct{ managed.Owner }

func (identityOnly) Describe(context.Context) (string, error) { return owner.Process.Incarnation, nil }

// Block one data lane at the Gate API, saturate the caller, verify independent Game control
// and then close both endpoints with requests and callbacks still in flight.
func TestBoundedCallsAndShutdown(t *testing.T) {
	ctx := t.Context()
	c1, c2, c3 := conf(t, game), conf(t, gate), conf(t, owner)
	c1.LegacyPushACK, c2.LegacyPushACK, c3.LegacyPushACK = true, true, true // historical per-frame RPC saturation
	c1.DataTimeout, c2.DataTimeout, c3.DataTimeout = time.Second, time.Second, time.Second
	b := routetest.Start(t, c1, c2, c3)
	mk := func(c r.Config, h r.Handlers) *r.Node {
		n, e := r.New(b.Connect(t, c.Local), c)
		ck(t, e)
		ck(t, n.Start(ctx, h))
		stop(t, n.Close)
		return n
	}
	p := &probe{frames: make(chan gateway.RouteFrame, 1), hold: make(chan struct{}), entered: make(chan struct{}, 1)}
	gn := mk(c1, r.Handlers{})
	tn := mk(c2, r.Handlers{Gate: p})
	on := mk(c3, r.Handlers{Owner: identityOnly{}})
	g := managed.Grant{GrantID: "slow-grant", AdmissionID: "slow-admit", Instance: owner.Process.Incarnation, Profile: c1.Catalog.Profile(), Group: sessroute.Group, Ref: managed.Ref{ID: "slow-run", Epoch: 10}, Seat: 1, Version: 1, UntilUnixMilli: time.Now().Add(time.Minute).UnixMilli(), Binding: gateway.Binding{Game: game.Process, Gate: gate.Process, PlayerID: 91, SessionID: "s", ConnectionNonce: strings.Repeat("a", 32), BindID: strings.Repeat("b", 32)}}
	_, e := gn.Gates().InstallGrant(ctx, owner.Process, g, g.AdmissionID)
	ck(t, e)
	out := make(chan error, 65)
	for i := 1; i <= 65; i++ {
		go func() {
			out <- on.Push(ctx, managed.Frame{Grant: g, Seq: uint64(i), Baseline: i == 1, Body: []byte{7}})
		}()
	}
	select {
	case <-p.entered:
	case <-time.After(time.Second):
		t.Fatal("data handler never entered")
	}
	select {
	case e := <-out:
		if !errors.Is(e, r.ErrBusy) {
			t.Fatal("expected bounded refusal, got", e)
		}
	case <-time.After(time.Second):
		t.Fatal("unbounded data admission")
	}
	ck(t, gn.Gates().RevokeGrant(ctx, owner.Process, g, g.AdmissionID))
	c, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	ck(t, tn.Close(c))
	ck(t, on.Close(c))
	for i := 0; i < 64; i++ {
		select {
		case e := <-out:
			if e == nil {
				t.Fatal("slow request completed without release")
			}
		case <-c.Done():
			t.Fatal("pending caller survived shutdown")
		}
	}
	if e = on.Push(ctx, managed.Frame{Grant: g, Seq: 66, Body: []byte{1}}); !errors.Is(e, r.ErrClosed) {
		t.Fatal("admission after close", e)
	}
}

func TestRealBrokerAndOwnerProcess(t *testing.T) {
	if os.Getenv("ROOST_FPSROUTE_CHILD") == "owner" {
		ownerProcess(t)
		return
	}
	ctx := t.Context()
	cfg := conf(t, game)
	b := routetest.Start(t, cfg, conf(t, gate), conf(t, owner), conf(t, other))
	launchOwner(t, b)
	if nc, e := nats.Connect(b.URL, nats.NoReconnect()); e == nil {
		nc.Close()
		t.Fatal("anonymous connection admitted")
	}
	aclErr := make(chan error, 1)
	gameNC := b.Connect(t, game, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, e error) {
		select {
		case aclErr <- e:
		default:
		}
	}))
	pub, _, e := r.Permissions(conf(t, gate))
	ck(t, e)
	ck(t, gameNC.Publish(pub[0], []byte{0}))
	ck(t, gameNC.FlushTimeout(time.Second))
	select {
	case e := <-aclErr:
		if !strings.Contains(strings.ToLower(e.Error()), "permission") {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		t.Fatal("broker did not reject a different process's publish subject")
	}
	gm, e := r.New(gameNC, cfg)
	ck(t, e)
	gateNC := b.Connect(t, gate)
	gt, e := r.New(gateNC, conf(t, gate))
	ck(t, e)
	second, e := r.New(b.Connect(t, other), conf(t, other))
	ck(t, e)
	probe := &probe{frames: make(chan gateway.RouteFrame, 32)}
	ck(t, gm.Start(ctx, r.Handlers{}))
	stop(t, gm.Close)
	ck(t, gt.Start(ctx, r.Handlers{Gate: probe}))
	stop(t, gt.Close)
	ck(t, second.Start(ctx, r.Handlers{Gate: probe}))
	stop(t, second.Close)
	oc, e := gm.Owner(owner.Process)
	ck(t, e)
	instance, e := oc.Describe(ctx)
	ck(t, e)
	if instance != owner.Process.Incarnation {
		t.Fatal(instance)
	}
	s := managed.Spec{Instance: instance, ID: "immutable-run", Profile: cfg.Catalog.Profile(), Seats: map[int64]uint64{99: 1}, CreateBeforeUnixMilli: time.Now().Add(4 * time.Second).UnixMilli(), UntilUnixMilli: time.Now().Add(30 * time.Second).UnixMilli()}
	ref, e := oc.Open(ctx, s)
	ck(t, e)
	r2, e := oc.Open(ctx, s)
	ck(t, e)
	if ref != r2 || ref.Epoch == 0 {
		t.Fatal("not idempotent")
	}
	g := managed.Grant{GrantID: "grant-a", AdmissionID: "private-admission-a", Profile: s.Profile, Group: sessroute.Group, Instance: instance, Ref: ref, Seat: 1, Version: 7, UntilUnixMilli: s.UntilUnixMilli, Binding: gateway.Binding{PlayerID: 99, SessionID: "authenticated-session", Gate: gate.Process, Game: game.Process, ConnectionNonce: strings.Repeat("c", 32), BindID: strings.Repeat("b", 32)}}
	w, e := oc.Prepare(ctx, g)
	ck(t, e)
	if w.Epoch != ref.Epoch || w.Seat != g.Seat {
		t.Fatal(w)
	}
	prior, ok, e := oc.SeatGrant(ctx, s, ref, 99)
	ck(t, e)
	if !ok || prior != g {
		t.Fatal("wrong prior grant")
	}
	tag, e := gm.Gates().InstallGrant(ctx, owner.Process, g, g.AdmissionID)
	ck(t, e)
	if tag != 127 {
		t.Fatal(tag)
	}
	rg := probe.grant()
	if rg.Owner.Process != owner.Process || rg.AdmissionID != g.AdmissionID || rg.RunID != s.ID || rg.WorldEpoch != ref.Epoch {
		t.Fatal("incomplete route metadata")
	}
	if e = oc.Ready(ctx, g); !errors.Is(e, r.ErrDenied) {
		t.Fatal("Game sent Ready", e)
	}
	otherOwner, e := second.Owner(owner.Process)
	ck(t, e)
	if e = otherOwner.Ready(ctx, g); !errors.Is(e, r.ErrDenied) {
		t.Fatal("wrong Gate activated seat", e)
	}
	if _, e = otherOwner.Describe(ctx); !errors.Is(e, r.ErrDenied) {
		t.Fatal("Gate accessed control method", e)
	}
	// No Game control during this interval. Count actual Gate NATS publishes:
	// two Ready and one Input, regardless of the number of downstream frames.
	before := gateNC.Stats().OutMsgs
	opts := gt.RouteOptions()
	ck(t, opts.Authorize(ctx, game.Process, rg))
	ck(t, opts.Forward(ctx, rg, cfg.Catalog.IDs().FPSStreamReady, nil))
	ck(t, opts.Forward(ctx, rg, cfg.Catalog.IDs().FPSStreamReady, nil))
	var d fpsrep.Decoder
	receive := func(seq uint64) {
		t.Helper()
		select {
		case f := <-probe.frames:
			if f.Grant != rg || f.Seq != seq || f.Baseline != (seq == 1) || f.MessageID != cfg.Catalog.IDs().FPSFrame || len(f.Body) < 14 {
				t.Fatal("out-of-order frame", f.Seq)
			}
			l := binary.BigEndian.Uint32(f.Body[8:])
			if uint64(l) > uint64(len(f.Body)-14) {
				t.Fatal("truncated raw frame")
			}
			ck(t, d.Apply(f.Body[14:14+l]))
			if d.Epoch != ref.Epoch {
				t.Fatal("wrong baseline epoch")
			}
		case <-time.After(time.Second):
			t.Fatal("no frame from real owner")
		}
	}
	receive(1)
	body := make([]byte, sessroute.InputSize)
	binary.BigEndian.PutUint32(body, 1)
	ck(t, opts.Forward(ctx, rg, cfg.Catalog.IDs().FPSInput, body))
	receive(2)
	receive(3)
	if got := gateNC.Stats().OutMsgs - before; got != 3 {
		t.Fatalf("three frames received, Gate published %d messages; want only two Ready and one Input", got)
	}
	grants, e := oc.Freeze(ctx, s, ref)
	ck(t, e)
	if len(grants) != 1 || grants[0] != g {
		t.Fatal("wrong cleanup set")
	}
	ck(t, gm.Gates().RevokeGrant(ctx, owner.Process, g, g.AdmissionID))
	ck(t, oc.Revoke(ctx, g))
	ck(t, oc.End(ctx, s, ref))
	ck(t, oc.End(ctx, s, ref))
	if _, e = oc.Open(ctx, s); !errors.Is(e, managed.ErrEnded) {
		t.Fatal("late open resurrected world", e)
	}
}
