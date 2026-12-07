package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

func (p *dlPeer) nextSocket(gen uint64) *dlPeer {
	a, b := net.Pipe()
	p.t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	q := &dlPeer{t: p.t, c: p.c, sock: b, dials: p.dials, gen: gen, epoch: p.epoch, packets: make(chan *wire.Packet, 64)}
	go func() {
		for {
			v, e := wire.ReadRelay(b, wire.DefaultMaxPayload)
			if e != nil {
				return
			}
			q.packets <- v
		}
	}()
	p.dials <- a
	return q
}
func (p *dlPeer) welcome(slot uint32) {
	p.t.Helper()
	tok := dlTake(p.t, p.packets)
	if string(tok.Payload) != "DL1\nrt2.test" {
		p.t.Fatal("bad retry token")
	}
	p.control(wire.RelayOpWelcome, slot, wire.EncodeRelayWelcome(wire.RelayWelcome{HostSlot: 1, Epoch: p.epoch}))
}

func TestDL1ReconnectRejoinsDiscoversAndFences(t *testing.T) {
	requests := make(chan JoinRoomRequest, 2)
	ticket := dlTicket(DeliveryRecoverable, "9007199254740994")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q JoinRoomRequest
		_ = json.NewDecoder(r.Body).Decode(&q)
		requests <- q
		_ = json.NewEncoder(w).Encode(ticket)
	}))
	defer srv.Close()
	p, d := dlPair(t, Options{Game: "g", Reconnect: ReconnectPolicy{MaxAttempts: 1, MinBackoff: time.Millisecond}}, false, func(c *Client) {
		c.lobby = NewLobby(srv.URL, StaticGameToken("gt2"), srv.Client())
		c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool { return true })
	})
	p.down(wire.DeliveryEvent, wire.DeliveryMeta{Stream: "play", Request: "a", Cursor: 1}, nil)
	p.up(wire.DeliveryApplied)
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "resume_required", Stream: "play"}, nil)
	p.wantResume("play", 1) // still outstanding at disconnect; cannot suppress the next socket
	q := p.nextSocket(p.gen + 1)
	_ = p.sock.Close()
	q.welcome(2)
	if got := dlTake(t, requests); got.Delivery != DeliveryRecoverable || got.Game != "g" {
		t.Fatal(got)
	}
	q.up(wire.DeliveryResume)
	if m := q.up(wire.DeliveryResume).Meta; m.Stream != "play" || m.Cursor != 1 {
		t.Fatal("same seat lost progress", m)
	}
	q.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "resume_required", Stream: "play"}, nil)
	q.barrier() // discovery coalesced with the eager named Resume, with no extra RTT
	if e := d.Resume("play"); !errors.Is(e, ErrDeliveryStale) {
		t.Fatal("old socket resumed", e)
	}
	if e := d.Query("a"); !errors.Is(e, ErrDeliveryStale) {
		t.Fatal("old socket rebound", e)
	}
	q.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "resume_required", Stream: "offline-only", Cursor: 80}, nil)
	if m := q.up(wire.DeliveryResume).Meta; m.Cursor != 0 || m.Stream != "offline-only" {
		t.Fatal(m)
	}
	q.barrier()
	q.control(wire.RelayOpClosed, 0, []byte{byte(wire.RelayReasonRoomClosed)})
	dlTake(t, q.c.Done())
	// Explicitly enter a different incarnation of the same printed room number. No old cursor,
	// versions or sender handle can cross. Rejoin, by contrast, must reject this ticket.
	x := dlTicket(DeliveryRecoverable, "1")
	x.Incarnation = "inc-b"
	ctx, _ := x.deliveryContext(DeliveryRecoverable)
	if ctx.canReplace(q.c.dl.context, true) {
		t.Fatal("rejoin crossed incarnation")
	}
	r := q.nextSocket(1)
	ch := make(chan error, 1)
	go func() { _, e := q.c.Connect(context.Background(), x); ch <- e }()
	r.welcome(2)
	if e := dlTake(t, ch); e != nil {
		t.Fatal(e)
	}
	r.up(wire.DeliveryResume)
	r.barrier()
	if p := q.c.DeliveryProgress(); len(p.Applied) != 0 || p.Incarnation != "inc-b" {
		t.Fatal("reused progress", p)
	}
}

