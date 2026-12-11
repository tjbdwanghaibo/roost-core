//go:build integration

package fpsroute_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
	r "github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute/routetest"
)

// 本文件的真实范围：独立 nats-server 进程，每节点一条按字面 subject 授权的连接，
// 实际 Node/RPC/容量账本、managed.Host、地图加载和 native 世界。节点本身在同一测试进程。
// Gate 端点是有界探针：不监听玩家 TCP、不产生 writer 在途帧；不验证玩家链路或吞吐量。
var capSecondOwner = r.Peer{Role: r.FPS, Process: gateway.ProcessIdentity{ServerID: 5, Incarnation: "testowner0000002"}}

type capRPCGate struct {
	probe
	listener *gateway.TCPServer // 只比较配对身份，不启动 TCP
	catalog  *sessroute.Catalog
	slots    int
	enabled  bool
}

func (g *capRPCGate) EnableFPSCapacity(tcp *gateway.TCPServer, slots int, profile string, frame int) error {
	if g.enabled || tcp != g.listener || slots != g.slots || profile != g.catalog.Profile() || frame != g.catalog.FrameLimit() {
		return errors.New("capacity probe: wrong listener, quota or catalog")
	}
	g.enabled = true
	return nil
}

func (*capRPCGate) FPSWriterPending(gateway.ProcessIdentity, gateway.ProcessIdentity, string) bool {
	return false // 本组只发冷控制，没有玩家 writer
}

// 仅在未知 Open 用例拦住一次应用回执：NATS 请求、建房和 End 的实现都不替换。
// before/allow 使测试在真正调用 Host.Open 的边界读取两个 Gate 的账，而非事后推断顺序。
type capOpenWindow struct {
	before, allow, reply chan struct{}
	committed            chan capOpenResult
}

type capOpenResult struct {
	ref managed.Ref
	err error
}

type capRPCOwner struct {
	*managed.Host
	opens, loads atomic.Int32
	window       *capOpenWindow
}

func (h *capRPCOwner) Open(ctx context.Context, s managed.Spec) (managed.Ref, error) {
	first := h.opens.Add(1) == 1
	w := h.window
	if first && w != nil {
		close(w.before)
		select {
		case <-w.allow:
		case <-ctx.Done():
			return managed.Ref{}, ctx.Err()
		}
	}
	ref, err := h.Host.Open(ctx, s)
	if first && w != nil {
		w.committed <- capOpenResult{ref, err}
		select {
		case <-w.reply:
		case <-ctx.Done():
			return managed.Ref{}, ctx.Err()
		}
	}
	return ref, err
}

type capMember struct {
	peer  r.Peer
	seats int // 正数：一房、每房 seats；零：旧模式
}

type capCluster struct {
	catalog *sessroute.Catalog
	nodes   map[r.Peer]*r.Node
	hosts   map[r.Peer]*capRPCOwner
}

func startCapCluster(t *testing.T, window *capOpenWindow, members ...capMember) *capCluster {
	t.Helper()
	return startCapClusterWithGate(t, window, nil, members...)
}

