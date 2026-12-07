package relay

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// A real framed duplex socket with a deterministic peer. A marker response from the SDK's
// reader proves all preceding callbacks and writes completed; no sleep-based absence assertions.
type dlPeer struct {
	t          *testing.T
	sock       net.Conn
	packets    chan *wire.Packet
	c          *Client
	dials      chan net.Conn
	gen, epoch uint64
}

func dlTake[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case x := <-ch:
		return x
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for peer frame")
		var z T
		return z
	}
}
func dlTicket(p DeliveryPolicy, gen string) Ticket {
	return Ticket{Delivery: p, Room: Room{ID: "room", Delivery: p}, Generation: gen, Incarnation: "inc-a", RelayAddr: "loop:1", Token: "rt2.test"}
}
func dlPair(t *testing.T, opts Options, host bool, configured func(*Client)) (*dlPeer, *Delivery) {
	t.Helper()
	profile := DeliveryRecoverable
	opts.Delivery = profile
	local, remote := net.Pipe()
	dials := make(chan net.Conn, 1)
	dials <- local
	opts.Dial = func(ctx context.Context, _, _ string) (net.Conn, error) {
		select {
		case conn := <-dials:
			return conn, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	p := &dlPeer{dials: dials, t: t, sock: remote, gen: 9007199254740993, epoch: 7, packets: make(chan *wire.Packet, 64)}
	c := NewClient(nil, opts)
	p.c = c
	c.OnControl(505, func(Frame) { _ = c.SendControl(506, 0, nil) })
	if configured != nil {
		configured(c)
	}
	go func() {
		for {
			packet, err := wire.ReadRelay(remote, wire.DefaultMaxPayload)
			if err != nil {
				return
			}
			p.packets <- packet
		}
	}()
	dialed := make(chan error, 1)
	go func() { _, e := c.Connect(context.Background(), dlTicket(profile, "9007199254740993")); dialed <- e }()
	token := dlTake(t, p.packets)
	if token.Flags != 0 || token.MsgID != 0 || token.Seq != 0 || string(token.Payload) != "DL1\nrt2.test" {
		t.Fatalf("token: %+v", token)
	}
	slot := uint32(2)
	if host {
		slot = 1
	}
	p.control(wire.RelayOpWelcome, slot, wire.EncodeRelayWelcome(wire.RelayWelcome{Host: host, HostSlot: 1, Epoch: 7}))
	if err := dlTake(t, dialed); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close(); _ = remote.Close(); dlTake(t, c.Done()) })
	d, err := c.Delivery()
	if err != nil {
		t.Fatal(err)
	}
	msg := p.up(wire.DeliveryResume)
	if msg.Meta.Cursor != 0 || msg.Meta.Stream != "" {
		t.Fatal("missing initial discovery", msg)
	}
	return p, d
}
func (p *dlPeer) control(op, slot uint32, b []byte) {
	p.t.Helper()
	_ = p.sock.SetWriteDeadline(time.Now().Add(3 * time.Second))
	if e := wire.WriteRelay(p.sock, []*wire.Packet{{Flags: wire.FlagRelayControl, MsgID: op, Seq: slot, Payload: b}}, wire.DefaultMaxPayload); e != nil {
		p.t.Fatal(e)
	}
}
func (p *dlPeer) down(kind uint8, m wire.DeliveryMeta, b []byte) {
	p.t.Helper()
	m.Epoch = p.epoch
	m.Generation = p.gen
	p.rawDown(kind, m, b)
}
func (p *dlPeer) rawDown(kind uint8, m wire.DeliveryMeta, b []byte) {
	p.t.Helper()
	data, e := wire.EncodeDelivery(wire.DeliveryMessage{Kind: kind, Meta: m, Body: b})
	if e != nil {
		p.t.Fatal(e)
	}
	p.control(wire.RelayOpDeliveryDown, 0, data)
}
func (p *dlPeer) up(kind uint8) wire.DeliveryMessage {
	p.t.Helper()
	frame := dlTake(p.t, p.packets)
	if frame.MsgID != wire.RelayOpDeliveryUp || frame.Flags != wire.FlagRelayControl || frame.Seq != 0 {
		p.t.Fatalf("not DL1 up: %+v", frame)
	}
	m, e := wire.DecodeDelivery(frame.Payload)
	if e != nil || m.Kind != kind || m.Meta.Epoch != p.epoch || m.Meta.Generation != p.gen {
		p.t.Fatalf("up: %+v %v (wanted kind %d)", m, e, kind)
	}
	return m
}
func (p *dlPeer) barrier() {
	p.t.Helper()
	p.control(505, 0, nil)
	if f := dlTake(p.t, p.packets); f.MsgID != 506 {
		p.t.Fatalf("unexpected pre-marker frame: %+v", f)
	}
}

