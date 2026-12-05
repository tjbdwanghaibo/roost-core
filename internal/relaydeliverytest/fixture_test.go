// Package relaydeliverytest exercises the public Relay boundary, not an in-memory fanout.
package relaydeliverytest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 固定线客户端独立于新 SDK 与服务端 DL1 编解码；旧 RS 帧头及签票使用公开 API。
const (
	opUp     = 86
	opDown   = 71
	event    = 2
	latest   = 3
	applied  = 6
	resume   = 7
	receipt  = 12
	eventID  = 1101
	latestID = 1102
	stream   = "play"
	key      = "ball:7:spawn1:pose"
	policy   = "match-rules-v1"
	bootID   = "tcp-regression-boot"
	ioLimit  = 5 * time.Second
)

type meta struct {
	Request    string   `json:"request,omitempty"`
	Stream     string   `json:"stream,omitempty"`
	Key        string   `json:"key,omitempty"`
	Group      string   `json:"group,omitempty"`
	Code       string   `json:"code,omitempty"`
	Ref        string   `json:"ref,omitempty"`
	Msg        uint32   `json:"msg,omitempty"`
	Target     uint32   `json:"target,omitempty"`
	From       uint32   `json:"from,omitempty"`
	Slots      []uint32 `json:"slots,omitempty"`
	Epoch      uint64   `json:"epoch,string,omitempty"`
	Cursor     uint64   `json:"cursor,string,omitempty"`
	Version    uint64   `json:"version,string,omitempty"`
	Base       uint64   `json:"base,string,omitempty"`
	After      uint64   `json:"after,string,omitempty"`
	Generation uint64   `json:"generation,string,omitempty"`
	TTL        uint32   `json:"ttl,omitempty"`
}

type message struct {
	kind byte
	meta meta
	body []byte
}

func (m message) packet() *wire.Packet {
	j, err := json.Marshal(m.meta)
	if err != nil || len(j) > 4096 {
		panic("invalid fixed-trace metadata")
	}
	p := binary.BigEndian.AppendUint16([]byte{1, m.kind}, uint16(len(j)))
	p = append(append(p, j...), m.body...)
	return &wire.Packet{Flags: wire.FlagRelayControl, MsgID: opUp, Payload: p}
}

func unpack(p *wire.Packet) (message, error) {
	b := p.Payload
	if p.Flags != wire.FlagRelayControl || p.MsgID != opDown || p.Seq != 0 || len(b) < 4 || b[0] != 1 {
		return message{}, fmt.Errorf("not a DL1 down frame: flags=%d op=%d slot=%d bytes=%d", p.Flags, p.MsgID, p.Seq, len(b))
	}
	n := int(binary.BigEndian.Uint16(b[2:4]))
	if n > 4096 || n > len(b)-4 {
		return message{}, fmt.Errorf("bad DL1 meta length %d/%d", n, len(b))
	}
	m := message{kind: b[1], body: b[4+n:]}
	d := json.NewDecoder(bytes.NewReader(b[4 : 4+n]))
	d.DisallowUnknownFields()
	if err := d.Decode(&m.meta); err != nil {
		return message{}, err
	}
	return m, nil
}

// 只在慢席实验暂停第 N 条真实 TCP 的一次服务端 Write，不生成、不筛选、不修改任何输出帧。
// 未暂停的实验使用原生 *net.TCPConn，包括生产环境的 writev 路径。
type writeGate struct {
	armed        atomic.Bool
	hit, release chan struct{}
	once         sync.Once
}

func (g *writeGate) open() { g.once.Do(func() { close(g.release) }) }

type gateConn struct {
	net.Conn
	gate *writeGate
}

func (c *gateConn) Write(b []byte) (int, error) {
	if c.gate.armed.CompareAndSwap(true, false) {
		close(c.gate.hit)
		<-c.gate.release
	}
	return c.Conn.Write(b)
}

type gateListener struct {
	net.Listener
	gate       *writeGate
	ordinal, n int
}

