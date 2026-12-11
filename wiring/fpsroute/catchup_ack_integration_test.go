//go:build integration

package fpsroute_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/navmanager"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom"
	"github.com/tjbdwanghaibo/roost-core/service/fpsroom/managed"
	r "github.com/tjbdwanghaibo/roost-core/wiring/fpsroute"
	"github.com/tjbdwanghaibo/roost-core/wiring/fpsroute/routetest"
)

// Gate 验完整授权，记录实际帧后，只截留席 1 的第一次 DeliverRoute 返回。
// 这是测试回执窗口，不是玩家 socket / writer。即使调用方截止也可放行迟到的
// 成功回执；独立测试截止保证失败路径能退出，不改生产 Node 或 Host 的超时。
type catchupGate struct {
	capRPCGate
	seats   [2]probe
	release chan struct{}
	ctx     context.Context
}

func (g *catchupGate) InstallRoute(ctx context.Context, src gateway.ProcessIdentity, grant gateway.RouteGrant, replace string, v uint64) (uint16, error) {
	if grant.Seat < 1 || grant.Seat > 2 {
		return 0, gateway.ErrInvalidRequest
	}
	return g.seats[grant.Seat-1].InstallRoute(ctx, src, grant, replace, v)
}

func (g *catchupGate) RevokeRoute(ctx context.Context, src gateway.ProcessIdentity, b gateway.Binding, group, id string, v uint64) error {
	for i := range g.seats {
		if g.seats[i].grant().GrantID == id {
			return g.seats[i].RevokeRoute(ctx, src, b, group, id, v)
		}
	}
	return gateway.ErrBindingStale
}

func (g *catchupGate) DeliverRoute(ctx context.Context, src gateway.RoutePeer, f gateway.RouteFrame) error {
	if f.Grant.Seat < 1 || f.Grant.Seat > 2 {
		return gateway.ErrBindingStale
	}
	if err := g.seats[f.Grant.Seat-1].DeliverRoute(ctx, src, f); err != nil {
		return err
	}
	if f.Grant.Seat == 1 && f.Seq == 1 {
		select {
		case <-g.release:
		case <-g.ctx.Done():
			return g.ctx.Err()
		}
	}
	return nil
}

// 被动旁听同一条真实连接有权订阅的字面 subject；不加 wildcard、不伪造 ACK。
// 只看 v1 帧头和请求元数据：acki 不携带席号，不能靠到达顺序替代关联。
func catchupTap(t *testing.T, nc *nats.Conn, cfg r.Config) chan *nats.Msg {
	t.Helper()
	ch := make(chan *nats.Msg, 128)
	_, subs, e := r.Permissions(cfg)
	ck(t, e)
	for _, sub := range subs {
		parts := strings.Split(sub, ".")
		last := parts[len(parts)-1]
		if cfg.Local == gate && strings.HasPrefix(last, "io") || cfg.Local == owner && last == "acki" {
			_, e = nc.ChanSubscribe(sub, ch)
			ck(t, e)
		}
	}
	ck(t, nc.FlushTimeout(time.Second))
	return ch
}

type catchupKey struct {
	op        byte
	id, until uint64
}

func catchupHeader(t *testing.T, m *nats.Msg) catchupKey {
	t.Helper()
	b := m.Data
	if len(b) < 23 || b[0] != 1 || uint64(binary.BigEndian.Uint32(b[19:])) > uint64(len(b)-23) {
		t.Fatalf("invalid v1 header on %s", m.Subject)
	}
	return catchupKey{b[1], binary.BigEndian.Uint64(b[3:]), binary.BigEndian.Uint64(b[11:])}
}