func TestDL1TicketNegotiation(t *testing.T) {
	for _, p := range []DeliveryPolicy{DeliverySession, DeliveryRecoverable} {
		tkt := dlTicket(p, "1")
		gotReq := make(chan string, 2)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			gotReq <- body["delivery"].(string)
			_ = json.NewEncoder(w).Encode(tkt)
		}))
		defer srv.Close()
		l := NewLobby(srv.URL, StaticGameToken("gt2.test"), srv.Client())
		c, err := l.CreateRoom(context.Background(), CreateRoomRequest{Delivery: p})
		if err != nil || c.Delivery != p || dlTake(t, gotReq) != string(p) {
			t.Fatal(c, err)
		}
		j, err := l.JoinRoom(context.Background(), "room", JoinRoomRequest{Delivery: p})
		if err != nil || j.Generation != "1" || dlTake(t, gotReq) != string(p) {
			t.Fatal(j, err)
		}
		for _, change := range []func(*Ticket){func(x *Ticket) { x.Delivery = "" }, func(x *Ticket) { x.Token = "rt1.bad" }, func(x *Ticket) { x.Token = "DL1\nrt2.x" }, func(x *Ticket) { x.Generation = "01" }, func(x *Ticket) { x.Generation = "0" }, func(x *Ticket) { x.Incarnation = "" }, func(x *Ticket) { x.Room.Delivery = "other" }} {
			x := tkt
			change(&x)
			if _, e := x.deliveryContext(p); !errors.Is(e, ErrDeliveryTicket) {
				t.Fatal("accepted invalid ticket", x, e)
			}
		}
		if _, e := tkt.deliveryContext(DeliveryLegacy); !errors.Is(e, ErrDeliveryTicket) {
			t.Fatal("legacy silently upgraded", e)
		}
	}
	old := Ticket{Token: "rt1.legacy"}
	if _, e := old.deliveryContext(DeliveryLegacy); e != nil {
		t.Fatal(e)
	}
	if _, e := old.deliveryContext(DeliveryRecoverable); e == nil {
		t.Fatal("silent downgrade")
	}
}

func TestDL1ApplyGapBaselineAndDiscovery(t *testing.T) {
	var events, states []uint64
	success := false
	p, d := dlPair(t, Options{}, false, nil)
	p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
		switch m.Kind {
		case wire.DeliveryEvent:
			events = append(events, m.Meta.Cursor)
			return success
		case wire.DeliveryLatest, wire.DeliveryDelta:
			states = append(states, m.Meta.Version)
			return true
		}
		return false
	})
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "resume_required", Stream: "fresh", Cursor: 200}, nil)
	if got := p.up(wire.DeliveryResume).Meta; got.Stream != "fresh" || got.Cursor != 0 {
		t.Fatal(got)
	}
	e := wire.DeliveryMeta{Request: "e-1", Stream: "fresh", Cursor: 1, Msg: 100}
	p.down(wire.DeliveryEvent, e, []byte{1})
	p.barrier()
	if p.c.DeliveryProgress().Applied["fresh"] != 0 {
		t.Fatal("ACK on receipt")
	}
	success = true
	e.Cursor = 3
	p.down(wire.DeliveryEvent, e, nil)
	if m := p.up(wire.DeliveryResume); m.Meta.Cursor != 0 {
		t.Fatal(m)
	}
	p.barrier()
	if len(events) != 1 {
		t.Fatal("gap applied", events)
	}
	e.Cursor = 1
	p.down(wire.DeliveryEvent, e, nil)
	if p.up(wire.DeliveryApplied).Meta.Cursor != 1 {
		t.Fatal("first ACK")
	}
	p.down(wire.DeliveryEvent, e, nil)
	p.up(wire.DeliveryApplied)
	p.barrier()
	if len(events) != 2 {
		t.Fatal("duplicate applied", events)
	}
	e.Cursor = 2
	e.Epoch = p.epoch - 1
	e.Generation = p.gen
	p.rawDown(wire.DeliveryEvent, e, nil)
	e.Epoch = p.epoch
	e.Generation = p.gen - 1
	p.rawDown(wire.DeliveryEvent, e, nil)
	p.barrier()
	if len(events) != 2 {
		t.Fatal("stale frame applied")
	}
	b := wire.DeliveryMeta{Key: "ball:1", Msg: 200, Stream: "fresh", Version: 11, Base: 10}
	p.down(wire.DeliveryDelta, b, nil)
	if m := p.up(wire.DeliveryNeedFull); m.Meta.Key != b.Key {
		t.Fatal(m)
	}
	b.Version = 10
	p.down(wire.DeliveryLatest, b, nil)
	b.Version = 11
	p.down(wire.DeliveryDelta, b, nil)
	p.down(wire.DeliveryLatest, b, nil)
	p.barrier()
	if len(states) != 2 || states[0] != 10 || states[1] != 11 {
		t.Fatal(states)
	}
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "reset", Stream: "fresh"}, nil)
	b.Version = 12
	b.Base = 11
	p.down(wire.DeliveryDelta, b, nil)
	p.up(wire.DeliveryNeedFull)
	p.barrier()
	if len(states) != 2 {
		t.Fatal("stale baseline")
	}
	if e := p.c.SendGame(0, 3, nil); !errors.Is(e, ErrDeliveryMode) {
		t.Fatal(e)
	}
	if e := d.CommitEvent(wire.DeliveryMeta{Request: "forged", Stream: "play", Msg: 1}, nil); !errors.Is(e, ErrNotRoomHost) {
		t.Fatal(e)
	}
}