func (l *gateListener) Accept() (net.Conn, error) {
	c, e := l.Listener.Accept()
	if e == nil {
		l.n++
		if l.n == l.ordinal {
			return &gateConn{c, l.gate}, nil
		}
	}
	return c, e
}

type peer struct {
	net.Conn
	r                           *bufio.Reader
	slot                        uint32
	welcome                     wire.RelayWelcome
	up, down, playDown, downAll uint64
}

func (c *peer) send(p *wire.Packet) error {
	if err := c.SetWriteDeadline(time.Now().Add(ioLimit)); err != nil {
		return err
	}
	if err := wire.WriteRelay(c.Conn, []*wire.Packet{p}, domain.DefaultMaxPayloadBytes); err != nil {
		return err
	}
	if p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpPing { // 实验栅栏不是游戏流量。
		c.up += uint64(wire.HeaderSize + len(p.Payload))
	}
	return nil
}
func (c *peer) read() (*wire.Packet, error) {
	if err := c.SetReadDeadline(time.Now().Add(ioLimit)); err != nil {
		return nil, err
	}
	p, err := wire.ReadRelay(c.r, domain.DefaultMaxPayloadBytes)
	if err == nil {
		c.downAll += uint64(wire.HeaderSize + len(p.Payload))
	} // 含建连和栅栏，和服务器累积 Write 实值对账。
	if err == nil && (p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpPong) {
		n := uint64(wire.HeaderSize + len(p.Payload))
		c.down += n
		if p.RelayChannel() == wire.RelayGame || (p.Flags == wire.FlagRelayControl && p.MsgID == opDown && len(p.Payload) >= 4 && (p.Payload[1] == event || p.Payload[1] == latest)) {
			c.playDown += n
		}
	}
	return p, err
}
func send(t testing.TB, c *peer, p *wire.Packet) {
	t.Helper()
	if err := c.send(p); err != nil {
		t.Fatalf("send slot %d: %v", c.slot, err)
	}
}
func read(t testing.TB, c *peer) *wire.Packet {
	t.Helper()
	p, err := c.read()
	if err != nil {
		t.Fatalf("read slot %d: %v", c.slot, err)
	}
	return p
}
func readMessage(t testing.TB, c *peer) message {
	t.Helper()
	p := read(t, c)
	m, err := unpack(p)
	if err != nil {
		t.Fatalf("slot %d: %v (payload=%q)", c.slot, err, p.Payload)
	}
	return m
}
func ping(tag string) *wire.Packet {
	return &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpPing, Payload: []byte(tag)}
}
func pong(p *wire.Packet, tag string) bool {
	return p.Flags == wire.FlagRelayControl && p.MsgID == wire.RelayOpPong && p.Seq == 0 && string(p.Payload) == tag
}

type room struct {
	server     *domain.Server
	addr       string
	capacity   int
	session    bool
	gate       *writeGate
	sockets    []*peer
	seats      []*peer
	admissions atomic.Int32
}