func catchupRequest(t *testing.T, ch <-chan *nats.Msg, g managed.Grant) (catchupKey, string) {
	t.Helper()
	m := capAwait(t, ch, "broker baseline request")
	k := catchupHeader(t, m)
	var meta struct {
		Grant    managed.Grant
		Seq      uint64
		Baseline bool
	}
	n := int(binary.BigEndian.Uint32(m.Data[19:]))
	ck(t, json.Unmarshal(m.Data[23:23+n], &meta))
	if k.id == 0 || k.until == 0 || meta.Grant != g || meta.Seq != 1 || !meta.Baseline || len(m.Data) == 23+n {
		t.Fatalf("wrong baseline request seat=%d seq=%d id=%d", meta.Grant.Seat, meta.Seq, k.id)
	}
	lane := m.Subject[strings.LastIndexByte(m.Subject, '.')+1:]
	t.Logf("broker request lane=%s seat=%d seq=%d baseline=%t bytes=%d op=%d id=%d until_ns=%d", lane, g.Seat, meta.Seq, meta.Baseline, len(m.Data)-23-n, k.op, k.id, k.until)
	return k, lane
}

func catchupACK(t *testing.T, ctx context.Context, ch <-chan *nats.Msg, want catchupKey, code byte) {
	t.Helper()
	for {
		select {
		case m := <-ch:
			got := catchupHeader(t, m)
			if got.id != want.id { // other grant may continue streaming
				continue
			}
			if got != want || len(m.Data) != 23 || m.Data[2] != code {
				t.Fatalf("wrong ACK for %+v: %+v code=%d size=%d", want, got, m.Data[2], len(m.Data))
			}
			t.Logf("broker acki op=%d id=%d until_ns=%d code=%d", got.op, got.id, got.until, m.Data[2])
			return
		case <-ctx.Done():
			t.Fatalf("missing ACK for %+v: %v", want, ctx.Err())
		}
	}
}

// 仅用于异步更新的计数；事件的先后由 channel / 原始回执确定。
func catchupWait(t *testing.T, ctx context.Context, label string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !ok() {
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("waiting for %s: %v", label, ctx.Err())
		}
	}
}