// 回调对一条事件返回 true 就是玩法已经应用了它。回调里（或回调返回的同时）调了 Close，这个游标也必须
// 出现在 DeliveryProgress 里：进度是和玩法状态一起存盘的，少记一条，恢复后 relay 会把同一条事件再发一次，
// 玩法就应用了两遍。
func TestDL1ProgressKeepsEventAppliedWhileClosing(t *testing.T) {
	p, _ := dlPair(t, Options{}, false, nil)
	p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
		if m.Kind == wire.DeliveryEvent && m.Meta.Cursor == 2 {
			_ = p.c.Close() // 例如这条事件就是“对局结束”
		}
		return m.Kind == wire.DeliveryEvent
	})
	e := wire.DeliveryMeta{Stream: "duel", Cursor: 1, Msg: 100}
	p.down(wire.DeliveryEvent, e, nil)
	if got := p.up(wire.DeliveryApplied).Meta.Cursor; got != 1 {
		t.Fatal(got)
	}
	e.Cursor = 2
	p.down(wire.DeliveryEvent, e, nil)
	dlTake(t, p.c.Done())
	if got := p.c.DeliveryProgress().Applied["duel"]; got != 2 {
		t.Fatalf("gameplay applied event 2 before closing, but the saved progress says %d", got)
	}
}

func TestDL1CandidateReadyFencedByCheckpointAndTail(t *testing.T) {
	p, old := dlPair(t, Options{AutoHostReady: true}, false, nil)
	p.epoch++
	valid := false
	p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
		if m.Kind == wire.DeliveryCheckpoint {
			return valid
		}
		return true
	})
	p.control(wire.RelayOpYouAreHost, 2, wire.EncodeRelayYouAreHost(wire.RelayYouAreHost{Epoch: p.epoch}))
	p.barrier()
	if err := old.SubmitIntent("late", 1, nil); !errors.Is(err, ErrDeliveryStale) {
		t.Fatal(err)
	}
	if err := p.c.HostReady(p.epoch); !errors.Is(err, ErrDeliveryNotReady) {
		t.Fatal(err)
	}
	m := wire.DeliveryMeta{Stream: "authority", Cursor: 40}
	p.down(wire.DeliveryCheckpoint, m, []byte("saved"))
	m.Cursor = 41
	p.down(wire.DeliveryEvent, m, nil)
	m.Code = "caught_up"
	p.down(wire.DeliveryReceipt, m, nil)
	p.barrier()
	valid = true
	m.Cursor = 40
	p.down(wire.DeliveryCheckpoint, m, []byte("saved"))
	m.Cursor = 42
	p.down(wire.DeliveryEvent, m, nil)
	if got := p.up(wire.DeliveryResume).Meta.Cursor; got != 40 {
		t.Fatal(got)
	}
	p.down(wire.DeliveryReceipt, m, nil)
	p.barrier()
	m.Cursor = 41
	p.down(wire.DeliveryEvent, m, nil)
	m.Cursor = 42
	p.down(wire.DeliveryEvent, m, nil)
	p.barrier()
	p.down(wire.DeliveryReceipt, m, nil)
	if p.up(wire.DeliveryReady).Meta.Cursor != 42 {
		t.Fatal("unproven cursor")
	}
	if p.c.IsHost() {
		t.Fatal("Ready alone gave write rights")
	}
	p.control(wire.RelayOpHostChanged, 2, wire.EncodeRelayHostChanged(wire.RelayHostChanged{Epoch: p.epoch, Account: "candidate"}))
	p.barrier()
	if !p.c.IsHost() {
		t.Fatal("no promotion")
	}
}