func (p *dlPeer) wantResume(stream string, cursor uint64) {
	p.t.Helper()
	if got := p.up(wire.DeliveryResume).Meta; got.Stream != stream || got.Cursor != cursor {
		p.t.Fatalf("got Resume(%q,%d), want Resume(%q,%d)", got.Stream, got.Cursor, stream, cursor)
	}
}

func TestDL1WarmResumeHintsAndPages(t *testing.T) {
	const arena = "arena"
	p, d := dlPair(t, Options{}, false, func(c *Client) {
		if err := c.RestoreDeliveryProgress(DeliveryProgress{"room", "inc-a", 2, map[string]uint64{arena: 2}}); err != nil {
			t.Fatal(err)
		}
		c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool { return true })
	})
	receipt := func(code, stream string, cursor uint64) {
		p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: code, Stream: stream, Cursor: cursor}, nil)
	}
	apply := func(first, last uint64) {
		for i := first; i <= last; i++ {
			p.down(wire.DeliveryEvent, wire.DeliveryMeta{Stream: arena, Cursor: i}, nil)
			if got := p.up(wire.DeliveryApplied).Meta; got.Stream != arena || got.Cursor != i {
				t.Fatal("wrong applied ACK", got)
			}
		}
	}
	p.wantResume(arena, 2) // immediately after global discovery, before the first server hint
	receipt("resume_required", arena, 400)
	receipt("resume_required", "overtime", 400)
	p.wantResume("overtime", 0)
	receipt("resume_required", "overtime", 400)
	p.barrier()
	apply(3, 18)
	receipt("resume_page", arena, 18)
	p.wantResume(arena, 18)
	receipt("caught_up", arena, 2) // an older boundary does not end the request from 18
	receipt("resume_page", arena, 18)
	receipt("resume_required", arena, 22)
	p.barrier()
	apply(19, 22)
	receipt("caught_up", arena, 22)
	p.barrier() // the boundary ends the request from 18 before the explicit retries start new ones
	for range 2 {
		if err := d.Resume(arena); err != nil {
			t.Fatal(err)
		}
		p.wantResume(arena, 22) // explicit retries are never coalesced
	}
	receipt("resume_required", arena, 50)
	p.barrier()
	for _, end := range []wire.DeliveryMeta{{Code: "caught_up", Cursor: 22}, {Code: "gap", Cursor: 90}} {
		receipt(end.Code, arena, end.Cursor)
		receipt("resume_required", arena, 90)
		p.wantResume(arena, 22) // same point valid again; gap is not a floor
	}
	p.control(wire.RelayOpYouAreMember, 2, wire.EncodeRelayEpoch(p.epoch)) // same epoch, new role serial
	receipt("resume_required", arena, 90)
	p.wantResume(arena, 22)
	if err := d.Resume(arena); !errors.Is(err, ErrDeliveryStale) {
		t.Fatal("old term resume", err)
	}
	p.barrier()
}

// 换主会清掉成员按任期保存的在途请求与基线；换主期间成员按旧任期发出的上行，relay 一律按过期任期拒收。
// HostChanged 确认新任期后，成员要像新连接一样重新开始：发现、每条已知流从自己的已应用游标续读、
// relay 没确认过的累计 ACK 重发。relay 一侧分页到一半的回放没有别的办法继续。
func TestDL1MemberRestartsStreamsAfterHostChange(t *testing.T) {
	p, old := dlPair(t, Options{}, false, func(c *Client) {
		c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool { return true })
	})
	event := func(stream string, n uint64) {
		t.Helper()
		p.down(wire.DeliveryEvent, wire.DeliveryMeta{Stream: stream, Cursor: n}, nil)
		if got := p.up(wire.DeliveryApplied).Meta; got.Stream != stream || got.Cursor != n {
			t.Fatalf("got Applied(%q,%d), want Applied(%q,%d)", got.Stream, got.Cursor, stream, n)
		}
	}
	event("arena", 1)
	event("arena", 2)
	event("bench", 1)
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "applied", Stream: "bench", Cursor: 1}, nil) // only this ACK was confirmed
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "resume_page", Stream: "arena", Cursor: 2}, nil)
	p.wantResume("arena", 2) // next page requested under the old term; the relay will refuse it as stale
	p.epoch++
	p.control(wire.RelayOpHostChanged, 3, wire.EncodeRelayHostChanged(wire.RelayHostChanged{Epoch: p.epoch, Account: "next"}))
	p.control(505, 0, nil) // every frame before the marker's echo was caused by HostChanged alone
	if got := p.up(wire.DeliveryResume).Meta; got.Stream != "" || got.Cursor != 0 {
		t.Fatalf("new term must start with discovery, got Resume(%q,%d)", got.Stream, got.Cursor)
	}
	if got := p.up(wire.DeliveryApplied).Meta; got.Stream != "arena" || got.Cursor != 2 {
		t.Fatalf("unconfirmed ACK not repeated under the new term: Applied(%q,%d)", got.Stream, got.Cursor)
	}
	p.wantResume("arena", 2)
	p.wantResume("bench", 1) // its ACK was confirmed, so only the cursor is resumed
	if f := dlTake(t, p.packets); f.MsgID != 506 {
		t.Fatalf("unexpected extra frame after the restart: %+v", f)
	}
	if err := old.Resume("arena"); !errors.Is(err, ErrDeliveryStale) {
		t.Fatal("old term handle resumed", err)
	}
	event("arena", 3) // the stream is live again under the new term
	p.barrier()
}