func withRoom(t testing.TB, n int, session bool, slowOrdinal int, fn func(*room)) {
	t.Helper()
	f := &room{capacity: n, session: session}
	config := domain.Config{Instance: "tcp-regression", TokenKey: []byte("local-test-signing-material"), DeliveryBootID: bootID, DeliveryPolicies: map[string]map[uint32]uint32{policy: {eventID: 1 << event, latestID: 1 << latest}}, HostIdleTimeout: time.Minute, IdleTimeout: time.Minute, FramesPerSecond: 2000}
	// Lobby 的外部 RPC 是替身；签票校验、连接代次、生产房间、队列及写循环都是真实的。
	s, err := domain.NewServer(config, nil, domain.AdmissionFunc(func(_ context.Context, a domain.AdmitRequest) error {
		if a.Room != "court" || a.Relay != config.Instance || a.Account == "" || a.Create != (a.Account == "seat-1") {
			return domain.ErrAdmissionDenied
		}
		if session && (a.Delivery != "session" || a.Generation != 1 || a.Policy != policy || a.Incarnation != "court-instance-1" || a.BootID != bootID) {
			return domain.ErrAdmissionDenied
		}
		f.admissions.Add(1)
		return nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	f.server = s
	var ln net.Listener
	ln, err = net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.addr = ln.Addr().String()
	if slowOrdinal != 0 {
		f.gate = &writeGate{hit: make(chan struct{}), release: make(chan struct{})}
		ln = &gateListener{Listener: ln, gate: f.gate, ordinal: slowOrdinal}
	}
	done := make(chan error, 1)
	go func() { done <- s.Serve(ln) }()
	defer func() {
		if f.gate != nil {
			f.gate.open()
		}
		for _, c := range f.sockets {
			_ = c.Close()
		}
		ctx, cancel := context.WithTimeout(context.Background(), ioLimit)
		defer cancel()
		if e := s.Shutdown(ctx); e != nil {
			t.Errorf("shutdown: %v", e)
		}
		if e := <-done; e != nil {
			t.Errorf("serve: %v", e)
		}
	}()
	for i := 1; i <= n; i++ {
		c := f.join(t, i)
		f.seats = append(f.seats, c)
		if i != 1 {
			expectMember(t, f.seats[0], wire.RelayOpMemberJoined, i, c.slot)
		}
	}
	if got := s.Stats(); got.Rooms != 1 || got.Connections != n || f.admissions.Load() != int32(n) {
		t.Fatalf("setup stats %+v admissions=%d, want one room/%d authenticated TCP connections", got, f.admissions.Load(), n)
	}
	fn(f)
}
func (f *room) ticket(t testing.TB, i int, session bool) string {
	t.Helper()
	role := token.RoleMember
	if i == 1 {
		role = token.RoleHost
	}
	cl := token.Claims{Relay: "tcp-regression", Room: "court", Account: fmt.Sprintf("seat-%d", i), Role: role, MaxMembers: f.capacity, ExpiresAt: time.Now().Add(time.Minute)}
	prefix := "rt1."
	if session {
		cl.Delivery, cl.Incarnation, cl.Policy, cl.Generation = "session", "court-instance-1", policy, 1
		prefix = "rt2."
	}
	raw, e := token.Sign([]byte("local-test-signing-material"), cl)
	if e != nil {
		t.Fatal(e)
	}
	if !strings.HasPrefix(raw, prefix) {
		t.Fatalf("signed ticket not %s", prefix)
	}
	return raw
}
func (f *room) dial(t testing.TB, header string) *peer {
	t.Helper()
	sock, e := net.DialTimeout("tcp4", f.addr, ioLimit)
	if e != nil {
		t.Fatal(e)
	}
	c := &peer{Conn: sock, r: bufio.NewReader(sock)}
	f.sockets = append(f.sockets, c)
	send(t, c, &wire.Packet{Payload: []byte(header)})
	return c
}
func (f *room) join(t testing.TB, i int) *peer {
	t.Helper()
	header := f.ticket(t, i, f.session)
	if f.session {
		header = "DL1\n" + header
	}
	c := f.dial(t, header)
	p := read(t, c)
	if p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpWelcome {
		t.Fatalf("seat %d welcome op=%d payload=%x", i, p.MsgID, p.Payload)
	}
	w, e := wire.DecodeRelayWelcome(p.Payload)
	if e != nil || w.Host != (i == 1) || w.HostSlot != 1 || p.Seq != uint32(i) {
		t.Fatalf("seat %d wrong welcome: slot=%d %+v %v", i, p.Seq, w, e)
	}
	c.slot, c.welcome = p.Seq, w
	return c
}
func expectMember(t testing.TB, host *peer, op uint32, account int, slot uint32) {
	t.Helper()
	p := read(t, host)
	m, e := wire.DecodeRelayMember(p.Payload)
	if p.Flags != wire.FlagRelayControl || p.MsgID != op || p.Seq != slot || e != nil || m.Account != fmt.Sprintf("seat-%d", account) {
		t.Fatalf("expected member op=%d slot=%d; got op=%d slot=%d member=%+v err=%v", op, slot, p.MsgID, p.Seq, m, e)
	}
}