// 候选在恢复流上的进度是它连续应用到的权威游标，不是席位流的 Applied。玩法暂时应用不了某条权威事件时，
// 追平边界到了也不能 Ready；之后玩法显式 Resume 恢复流，必须从那个权威游标续读，relay 才能把缺的那一段
// 重放出来。从 0 或席位游标续读会落在检查点之前，relay 只能回答 gap，候选只剩超时一条路。
func TestDL1CandidateRetriesRecoveryFromItsAuthorityCursor(t *testing.T) {
	p, _ := dlPair(t, Options{}, false, nil)
	p.epoch++
	able := false
	p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool { return m.Kind != wire.DeliveryEvent || able })
	p.control(wire.RelayOpYouAreHost, 2, wire.EncodeRelayYouAreHost(wire.RelayYouAreHost{Epoch: p.epoch}))
	m := wire.DeliveryMeta{Stream: "authority", Cursor: 40}
	p.down(wire.DeliveryCheckpoint, m, []byte("saved"))
	m.Cursor = 41
	p.down(wire.DeliveryEvent, m, nil) // 玩法此刻应用不了
	boundary := m
	boundary.Code = "caught_up"
	p.down(wire.DeliveryReceipt, boundary, nil)
	p.barrier() // 边界到了，但没有可以自动重试的依据
	d, err := p.c.Delivery()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Ready(41); !errors.Is(err, ErrDeliveryNotReady) {
		t.Fatal("Ready past an unapplied authority event:", err)
	}
	able = true
	if err := d.Resume("authority"); err != nil {
		t.Fatal(err)
	}
	if got := p.up(wire.DeliveryResume).Meta; got.Stream != "authority" || got.Cursor != 40 {
		t.Fatalf("the candidate has applied the authority log through 40, but resumed %q from %d", got.Stream, got.Cursor)
	}
	p.down(wire.DeliveryEvent, m, nil)
	p.down(wire.DeliveryReceipt, boundary, nil)
	p.barrier()
	// relay 收到恢复流上的 Resume 就作废此前给出的边界并重新给一次：新边界到达之前本地也不能 Ready。
	if err := d.Resume("authority"); err != nil {
		t.Fatal(err)
	}
	if got := p.up(wire.DeliveryResume).Meta.Cursor; got != 41 {
		t.Fatal(got)
	}
	if err := d.Ready(41); !errors.Is(err, ErrDeliveryNotReady) {
		t.Fatal("Ready on a boundary the relay has withdrawn:", err)
	}
	p.down(wire.DeliveryReceipt, boundary, nil)
	p.barrier()
	if err := d.Ready(41); err != nil {
		t.Fatal(err)
	}
	if got := p.up(wire.DeliveryReady).Meta.Cursor; got != 41 {
		t.Fatal(got)
	}
}