// Drive the framed writer without a reader/heartbeat so encode failures and delayed
// socket errors can be placed exactly on either side of a connection handoff.
func dlResumeWriter(t *testing.T, c *Client, conn net.Conn) *Delivery {
	t.Helper()
	ctx, err := dlTicket(DeliveryRecoverable, "1").deliveryContext(DeliveryRecoverable)
	if err != nil {
		t.Fatal(err)
	}
	s := &session{netConn: conn, dl: ctx, welcome: Welcome{Slot: 2, Epoch: 7}}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = s
	c.installDeliveryLocked(s)
	c.setWelcomeLocked(s.welcome)
	d, err := c.deliveryLocked()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

type dlResumeConn struct {
	net.Conn
	write func([]byte) (int, error)
}

func (s dlResumeConn) Write(b []byte) (int, error) { return s.write(b) }

func TestDL1ResumeFailedWriteDoesNotPoisonHints(t *testing.T) {
	c := NewClient(nil, Options{})
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	writes := 0
	d := dlResumeWriter(t, c, dlResumeConn{a, func(b []byte) (int, error) { writes++; return len(b), nil }})
	limit := c.opts.MaxPayloadBytes
	c.opts.MaxPayloadBytes = 1 // same deterministic local error before every socket write
	for range 2 {
		if err := d.resume("arena", resumeHint, 0); !errors.Is(err, wire.ErrPacketTooBig) {
			t.Fatalf("failed send suppressed later hint: %v", err)
		}
	}
	c.opts.MaxPayloadBytes = limit
	if err := d.resume("arena", resumeHint, 0); err != nil || writes != 1 {
		t.Fatalf("missing successful retry: writes=%d err=%v", writes, err)
	}
	c.opts.MaxPayloadBytes = 1
	if err := d.Resume("arena"); !errors.Is(err, wire.ErrPacketTooBig) {
		t.Fatalf("explicit retry: %v", err)
	}
	c.opts.MaxPayloadBytes = limit
	if err := d.resume("arena", resumeHint, 0); err != nil || writes != 1 {
		t.Fatalf("failed explicit retry lost outstanding success: writes=%d err=%v", writes, err)
	}
}

// The only other hint arrives while the first named send is still pending. A local
// rejection leaves the socket usable: the waiting hint itself must produce the frame.
func TestDL1ResumeInFlightHintRetriesLocalRejection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewClient(nil, Options{})
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		var uplink bytes.Buffer
		d := dlResumeWriter(t, c, dlResumeConn{a, uplink.Write})
		first, hint := make(chan error, 1), make(chan error, 1)
		started, release := make(chan struct{}), make(chan struct{})
		go func() {
			first <- d.resumeNamed("arena", resumeHint, 0, func(cursor uint64) error {
				close(started)
				<-release
				limit := c.opts.MaxPayloadBytes
				c.opts.MaxPayloadBytes = 1
				defer func() { c.opts.MaxPayloadBytes = limit }()
				return d.send(wire.DeliveryResume, wire.DeliveryMeta{Stream: "arena", Cursor: cursor}, nil)
			})
		}()
		<-started
		go func() { hint <- d.resume("arena", resumeHint, 0) }()
		synctest.Wait() // the hint has run to its wait (or incorrectly returned), not just been scheduled
		close(release)
		if err := <-first; !errors.Is(err, wire.ErrPacketTooBig) {
			t.Fatal("first send did not fail locally", err)
		}
		if err := <-hint; err != nil {
			t.Fatal("in-flight hint failed", err)
		}
		frame, err := wire.ReadRelay(&uplink, wire.DefaultMaxPayload)
		if err != nil {
			t.Fatalf("in-flight hint never retried: %v", err)
		}
		m, err := wire.DecodeDelivery(frame.Payload)
		if err != nil || m.Kind != wire.DeliveryResume || m.Meta.Stream != "arena" || m.Meta.Cursor != 0 || uplink.Len() != 0 {
			t.Fatalf("want exactly one Resume(arena,0); got %+v, remaining=%d, err=%v", m, uplink.Len(), err)
		}
	})
}