// 独立 loopback NATS/TCP 进程与字面 ACL，真实 Node、managed.Host 和 native 世界
// 同在测试进程。不接玩家 TCP，不强制世界步进或队列溢出，不据此追认历史根因。
func TestCatchupBrokerACK(t *testing.T) {
	for _, tc := range []struct {
		name, secondGrant string
		sameLane          bool
	}{
		{"different_lane_cancel_held_caller", "route-b", false},
		{"same_lane_second_caller_expires", "route-e", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			gc, tcg, oc := conf(t, game), conf(t, gate), conf(t, owner)
			for _, c := range []*r.Config{&gc, &tcg, &oc} {
				c.LegacyPushACK = true // intentionally reproduce the old per-frame ACK window
				c.Peers = slices.DeleteFunc(c.Peers, func(p r.Peer) bool { return p == other })
				c.Capacity = &r.CapacityProfile{Rooms: 1, SeatsPerRoom: 2, BudgetBytes: 1 << 30}
			}
			b := routetest.Start(t, gc, tcg, oc)
			gateNC, ownerNC := b.Connect(t, gate), b.Connect(t, owner)
			reqs, acks := catchupTap(t, gateNC, tcg), catchupTap(t, ownerNC, oc)
			gm, e := r.New(b.Connect(t, game), gc)
			ck(t, e)
			gt, e := r.New(gateNC, tcg)
			ck(t, e)
			on, e := r.New(ownerNC, oc)
			ck(t, e)
			p := &catchupGate{capRPCGate: capRPCGate{listener: &gateway.TCPServer{}, catalog: gc.Catalog, slots: 2}, release: make(chan struct{}), ctx: ctx}
			for i := range p.seats {
				p.seats[i].frames = make(chan gateway.RouteFrame, 16)
			}
			release := sync.OnceFunc(func() { close(p.release) })
			defer release()

			type result struct {
				seq uint64
				err error
			}
			results := [2]chan result{make(chan result, 3), make(chan result, 3)}
			cancelFirst := make(chan context.CancelFunc, 1)
			var freezing atomic.Bool
			push := func(ctx context.Context, f managed.Frame) error {
				if !tc.sameLane && f.Grant.Seat == 1 && f.Seq == 1 {
					var stop context.CancelFunc
					ctx, stop = context.WithCancel(ctx)
					defer stop()
					cancelFirst <- stop // deterministic caller cancellation, not a simulated ACK
				}
				if tc.sameLane && f.Grant.Seat == 2 && f.Seq == 1 {
					var stop context.CancelFunc
					ctx, stop = context.WithTimeout(ctx, 60*time.Millisecond)
					defer stop()
				}
				err := on.Push(ctx, f)
				if err != nil && f.Seq > 1 && freezing.Load() {
					t.Logf("owner Push during Freeze/cleanup: seat=%d seq=%d err=%v", f.Grant.Seat, f.Seq, err)
				}
				if f.Seq <= 3 {
					results[f.Grant.Seat-1] <- result{f.Seq, err}
				}
				return err
			}
			const dir = "../../service/fpsroom/testdata/authority-lane/"
			geom, e := os.ReadFile(dir + "lane.navsource.json")
			ck(t, e)
			mesh, e := os.ReadFile(dir + "lane.navmesh.json")
			ck(t, e)
			var overflow atomic.Uint64
			h, e := managed.New(managed.Config{Instance: owner.Process.Incarnation, Profile: gc.Catalog.Profile(), Push: push,
				LoadMap: func(ctx context.Context, _ managed.Spec) (*fpsroom.AuthorityMap, error) {
					return fpsroom.LoadAuthorityMap(ctx, fpsroom.AuthorityMapConfig{Collision: bytes.NewReader(geom), StaticMesh: bytes.NewReader(mesh), GateID: "lane-shutter", Players: []fpsarena.Vec3{{X: -17.4}, {X: 8}}, Workers: navmanager.Options{QueryWorkers: 1, QueryQueue: 4, BuildWorkers: 1, BuildQueue: 2}})
				}, Simulation: func(context.Context, managed.Spec, *fpsroom.AuthorityMap) managed.SimulationHooks {
					return managed.SimulationHooks{EndStep: func(_ fpsroom.TickTiming, _, disconnects uint64) { overflow.Store(disconnects) }}
				}})
			ck(t, e)
			stop(t, h.Close)
			for _, endpoint := range []struct {
				n *r.Node
				h r.Handlers
			}{{gm, r.Handlers{}}, {gt, r.Handlers{Gate: p, PlayerTCP: p.listener}}, {on, r.Handlers{Owner: h}}} {
				ck(t, endpoint.n.Start(ctx, endpoint.h))
				stop(t, endpoint.n.Close)
			}
			client, e := gm.Owner(owner.Process)
			ck(t, e)
			gateClient, e := gt.Owner(owner.Process)
			ck(t, e)
			s := (&capCluster{catalog: gc.Catalog}).spec(owner, "catchup-ack", 2)
			ref, e := client.Open(ctx, s)
			ck(t, e)
			var grants [2]managed.Grant
			for i, id := range []string{"route-a", tc.secondGrant} {
				seat := i + 1
				g := managed.Grant{GrantID: id, AdmissionID: "admission-" + id, Profile: s.Profile, Group: sessroute.Group, Instance: s.Instance, Ref: ref, Seat: uint64(seat), Version: 1, UntilUnixMilli: s.UntilUnixMilli, Binding: gateway.Binding{PlayerID: int64(100 + seat), SessionID: id, Gate: gate.Process, Game: game.Process, ConnectionNonce: fmt.Sprintf("%032x", seat), BindID: fmt.Sprintf("%032x", seat+2)}}
				_, e = client.Prepare(ctx, g)
				ck(t, e)
				_, e = gm.Gates().InstallGrant(ctx, owner.Process, g, g.AdmissionID)
				ck(t, e)
				grants[i] = g
			}
			checkPush := func(seat int, seq uint64, want error) {
				t.Helper()
				out := capAwait(t, results[seat-1], "owner Node.Push return")
				if out.seq != seq || !errors.Is(out.err, want) {
					t.Fatalf("Push seat=%d seq=%d err=%v; want seq=%d err=%v", seat, out.seq, out.err, seq, want)
				}
				t.Logf("owner Push seat=%d seq=%d err=%v", seat, seq, out.err)
			}
			ck(t, gateClient.Ready(ctx, grants[0]))
			f := capAwait(t, p.seats[0].frames, "Gate accepted first baseline; reply held")
			if f.Seq != 1 || !f.Baseline || f.Grant != p.seats[0].grant() || f.MessageID != gc.Catalog.IDs().FPSFrame {
				t.Fatal("wrong Gate frame at reply barrier")
			}
			t.Logf("Gate DeliverRoute held: seat=%d seq=%d baseline=%t messageID=%d bytes=%d playerTCP=false", f.Grant.Seat, f.Seq, f.Baseline, f.MessageID, len(f.Body))
			first, lane1 := catchupRequest(t, reqs, grants[0])
			ck(t, gateClient.Ready(ctx, grants[1]))
			second, lane2 := catchupRequest(t, reqs, grants[1])
			if first.id == second.id || (lane1 == lane2) != tc.sameLane {
				t.Fatal("unexpected actual broker IDs/lanes", first.id, second.id, lane1, lane2)
			}
			failed := 0
			if tc.sameLane {
				// 请求 2 已到同一 subject，非仅调用了 Publish。整个短截止内没有
				// 进入该席的 Gate API；放行首席后，积压的请求才得到过期回执。
				checkPush(2, 1, context.DeadlineExceeded)
				if len(p.seats[1].frames) != 0 {
					t.Fatal("second Gate callback ran behind blocked handler before release")
				}
				st := on.CapacityStats()
				if st.LiveCalls != 1 || st.Outstanding != 2 || st.Debt != 1 || st.LateACKs != 0 {
					t.Fatalf("same lane before release: live=%d outstanding=%d debt=%d", st.LiveCalls, st.Outstanding, st.Debt)
				}
				t.Logf("same lane held: peer Gate callbacks=0 owner live=%d outstanding=%d debt=%d", st.LiveCalls, st.Outstanding, st.Debt)
				release()
				catchupACK(t, ctx, acks, first, 0)
				checkPush(1, 1, nil)
				catchupACK(t, ctx, acks, second, 6) // v1 DeadlineExceeded
				checkPush(1, 2, nil)
				catchupWait(t, ctx, "settle queued baseline before Freeze", func() bool {
					after := on.CapacityStats()
					return after.LateACKs == st.LateACKs+1 && after.Debt == 0
				})
				t.Logf("before Freeze: expired id=%d lateACKDelta=1 debt=0", second.id)
				if len(p.seats[1].frames) != 0 {
					t.Fatal("expired queued request reached DeliverRoute")
				}
				failed = 1
			} else {
				catchupACK(t, ctx, acks, second, 0)
				checkPush(2, 1, nil)
				checkPush(2, 2, nil)
				select {
				case got := <-results[0]:
					t.Fatalf("unrelated ACK completed held Push: %+v", got)
				default:
				}
				capAwait(t, cancelFirst, "held Push cancel handle")()
				checkPush(1, 1, context.Canceled)
				checkPush(2, 3, nil)
			}
			catchupWait(t, ctx, "one retired stream", func() bool { return h.Stats().StreamFailures == 1 })
			if e = gateClient.Ready(ctx, grants[failed]); !errors.Is(e, managed.ErrGrant) {
				t.Fatalf("retired seat %d Ready = %v", failed+1, e)
			}
			freezing.Store(true)
			cleanup, e := client.Freeze(ctx, s, ref)
			ck(t, e)
			if len(cleanup) != 2 || !slices.Contains(cleanup, grants[0]) || !slices.Contains(cleanup, grants[1]) {
				t.Fatal("incomplete freeze manifest")
			}
			for _, g := range cleanup {
				ck(t, gm.Gates().RevokeGrant(ctx, owner.Process, g, g.AdmissionID))
				ck(t, client.Revoke(ctx, g))
			}
			ck(t, client.End(ctx, s, ref))
			stEnd := on.CapacityStats()
			t.Logf("owner at End: live=%d outstanding=%d debt=%d lateACKs=%d invalidACKs=%d rooms=%d", stEnd.LiveCalls, stEnd.Outstanding, stEnd.Debt, stEnd.LateACKs, stEnd.InvalidACKs, stEnd.ReservedRooms)
			hs := h.Stats()
			if hs.LiveRuns != 0 || hs.StreamFailures != 1 || hs.WorldFailures != 0 || overflow.Load() != 0 {
				t.Fatalf("unexpected End state: %+v queueDisconnects=%d", hs, overflow.Load())
			}
			t.Logf("End: retiredSeat=%d liveRuns=%d streamFailures=%d worldFailures=%d queueDisconnects=%d framesPushed=%d", failed+1, hs.LiveRuns, hs.StreamFailures, hs.WorldFailures, overflow.Load(), hs.FramesPushed)
			fresh := s
			fresh.ID += "-fresh"
			if !tc.sameLane {
				// Freeze 可同时取消健康席正在进行的下一次 Push；先等无关工作结清，
				// 再对唯一被扣住的回执作前后差，不假设整场只有一笔迟到 ACK。
				catchupWait(t, ctx, "only held callback outstanding after End", func() bool {
					st := on.CapacityStats()
					return st.LiveCalls == 0 && st.Outstanding == 1 && st.Debt == 1
				})
				st, gs := on.CapacityStats(), gt.CapacityStats()
				if st.ReservedRooms != 1 || gs.ReservedRooms != 1 || st.ReservedSeats != 2 || gs.ReservedSeats != 2 {
					t.Fatalf("End without terminal ACK: live=%d outstanding=%d debt=%d rooms(owner/gate)=%d/%d", st.LiveCalls, st.Outstanding, st.Debt, st.ReservedRooms, gs.ReservedRooms)
				}
				capWantError(t, client, fresh, r.ErrCapacity)
				if now := h.Stats(); now.LiveRuns != 0 || now.RunRecords != hs.RunRecords {
					t.Fatal("refused cold Open reached Host", now)
				}
				t.Logf("before late ACK: live=%d outstanding=%d debt=%d rooms(owner/gate)=%d/%d freshOpen=ErrCapacity", st.LiveCalls, st.Outstanding, st.Debt, st.ReservedRooms, gs.ReservedRooms)
				release()
				catchupACK(t, ctx, acks, first, 0)
				catchupWait(t, ctx, "late success settled the cancelled Push", func() bool { return on.CapacityStats().LateACKs == st.LateACKs+1 })
			}
			catchupWait(t, ctx, "terminal ACK and released capacity", func() bool {
				st := on.CapacityStats()
				gs := gt.CapacityStats()
				return st.LiveCalls == 0 && st.Outstanding == 0 && st.Debt == 0 && st.InvalidACKs == 0 && st.ReservedRooms == 0 && st.ReservedSeats == 0 && gs.ReservedRooms == 0 && gs.ReservedSeats == 0
			})
			ref, e = client.Open(ctx, fresh)
			ck(t, e)
			ck(t, client.End(ctx, fresh, ref))
			st := on.CapacityStats()
			t.Logf("after settlement: lateACKs=%d invalidACKs=%d outstanding=%d debt=%d freshOpen=ok", st.LateACKs, st.InvalidACKs, st.Outstanding, st.Debt)
		})
	}
}