// relay 对恢复流上游标落在检查点之前或尾部之后的 Resume 只回答 gap：它不重放，已经给出的追平边界照旧有效，
// 也不会再发一次 caught_up。候选不能因为这条 gap 丢掉自己已经证实的边界，否则再也等不到可以 Ready 的时刻。
func TestDL1CandidateKeepsBoundaryWhenRecoveryResumeIsOutOfRange(t *testing.T) {
	p, _ := dlPair(t, Options{}, false, nil)
	p.epoch++
	p.c.OnDelivery(func(d *Delivery, m wire.DeliveryMessage) bool {
		if m.Kind == wire.DeliveryCheckpoint {
			_ = d.Resume("authority") // 检查点还没应用：候选在恢复流上没有权威游标，这条 Resume 从 0 起
		}
		return m.Kind == wire.DeliveryCheckpoint || m.Kind == wire.DeliveryEvent
	})
	p.control(wire.RelayOpYouAreHost, 2, wire.EncodeRelayYouAreHost(wire.RelayYouAreHost{Epoch: p.epoch}))
	m := wire.DeliveryMeta{Stream: "authority", Cursor: 5}
	p.down(wire.DeliveryCheckpoint, m, []byte("saved"))
	if got := p.up(wire.DeliveryResume).Meta; got.Stream != "authority" || got.Cursor != 0 {
		t.Fatal(got)
	}
	m.Cursor = 6
	p.down(wire.DeliveryEvent, m, nil)
	m.Code = "caught_up"
	p.down(wire.DeliveryReceipt, m, nil)
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Stream: "authority", Code: "gap", Cursor: 5}, nil)
	p.barrier()
	d, err := p.c.Delivery()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Ready(6); err != nil {
		t.Fatalf("the relay still holds the boundary at 6 and will not repeat it, but Ready returned: %v", err)
	}
	if got := p.up(wire.DeliveryReady).Meta.Cursor; got != 6 {
		t.Fatal(got)
	}
}

// relay 只认“最近一次追平边界”上的 Ready。候选在恢复流上的 Resume 让它重放并重新给边界；在那之前到达的 Ready
// 得到 not_ready。重新给出的边界到达、候选也确实应用到那里时，必须能再 Ready 一次——上一次已经发过不算数。
func TestDL1CandidateReadiesAgainOnAReissuedBoundary(t *testing.T) {
	p, _ := dlPair(t, Options{AutoHostReady: true}, false, nil)
	p.epoch++
	p.c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
		return m.Kind == wire.DeliveryCheckpoint || m.Kind == wire.DeliveryEvent
	})
	p.control(wire.RelayOpYouAreHost, 2, wire.EncodeRelayYouAreHost(wire.RelayYouAreHost{Epoch: p.epoch}))
	m := wire.DeliveryMeta{Stream: "authority", Cursor: 40}
	p.down(wire.DeliveryCheckpoint, m, []byte("saved"))
	m.Cursor = 41
	p.down(wire.DeliveryEvent, m, nil)
	boundary := m
	boundary.Code = "caught_up"
	p.down(wire.DeliveryReceipt, boundary, nil)
	if got := p.up(wire.DeliveryReady).Meta.Cursor; got != 41 {
		t.Fatal(got)
	}
	// relay 此时正在为一条更早的 Resume 重放：这次 Ready 被拒，重放（对候选全是重复）之后边界重新给出。
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "not_ready"}, nil)
	p.down(wire.DeliveryEvent, m, nil)
	p.down(wire.DeliveryReceipt, boundary, nil)
	p.control(505, 0, nil)
	if got := p.up(wire.DeliveryReady).Meta.Cursor; got != 41 {
		t.Fatal(got)
	}
	if f := dlTake(t, p.packets); f.MsgID != 506 {
		t.Fatalf("unexpected frame after the second Ready: %+v", f)
	}
}