func TestDL1ResumeInFlightHintSeesSocketFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := NewClient(nil, Options{})
		a, b := net.Pipe()
		defer a.Close()
		defer b.Close()
		writes := 0
		d := dlResumeWriter(t, c, dlResumeConn{a, func(p []byte) (int, error) { writes++; return a.Write(p) }})
		first, hint := make(chan error, 1), make(chan error, 1)
		go func() { first <- d.resume("arena", resumeHint, 0) }()
		synctest.Wait() // blocked in the real pipe Write
		go func() { hint <- d.resume("arena", resumeHint, 0) }()
		synctest.Wait()
		_ = b.Close() // the failed write also closes the client's end of the socket
		err1, err2 := <-first, <-hint
		if !errors.Is(err1, io.ErrClosedPipe) || !errors.Is(err2, io.ErrClosedPipe) || writes != 2 {
			t.Fatalf("hint silently coalesced a failed write: first=%v hint=%v writes=%d", err1, err2, writes)
		}
	})
}

func TestDL1ResumeOldWriteFailureAfterNewSuccess(t *testing.T) {
	c := NewClient(nil, Options{WriteTimeout: time.Minute})
	a, b := net.Pipe()
	t.Cleanup(func() { _ = a.Close(); _ = b.Close() })
	started := make(chan struct{})
	old := dlResumeWriter(t, c, dlResumeConn{a, func(payload []byte) (int, error) {
		close(started)
		return a.Write(payload) // blocks until the old peer is closed
	}})
	done := make(chan error, 1)
	go func() { done <- old.Resume("arena") }()
	dlTake(t, started)
	x, y := net.Pipe()
	t.Cleanup(func() { _ = x.Close(); _ = y.Close() })
	writes := 0
	d := dlResumeWriter(t, c, dlResumeConn{x, func(p []byte) (int, error) { writes++; return len(p), nil }})
	if err := d.resume("arena", resumeHint, 0); err != nil || writes != 1 {
		t.Fatalf("old request leaked across socket: writes=%d err=%v", writes, err)
	}
	_ = b.Close()
	if err := dlTake(t, done); err == nil {
		t.Fatal("old write unexpectedly succeeded")
	}
	if err := d.resume("arena", resumeHint, 0); err != nil || writes != 1 {
		t.Fatalf("late failure erased newer success: writes=%d err=%v", writes, err)
	}
}