func startCapClusterWithGate(t *testing.T, window *capOpenWindow, wrap func(*capRPCGate) r.GateEndpoint, members ...capMember) *capCluster {
	t.Helper()
	cat, err := sessroute.Freeze(sessroute.DefaultIDs(), 32<<10)
	ck(t, err)
	a := &capCluster{cat, map[r.Peer]*r.Node{}, map[r.Peer]*capRPCOwner{}}
	var cfgs []r.Config
	for _, m := range members {
		cfg := r.Config{Namespace: "test.capacity", Local: m.peer, Catalog: cat, Timeout: 8 * time.Second}
		if m.seats != 0 {
			cfg.Capacity = &r.CapacityProfile{Rooms: 1, SeatsPerRoom: m.seats, BudgetBytes: 1 << 30}
		}
		for _, p := range members {
			if p.peer.Role != m.peer.Role {
				cfg.Peers = append(cfg.Peers, p.peer)
			}
		}
		cfgs = append(cfgs, cfg)
	}
	b := routetest.Start(t, cfgs...)
	for i, cfg := range cfgs {
		n, err := r.New(b.Connect(t, cfg.Local), cfg)
		ck(t, err)
		a.nodes[cfg.Local] = n
		var handlers r.Handlers
		var gp *capRPCGate
		switch cfg.Local.Role {
		case r.Gate:
			gp = &capRPCGate{listener: &gateway.TCPServer{}, catalog: cat, slots: members[i].seats}
			handlers.Gate, handlers.PlayerTCP = gp, gp.listener
			if wrap != nil {
				handlers.Gate = wrap(gp)
			}
		case r.FPS:
			h := &capRPCOwner{window: window}
			const dir = "../../service/fpsroom/testdata/authority-lane/"
			geom, err := os.ReadFile(dir + "lane.navsource.json")
			ck(t, err)
			mesh, err := os.ReadFile(dir + "lane.navmesh.json")
			ck(t, err)
			h.Host, err = managed.New(managed.Config{Instance: cfg.Local.Process.Incarnation, Profile: cat.Profile(), Push: n.Push,
				LoadMap: func(ctx context.Context, _ managed.Spec) (*fpsroom.AuthorityMap, error) {
					h.loads.Add(1)
					return fpsroom.LoadAuthorityMap(ctx, fpsroom.AuthorityMapConfig{Collision: bytes.NewReader(geom), StaticMesh: bytes.NewReader(mesh), GateID: "lane-shutter", Players: []fpsarena.Vec3{{X: -17.4}, {X: 8}}, Workers: navmanager.Options{QueryWorkers: 1, QueryQueue: 4, BuildWorkers: 1, BuildQueue: 2}})
				}})
			ck(t, err)
			stop(t, h.Close)
			a.hosts[cfg.Local], handlers.Owner = h, h
		}
		stop(t, n.Close)
		ck(t, n.Start(t.Context(), handlers))
		if want := cfg.Capacity != nil; n.CapacityStats().Enabled != want || gp != nil && gp.enabled != want {
			t.Fatalf("%v: capacity mode at startup does not match profile", cfg.Local)
		}
	}
	return a
}

func (a *capCluster) client(t *testing.T, who r.Peer) managed.Owner {
	t.Helper()
	c, err := a.nodes[game].Owner(who.Process)
	ck(t, err)
	return c
}

func (a *capCluster) spec(who r.Peer, id string, seats int) managed.Spec {
	now := time.Now()
	s := managed.Spec{Instance: who.Process.Incarnation, Profile: a.catalog.Profile(), ID: id, Seats: make(map[int64]uint64), CreateBeforeUnixMilli: now.Add(time.Minute).UnixMilli(), UntilUnixMilli: now.Add(2 * time.Minute).UnixMilli()}
	for i := 1; i <= seats; i++ {
		s.Seats[int64(100+i)] = uint64(i)
	}
	return s
}

func (a *capCluster) reserved(t *testing.T, rooms, seats int, peers ...r.Peer) {
	t.Helper()
	for _, p := range peers {
		s := a.nodes[p].CapacityStats()
		if s.ReservedRooms != rooms || s.ReservedSeats != seats {
			t.Fatalf("%v reserved rooms/seats = %d/%d, want %d/%d", p, s.ReservedRooms, s.ReservedSeats, rooms, seats)
		}
	}
}

func (a *capCluster) world(t *testing.T, who r.Peer, opens, loads, live int) {
	t.Helper()
	h := a.hosts[who]
	o, l, w := int(h.opens.Load()), int(h.loads.Load()), h.Stats().LiveRuns
	if o != opens || l != loads || w != live {
		t.Fatalf("%v Open/LoadMap/LiveRuns = %d/%d/%d, want %d/%d/%d", who, o, l, w, opens, loads, live)
	}
}

func capAwait[T any](t *testing.T, c <-chan T, stage string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("did not reach %s", stage)
		var zero T
		return zero
	}
}

func capWantError(t *testing.T, c managed.Owner, s managed.Spec, want error) {
	t.Helper()
	ref, err := c.Open(t.Context(), s)
	if ref != (managed.Ref{}) || !errors.Is(err, want) {
		t.Fatalf("Open(%q) = %+v, %v; want no ref and %v", s.ID, ref, err, want)
	}
}

// 真 RPC/账本/Host；仅 Gate 玩家端是探针。第二个 Gate 的每房额度不足。
func TestCapacityRPCPartialHoldEndsBeforeOwnerOpen(t *testing.T) {
	a := startCapCluster(t, nil, capMember{game, 2}, capMember{gate, 2}, capMember{other, 1}, capMember{owner, 2})
	c := a.client(t, owner)
	s := a.spec(owner, "partial-hold", 2)
	capWantError(t, c, s, r.ErrCapacity)
	a.reserved(t, 1, 2, gate)
	a.reserved(t, 0, 0, other, owner)
	a.world(t, owner, 0, 0, 0)

	ck(t, c.End(t.Context(), s, managed.Ref{}))
	a.reserved(t, 0, 0, gate, other, owner)
	capWantError(t, c, s, managed.ErrEnded) // 仍早于 create-before；不是自然过期
	a.reserved(t, 0, 0, gate, other, owner)
	a.world(t, owner, 0, 0, 0)

	fresh := a.spec(owner, "after-partial", 1)
	ref, err := c.Open(t.Context(), fresh)
	ck(t, err)
	a.reserved(t, 1, 1, gate, other, owner)
	a.world(t, owner, 1, 1, 1)
	ck(t, c.End(t.Context(), fresh, ref))
	a.reserved(t, 0, 0, gate, other, owner)
}