// 本地校验与 relay 的准入是同一份规则：共享样例里 relay 会拒绝的每一条，客户端都在写 socket 之前
// 返回 ErrInvalidPacket，Outbox 也不接纳；relay 会受理的，本地校验不拦。
func TestDL1LocalValidationFollowsRelayAdmission(t *testing.T) {
	data, err := os.ReadFile("../spec/relay-delivery-admission.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name string            `json:"name"`
		Kind uint8             `json:"kind"`
		Meta wire.DeliveryMeta `json:"meta"`
		Body int               `json:"body"`
		OK   bool              `json:"ok"`
	}
	if err := json.Unmarshal(data, &rows); err != nil || len(rows) == 0 {
		t.Fatal("shared admission vectors:", err)
	}
	for _, row := range rows {
		err := validatePublication(row.Kind, row.Meta, row.Body)
		if row.OK && err != nil || !row.OK && !errors.Is(err, wire.ErrInvalidPacket) {
			t.Errorf("%s: local validation returned %v, relay admits=%v", row.Name, err, row.OK)
		}
	}

	// 走公开接口再确认一遍：这些发布 relay 都答 rejected，现在一个字节也不发。
	p, d := dlPair(t, Options{}, true, nil)
	q, err := NewDeliveryOutbox(d, OutboxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	ball := wire.DeliveryMeta{Msg: 203, Stream: "play", Key: "ball", Version: 2}
	event := wire.DeliveryMeta{Request: "e-1", Stream: "play", Msg: 201}
	edit := func(m wire.DeliveryMeta, change func(*wire.DeliveryMeta)) wire.DeliveryMeta {
		change(&m)
		return m
	}
	noType := edit(ball, func(m *wire.DeliveryMeta) { m.Msg = 0 })
	both := edit(ball, func(m *wire.DeliveryMeta) { m.Target, m.Group = 2, "g" })
	longKey := edit(ball, func(m *wire.DeliveryMeta) { m.Key = strings.Repeat("球", 43) }) // 129 字节
	noStream := edit(event, func(m *wire.DeliveryMeta) { m.Stream = "" })
	reserved := edit(event, func(m *wire.DeliveryMeta) { m.Stream = wire.DeliveryAuthorityStream })
	control := edit(event, func(m *wire.DeliveryMeta) { m.Request = "e\n1" })
	for what, err := range map[string]error{
		"delta without a base":           d.PublishDelta(ball, nil),
		"latest without a message type":  d.PublishLatest(noType, nil),
		"latest for a seat and a group":  d.PublishLatest(both, nil),
		"latest with an over-long key":   d.PublishLatest(longKey, nil),
		"event without a stream":         d.CommitEvent(noStream, nil),
		"event on the reserved stream":   d.CommitEvent(reserved, nil),
		"event with a control character": d.CommitEvent(control, nil),
		"transient above the TTL cap":    d.EmitTransient(wire.DeliveryMeta{Msg: 204, TTL: wire.DeliveryMaxTTL + 1}, nil),
		"checkpoint without a body":      d.Checkpoint(8, nil),
		"queued delta without a base":    q.PublishDelta(ball, nil),
		"queued event without a stream":  q.CommitEvent(noStream, nil),
	} {
		if !errors.Is(err, wire.ErrInvalidPacket) {
			t.Errorf("%s: err=%v, want a local refusal", what, err)
		}
	}
	if n, _, _ := q.Pending(); n != 0 {
		t.Fatal("refused publications were queued:", n)
	}
	p.barrier() // 以上都没有写 socket
}

// 状态的 after 是“这个席位在该流上先应用到第几条”。各席的流序号从自己获得读权时起算，互不相同，
// 所以它只能配单席 Target：广播或组发布带 after，序号较小的席位永远等不到。relay 对这样的发布答
// rejected；客户端在本地就拒绝，不写 socket，Outbox 也不接纳。
func TestDL1StateAfterNeedsSingleSeatTarget(t *testing.T) {
	p, d := dlPair(t, Options{}, true, nil)
	q, err := NewDeliveryOutbox(d, OutboxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer q.Close()
	state := wire.DeliveryMeta{Msg: 203, Stream: "play", Key: "ball", Version: 2, After: 1}
	spark := wire.DeliveryMeta{Msg: 204, Stream: "play", TTL: 100, After: 1}
	for _, tc := range []struct {
		name   string
		target uint32
		group  string
		stream string
	}{{"broadcast", 0, "", "play"}, {"group", 0, "g", "play"}, {"seat without a stream", 2, "", ""}} {
		s, e := state, spark
		s.Target, s.Group, s.Stream = tc.target, tc.group, tc.stream
		e.Target, e.Group, e.Stream = tc.target, tc.group, tc.stream
		delta := s
		delta.Base = 1
		for what, err := range map[string]error{
			"Latest": d.PublishLatest(s, nil), "Delta": d.PublishDelta(delta, nil), "Transient": d.EmitTransient(e, nil),
			"queued Latest": q.PublishLatest(s, nil), "queued Delta": q.PublishDelta(delta, nil),
		} {
			if !errors.Is(err, wire.ErrInvalidPacket) {
				t.Fatalf("%s %s with after=1: err=%v; no single seat's cursor can satisfy it", tc.name, what, err)
			}
		}
	}
	if n, _, _ := q.Pending(); n != 0 {
		t.Fatal("refused state was queued:", n)
	}
	p.barrier() // 以上都没有写 socket
	state.Target, spark.Target = 2, 2
	if err := q.PublishLatest(state, nil); err != nil {
		t.Fatal(err)
	}
	if err := q.Flush(); err != nil {
		t.Fatal(err)
	}
	if m := p.up(wire.DeliveryLatest).Meta; m.After != 1 || m.Target != 2 {
		t.Fatal(m)
	}
	if err := d.EmitTransient(spark, nil); err != nil {
		t.Fatal(err)
	}
	if m := p.up(wire.DeliveryTransient).Meta; m.After != 1 || m.Target != 2 {
		t.Fatal(m)
	}
}

// relay 有几种拒绝不带 request、也不对应某条流：没有检查点时拒绝主动转交（need_checkpoint），分片上传期间
// 房间变了而作废的基线（stale，或房间还没稳定时的 not_ready）。它们都是给玩法的通知：原样交到回调，
// 不是协议错误，连接、角色和句柄都不变，玩法照常补做（先存检查点再转交、按当前任期重发基线）。
func TestDL1RequestlessRefusalsReachTheGame(t *testing.T) {
	var codes []string
	record := func(c *Client) {
		c.OnDelivery(func(_ *Delivery, m wire.DeliveryMessage) bool {
			if m.Kind == wire.DeliveryReceipt {
				codes = append(codes, m.Meta.Code)
			}
			return false
		})
	}
	transfer := func(p *dlPeer) {
		t.Helper()
		if err := p.c.Transfer(2, nil); err != nil {
			t.Fatal(err)
		}
		if f := dlTake(t, p.packets); f.MsgID != wire.RelayOpTransfer || f.Seq != 2 {
			t.Fatalf("expected the transfer: %+v", f)
		}
	}
	p, d := dlPair(t, Options{}, true, record)
	transfer(p)
	p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: "need_checkpoint"}, nil)
	p.barrier()
	if !slices.Equal(codes, []string{"need_checkpoint"}) || !p.c.IsHost() {
		t.Fatalf("refused transfer: receipts %v, host=%v", codes, p.c.IsHost())
	}
	if err := d.Checkpoint(0, []byte("saved")); err != nil { // 同一条句柄：存检查点，再转交
		t.Fatal(err)
	}
	p.up(wire.DeliveryCheckpoint)
	transfer(p)

	codes = nil
	p, d = dlPair(t, Options{}, false, record)
	state := wire.DeliveryMeta{Msg: 203, Key: "ball", Version: 1}
	for _, code := range []string{"stale", "not_ready"} {
		if err := d.PublishLatest(state, []byte{1}); err != nil {
			t.Fatal(err)
		}
		p.up(wire.DeliveryLatest)
		p.down(wire.DeliveryReceipt, wire.DeliveryMeta{Code: code}, nil)
		p.barrier()
		state.Version++
	}
	if !slices.Equal(codes, []string{"stale", "not_ready"}) {
		t.Fatalf("voided baselines: receipts %v", codes)
	}
	if _, err := p.c.Delivery(); err != nil {
		t.Fatal("a requestless refusal ended the session:", err)
	}
}