// relay 按自己的单帧上限（缺省 64 KiB）断开发来超大帧的连接，与客户端能收多大的帧无关。
// 所以上行按“编码后的 DL1 信封是否超过 DL1 帧上限”决定：没超过发单帧；超过的 Latest / Checkpoint 分片，
// 每片都不超过帧上限；其余 kind 不能分片，本地报错，不写 socket。
func TestDL1UplinkHonoursRelayFrameLimit(t *testing.T) {
	const relayFrame = 64 << 10
	for _, tc := range []struct {
		name  string
		opts  Options
		frame int
	}{{"default", Options{}, relayFrame}, {"configured", Options{DeliveryFrameBytes: 8 << 10}, 8 << 10}} {
		t.Run(tc.name, func(t *testing.T) {
			p, d := dlPair(t, tc.opts, true, nil)
			meta := wire.DeliveryMeta{Key: "ball", Msg: 3, Version: 1}
			envelope := func(body int) int {
				t.Helper()
				m := meta
				m.Epoch, m.Generation = p.epoch, p.gen
				b, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: m, Body: make([]byte, body)})
				if err != nil {
					t.Fatal(err)
				}
				return len(b)
			}
			fits := tc.frame - envelope(0) // 信封恰好等于帧上限的正文长度
			send := func(body int) (ops []uint32, total int) {
				t.Helper()
				blob := bytes.Repeat([]byte{7}, body)
				errs := make(chan error, 1)
				go func() { errs <- d.PublishLatest(meta, blob) }()
				var assembler wire.DeliveryAssembler
				for {
					pkt := dlTake(t, p.packets)
					if len(pkt.Payload) > tc.frame {
						t.Fatalf("a %d-byte envelope went out as a %d-byte frame; the relay's limit is %d", envelope(body), len(pkt.Payload), tc.frame)
					}
					ops = append(ops, pkt.MsgID)
					complete := pkt.Payload
					if pkt.MsgID == wire.RelayOpDeliveryChunkUp {
						var err error
						if complete, err = assembler.Push(pkt.Payload, 0, time.Now()); err != nil {
							t.Fatal(err)
						}
					}
					if complete != nil {
						m, err := wire.DecodeDelivery(complete)
						if err != nil || m.Kind != wire.DeliveryLatest || !bytes.Equal(m.Body, blob) {
							t.Fatalf("baseline did not survive: %v", err)
						}
						if err := dlTake(t, errs); err != nil {
							t.Fatal(err)
						}
						return ops, len(complete)
					}
				}
			}
			if ops, n := send(fits); len(ops) != 1 || ops[0] != wire.RelayOpDeliveryUp || n != tc.frame {
				t.Fatalf("an envelope of exactly the frame limit must be one plain frame: ops=%v bytes=%d", ops, n)
			}
			meta.Version++
			if ops, n := send(fits + 1); len(ops) != 2 || ops[0] != wire.RelayOpDeliveryChunkUp || n != tc.frame+1 {
				t.Fatalf("one byte over the frame limit must be chunked: ops=%v bytes=%d", ops, n)
			}
			meta.Version++
			if ops, _ := send(3 * tc.frame); len(ops) < 4 {
				t.Fatalf("large baseline: ops=%v", ops)
			}
			// 事件不能分片，基线信封不能超过协议硬上限：都在本地拒绝，之后的标记帧前没有任何上行。
			if err := d.CommitEvent(wire.DeliveryMeta{Request: "big", Stream: "play", Msg: 1}, make([]byte, tc.frame)); !errors.Is(err, wire.ErrPacketTooBig) {
				t.Fatalf("oversize event: %v", err)
			}
			meta.Version++
			if err := d.PublishLatest(meta, make([]byte, wire.DeliveryMaxAssembly)); !errors.Is(err, wire.ErrPacketTooBig) {
				t.Fatalf("baseline above the protocol cap: %v", err)
			}
			p.barrier()
		})
	}
}

// relay 重组一条上行基线的预算是 min(384 KiB, snapshot_max_bytes + 8192)，分片集超过预算它就按协议错误断开
// 连接。没有单独配置基线上限时，客户端的上限跟着 SnapshotMaxBytes（要与 relay 的 snapshot_max_bytes 一致）走：
// 信封恰好等于预算的基线分片发出，多一个字节就在本地拒绝，不写 socket。
func TestDL1BaselineLimitFollowsRelayAssemblyBudget(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   Options
		budget int
	}{
		{"default relay", Options{}, 256<<10 + 8192},
		{"smaller snapshot_max_bytes", Options{SnapshotMaxBytes: 64 << 10}, 64<<10 + 8192},
		{"snapshot_max_bytes above the protocol cap", Options{SnapshotMaxBytes: 1 << 20}, wire.DeliveryMaxAssembly},
		{"explicit baseline limit", Options{DeliveryBaselineMaxBytes: 100 << 10}, 100 << 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, d := dlPair(t, tc.opts, true, nil)
			meta := wire.DeliveryMeta{Key: "ball", Msg: 3, Version: 1, Epoch: p.epoch, Generation: p.gen}
			header, err := wire.EncodeDelivery(wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: meta})
			if err != nil {
				t.Fatal(err)
			}
			fits := tc.budget - len(header) // 信封恰好等于预算的正文长度
			if err := d.PublishLatest(meta, make([]byte, fits)); err != nil {
				t.Fatalf("a baseline of exactly the relay's budget (%d bytes): %v", tc.budget, err)
			}
			var relay wire.DeliveryAssembler
			for full := []byte(nil); full == nil; {
				pkt := dlTake(t, p.packets)
				if pkt.MsgID != wire.RelayOpDeliveryChunkUp {
					t.Fatalf("expected a chunk: %+v", pkt.MsgID)
				}
				if full, err = relay.Push(pkt.Payload, tc.budget, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			meta.Version++
			if err := d.PublishLatest(meta, make([]byte, fits+1)); !errors.Is(err, wire.ErrPacketTooBig) {
				t.Fatalf("a %d-byte baseline was written (err=%v); the relay reassembles at most %d bytes and disconnects on more", tc.budget+1, err, tc.budget)
			}
			p.barrier()
		})
	}
}