// 真 RPC/Host/世界；探针只阻塞第一次 Host.Open 的入口和回执，不伪造成功或超时。
func TestCapacityRPCUnknownOpenEndsCommittedWorld(t *testing.T) {
	w := &capOpenWindow{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan capOpenResult, 1)}
	a := startCapCluster(t, w, capMember{game, 2}, capMember{gate, 2}, capMember{other, 2}, capMember{owner, 2})
	c := a.client(t, owner)
	s := a.spec(owner, "unknown-committed", 2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan capOpenResult, 1)
	go func() { ref, err := c.Open(ctx, s); done <- capOpenResult{ref, err} }()
	capAwait(t, w.before, "owner Open boundary")
	a.reserved(t, 1, 2, gate, other, owner)
	a.world(t, owner, 1, 0, 0)
	close(w.allow)
	commit := capAwait(t, w.committed, "committed Host.Open")
	ck(t, commit.err)
	if commit.ref.ID != s.ID || commit.ref.Epoch == 0 {
		t.Fatal("owner did not create the requested world", commit.ref)
	}
	cancel() // 相对于 Game，Open 结果未知；End 不许使用测试观测到的 commit.ref
	out := capAwait(t, done, "cancelled Game call")
	if out.ref != (managed.Ref{}) || !errors.Is(out.err, context.Canceled) {
		t.Fatalf("Game saw %+v, %v instead of an unknown outcome", out.ref, out.err)
	}
	a.world(t, owner, 1, 1, 1)
	a.reserved(t, 1, 2, gate, other, owner)
	close(w.reply)
	ck(t, c.End(t.Context(), s, managed.Ref{}))
	a.world(t, owner, 1, 1, 0)
	a.reserved(t, 0, 0, gate, other, owner)
	capWantError(t, c, s, managed.ErrEnded)
	a.reserved(t, 0, 0, gate, other, owner)
	a.world(t, owner, 1, 1, 0)

	fresh := a.spec(owner, "after-unknown", 2)
	ref, err := c.Open(t.Context(), fresh)
	ck(t, err)
	a.reserved(t, 1, 2, gate, other, owner)
	a.world(t, owner, 2, 2, 1)
	ck(t, c.End(t.Context(), fresh, ref))
	a.reserved(t, 0, 0, gate, other, owner)
}

// 真 Game 同时向两个真 Host 开房，两个 owner 共用同一个 Gate Node（玩家端仍是探针）。
func TestCapacityRPCSharedGateDoesNotSellOneRoomTwice(t *testing.T) {
	a := startCapCluster(t, nil, capMember{game, 1}, capMember{gate, 1}, capMember{owner, 1}, capMember{capSecondOwner, 1})
	owners := [2]r.Peer{owner, capSecondOwner}
	clients := [2]managed.Owner{a.client(t, owner), a.client(t, capSecondOwner)}
	// 刻意复用业务键：不同 owner 既不能共享同一笔预留，也不能释放对方的预留。
	specs := [2]managed.Spec{a.spec(owner, "same-id", 1), a.spec(capSecondOwner, "same-id", 1)}
	start := make(chan struct{})
	var done [2]chan capOpenResult
	for i := range clients {
		done[i] = make(chan capOpenResult, 1)
		go func() {
			<-start
			ref, err := clients[i].Open(t.Context(), specs[i])
			done[i] <- capOpenResult{ref, err}
		}()
	}
	close(start)
	results := [2]capOpenResult{capAwait(t, done[0], "first Open"), capAwait(t, done[1], "second Open")}
	win := 0
	if results[0].err != nil {
		win = 1
	}
	lose := 1 - win
	if results[win].err != nil || results[win].ref.ID != "same-id" || results[win].ref.Epoch == 0 || !errors.Is(results[lose].err, r.ErrCapacity) || results[lose].ref != (managed.Ref{}) {
		t.Fatalf("shared one-room Gate: expected one world and one capacity refusal, got %+v", results)
	}
	a.world(t, owners[win], 1, 1, 1)
	a.world(t, owners[lose], 0, 0, 0)
	a.reserved(t, 1, 1, gate, owners[win])
	a.reserved(t, 0, 0, owners[lose])
	ck(t, clients[lose].End(t.Context(), specs[lose], managed.Ref{}))
	a.reserved(t, 1, 1, gate, owners[win])
	a.world(t, owners[win], 1, 1, 1)
	ck(t, clients[win].End(t.Context(), specs[win], results[win].ref))
	a.reserved(t, 0, 0, gate, owner, capSecondOwner)
	capWantError(t, clients[lose], specs[lose], managed.ErrEnded)
	fresh := a.spec(owners[lose], "handoff", 1)
	ref, err := clients[lose].Open(t.Context(), fresh)
	ck(t, err)
	a.world(t, owners[lose], 1, 1, 1)
	a.reserved(t, 1, 1, gate, owners[lose])
	ck(t, clients[lose].End(t.Context(), fresh, ref))
	a.reserved(t, 0, 0, gate, owner, capSecondOwner)
}