func TestDL1PublicCommands(t *testing.T) {
	p, d := dlPair(t, Options{}, true, nil)
	meta := wire.DeliveryMeta{Request: "event", Stream: "duel", Msg: 101, Group: "g"}
	call := func(kind uint8, err error) wire.DeliveryMessage {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return p.up(kind)
	}
	call(wire.DeliveryGroup, d.SetGroup("g", []uint32{2}))
	call(wire.DeliveryEvent, d.CommitEvent(meta, []byte{0, 255}))
	meta = wire.DeliveryMeta{Stream: "duel", Msg: 101, Group: "g", Key: "ball", Version: 4}
	call(wire.DeliveryLatest, d.PublishLatest(meta, []byte{1}))
	meta.Base = 4
	meta.Version = 5
	call(wire.DeliveryDelta, d.PublishDelta(meta, nil))
	call(wire.DeliveryTransient, d.EmitTransient(wire.DeliveryMeta{Stream: "duel", Msg: 101, Group: "g", TTL: 20}, nil))
	call(wire.DeliveryCheckpoint, d.Checkpoint(8, []byte("opaque")))
	call(wire.DeliveryRejectIntent, d.RejectIntent(2, "i"))
	call(wire.DeliveryQuery, d.Query("i"))
	p2, m := dlPair(t, Options{}, false, nil)
	if e := m.SubmitIntent("i", 7, []byte("intent")); e != nil {
		t.Fatal(e)
	}
	if got := p2.up(wire.DeliveryIntent); got.Meta.Request != "i" || string(got.Body) != "intent" {
		t.Fatal(got)
	}
}