func TestDL1ChunkedBaselinesAtomicBoundAndNoInterleave(t *testing.T) {
	const frame = 180
	p, d := dlPair(t, Options{MaxPayloadBytes: frame, DeliveryBaselineMaxBytes: 4096}, true, nil)
	blob := bytes.Repeat([]byte{0xff, 0, 1}, 470)
	errs := make(chan error, 2)
	go func() { errs <- d.PublishLatest(wire.DeliveryMeta{Key: "ball", Msg: 3, Version: 5}, blob) }()
	go func() { errs <- d.Checkpoint(7, blob) }()
	var assembler wire.DeliveryAssembler
	seen := map[uint8]bool{}
	for len(seen) < 2 {
		pkt := dlTake(t, p.packets)
		if pkt.MsgID != wire.RelayOpDeliveryChunkUp || pkt.Seq != 0 || len(pkt.Payload) > frame {
			t.Fatal("invalid chunk", pkt)
		}
		complete, e := assembler.Push(pkt.Payload, 4096, time.Now())
		if e != nil {
			t.Fatal("interleaved fragments", e)
		}
		if complete != nil {
			x, e := wire.DecodeDelivery(complete)
			if e != nil || !bytes.Equal(x.Body, blob) {
				t.Fatal("bad assembly", e)
			}
			seen[x.Kind] = true
		}
	}
	if !seen[wire.DeliveryCheckpoint] || !seen[wire.DeliveryLatest] || dlTake(t, errs) != nil || dlTake(t, errs) != nil {
		t.Fatal(seen)
	}
	if e := d.CommitEvent(wire.DeliveryMeta{Request: "oversize-event", Stream: "play", Msg: 1}, blob); !errors.Is(e, wire.ErrPacketTooBig) {
		t.Fatal(e)
	}
	if e := d.Checkpoint(1, make([]byte, 4096)); !errors.Is(e, wire.ErrPacketTooBig) {
		t.Fatal("cap excludes meta", e)
	}
	calls := make(chan []byte, 3)
	p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool { calls <- m.Body; return true })
	v := wire.DeliveryMessage{Kind: wire.DeliveryLatest, Meta: wire.DeliveryMeta{Key: "ball", Version: 9, Generation: p.gen, Epoch: p.epoch}, Body: blob}
	data, e := wire.EncodeDelivery(v)
	if e != nil {
		t.Fatal(e)
	}
	parts, e := wire.SplitDelivery(data, frame, 4096)
	if e != nil {
		t.Fatal(e)
	}
	for _, part := range parts[:len(parts)-1] {
		p.control(wire.RelayOpDeliveryChunkDown, 0, part)
	}
	p.barrier()
	if len(calls) != 0 {
		t.Fatal("applied a partial baseline")
	}
	p.control(wire.RelayOpDeliveryChunkDown, 0, parts[len(parts)-1])
	if !bytes.Equal(dlTake(t, calls), blob) {
		t.Fatal("wrong state body")
	}
	// Reconnect between fragments. A continuation alone must be rejected without delivery.
	p.control(wire.RelayOpDeliveryChunkDown, 0, parts[0])
	p.barrier()
	_ = p.sock.Close()
	dlTake(t, p.c.Done())
	q := p.nextSocket(p.gen)
	done := make(chan error, 1)
	go func() {
		_, e := q.c.Connect(context.Background(), dlTicket(DeliveryRecoverable, "9007199254740993"))
		done <- e
	}()
	q.welcome(1)
	if e := dlTake(t, done); e != nil {
		t.Fatal(e)
	}
	q.up(wire.DeliveryResume)
	closed := make(chan Disconnect, 1)
	q.c.OnDisconnected(func(x Disconnect) { closed <- x })
	q.control(wire.RelayOpDeliveryChunkDown, 0, parts[1])
	if x := dlTake(t, closed); x.Reason != wire.RelayReasonProtocol {
		t.Fatal(x)
	}
	if len(calls) != 0 {
		t.Fatal("spliced sockets")
	}
}