// 三个独立配置，不把 Gate 探针当作模式发现服务。混合模式不能静默退回普通 Open；
// 同时保留全旧模式的正对照，排除仅靠无效 Spec 或 Host 本身拒绝而“通过”的情况。
func TestCapacityRPCMixedModesFailClosed(t *testing.T) {
	for _, tc := range []struct{ game, gate, owner int }{
		{1, 0, 1}, {1, 1, 0}, {0, 1, 1}, {1, 0, 0}, {0, 0, 1}, {0, 1, 0}, {0, 0, 0},
	} {
		t.Run(fmt.Sprintf("game%d_gate%d_owner%d", tc.game, tc.gate, tc.owner), func(t *testing.T) {
			// Validate the whole declared deployment before starting any service: also catches a lone reserved Gate.
			var manifest []r.Config
			for _, v := range []capMember{{game, tc.game}, {gate, tc.gate}, {owner, tc.owner}} {
				cfg := conf(t, v.peer)
				cfg.Peers = nil
				for _, p := range []r.Peer{game, gate, owner} {
					if p.Role != v.peer.Role {
						cfg.Peers = append(cfg.Peers, p)
					}
				}
				if v.seats > 0 {
					cfg.Capacity = &r.CapacityProfile{Rooms: 1, SeatsPerRoom: 1, BudgetBytes: 1 << 30}
				}
				manifest = append(manifest, cfg)
			}
			modeErr := r.ValidateCapacityDeployment(manifest...)
			if tc.game == 0 && tc.gate == 0 && tc.owner == 0 {
				ck(t, modeErr)
			} else if !errors.Is(modeErr, r.ErrCapacityMode) {
				t.Fatalf("mixed deployment passed preflight: %v", modeErr)
			}
			// Deliberately bypass that check below to establish the separate runtime boundary.
			a := startCapCluster(t, nil, capMember{game, tc.game}, capMember{gate, tc.gate}, capMember{owner, tc.owner})
			c, s := a.client(t, owner), a.spec(owner, "mode-check", 1)
			if tc.game == 0 && tc.gate == 0 && tc.owner == 0 {
				ref, err := c.Open(t.Context(), s)
				ck(t, err)
				a.world(t, owner, 1, 1, 1)
				ck(t, c.End(t.Context(), s, ref))
				return
			}
			if tc.game == 0 && tc.gate == 1 && tc.owner == 0 {
				// Unmodified legacy pair never asks Gate to open a world. It cannot offer a reserved player route.
				ref, e := c.Open(t.Context(), s)
				ck(t, e)
				g := managed.Grant{Instance: s.Instance, Ref: ref, GrantID: "capacity-mixed-grant", AdmissionID: "different-admission", Version: 1, Seat: 1, UntilUnixMilli: s.UntilUnixMilli, Group: sessroute.Group, Profile: s.Profile, Binding: gateway.Binding{PlayerID: 101, Game: game.Process, Gate: gate.Process, SessionID: "test-session", BindID: "0123456789abcdef0123456789abcdef", ConnectionNonce: "0123456789abcdef0123456789abcdef"}}
				_, e = a.nodes[game].Gates().InstallGrant(t.Context(), owner.Process, g, g.AdmissionID)
				if !errors.Is(e, r.ErrCapacity) {
					t.Fatal("unreserved route admitted or unexpected error", e)
				}
				ck(t, c.End(t.Context(), s, ref))
				return
			}
			capWantError(t, c, s, r.ErrCapacityMode)
			a.world(t, owner, 0, 0, 0)
		})
	}
}
