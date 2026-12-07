//go:build linux

package lockstep100

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/robot"
	"github.com/tjbdwanghaibo/roost-core/robot/transport"
)

const (
	fixtureN              = 100
	clientIP              = "10.237.83.2"
	serverIP              = "10.237.83.1"
	fixtureDNS            = "gate.lockstep100.test"
	inputID        uint32 = 100
	ackID          uint32 = 101
	catchID        uint32 = 301
	liveID         uint32 = 302
	reliableID     uint32 = 303
	fixtureMatchID        = "fixed-room-v1"
)

// This private message exists only on the AF_UNIX control socket. It must never
// be added to the output schema, command line, child environment or logs.
type bootMessage struct {
	Mode      string
	Port      int
	PublicKey string
	CA        []byte
	Tickets   [fixtureN]string
}
type timedSeq struct {
	Seq uint32 `json:"seq"`
	NS  int64  `json:"ns"`
}
type issue struct {
	NS     int64  `json:"ns"`
	Reason string `json:"reason"`
}
type closeEvent struct {
	NS       int64  `json:"ns"`
	Reason   string `json:"reason"`
	Expected bool   `json:"expected"`
	Side     string `json:"side"`
}
type pathStats struct {
	Begin             int64         `json:"before_ns"`
	NS                int64         `json:"ns"`
	Mode              dualconn.Mode `json:"mode"`
	Active            dualconn.Mode `json:"active"`
	Switches          uint64        `json:"switches"`
	Compact           bool          `json:"compact_kcp"`
	QUIC              bool          `json:"quic"`
	TCPRead           *uint64       `json:"current_tcp_read_bytes,omitempty"`
	TCPWritten        *uint64       `json:"current_tcp_written_bytes,omitempty"`
	BulkRescueThrough uint64        `json:"bulk_rescue_through"`
}

func observePath(begin int64, s *dualconn.Stats) *pathStats {
	if s == nil {
		return nil
	}
	p := &pathStats{Begin: begin, NS: fns(), Mode: s.Mode, Active: s.Active, Switches: s.Switches, Compact: s.CompactKCP, QUIC: s.QUIC, BulkRescueThrough: s.BulkTCPRescueThrough}
	if s.Diagnostics && s.TCPLocalAddr != "" {
		p.TCPRead = &s.TCPBytesRead
		p.TCPWritten = &s.TCPBytesWritten
	}
	return p
}
func (s *pathStats) protocol() string {
	if s == nil || s.Mode != dualconn.Hybrid {
		return ""
	}
	if s.QUIC {
		return "quic"
	}
	if s.Compact {
		return "kcp"
	}
	return ""
}
func tookTCP(p ...*pathStats) bool {
	for _, s := range p {
		if s != nil && (s.Active == dualconn.TCP || s.Switches > 0) {
			return true
		}
	}
	return false
}
func packetSeq(seq uint32) []byte {
	b := make([]byte, 9)
	b[0] = 9
	binary.LittleEndian.PutUint64(b[1:], uint64(seq))
	return b
}
func inputSeq(b []byte) (uint32, bool) {
	if len(b) != 9 || b[0] != 9 {
		return 0, false
	}
	n := binary.LittleEndian.Uint64(b[1:])
	return uint32(n), n >= 1 && n <= 200
}
func freshHex(n int) (string, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return hex.EncodeToString(b), err
}
func seatName(i int) string { return "ls100-seat-" + strconv.Itoa(i) }

type pathCuts struct {
	Prior *pathStats `json:"pre_deadline_path,omitempty"`
	Cut   *pathStats `json:"deadline_path,omitempty"`
	Tail  *pathStats `json:"tail_path,omitempty"`
}

func (c *pathCuts) set(which int, p *pathStats) {
	switch which {
	case 0:
		c.Prior = p
	case 1:
		c.Cut = p
	case 2:
		c.Tail = p
	}
}

// Deadline inference only uses observations that bound the requested time. A
// first positive observation after the cutoff is ambiguous, even 1 ns later.
func deadlineFallback(d int64, server, client pathCuts, initial ...*pathStats) *bool {
	if d <= 0 {
		return nil
	}
	for _, p := range append(initial, server.Prior, client.Prior, server.Cut, client.Cut) {
		if p != nil && p.NS <= d && tookTCP(p) {
			v := true
			return &v
		}
	}
	if server.Cut != nil && client.Cut != nil && server.Cut.Begin >= d && client.Cut.Begin >= d && !tookTCP(server.Cut, client.Cut) {
		v := false
		return &v
	}
	return nil
}

type srvSeat struct {
	pathCuts

	Admission  uint64     `json:"admission,omitempty"`
	Generation uint64     `json:"generation,omitempty"`
	Join       int64      `json:"join_ns,omitempty"`
	Closed     int64      `json:"closed_ns,omitempty"`
	Cause      string     `json:"close_cause,omitempty"`
	Initial    *pathStats `json:"before_ack,omitempty"`
	Final      *pathStats `json:"closed_path,omitempty"`
	Written    *int64     `json:"logical_written_bytes,omitempty"`
	Received   []timedSeq `json:"input_received"`
	Accepted   []timedSeq `json:"input_accepted"`
	Errors     []issue    `json:"errors"`
}
type fixtureGate struct {
	mu      sync.Mutex
	seats   [fixtureN]srvSeat
	tickets map[string]int
	names   sync.Map
	rt      *gateway.TCPRuntime
	room    *gameRoom
	server  *gateway.TCPServer
	mode    string
	refs    [fixtureN]gateway.ConnectionSession // retained only for this admission's bounded endpoint samples
	bound   int
	all     chan struct{}
}

func sessionPath(s gateway.ConnectionSession) (*pathStats, *gateway.TCPConnectionDiagnostic) {
	source, ok := s.(interface {
		Diagnostic() gateway.TCPConnectionDiagnostic
	})
	if !ok {
		return nil, nil
	}
	begin := fns()
	d := source.Diagnostic()
	return observePath(begin, d.Dual), &d
}
func (g *fixtureGate) samplePaths(which int) {
	g.mu.Lock()
	refs := g.refs
	g.mu.Unlock()
	for i, ref := range refs {
		if ref != nil {
			p, _ := sessionPath(ref)
			g.mu.Lock()
			g.seats[i].pathCuts.set(which, p)
			g.mu.Unlock()
		}
	}
}
func seatIndex(s gateway.Session) (int, error) {
	p := s.Principal()
	i := int(p.PlayerID)
	if i < 1 || i > fixtureN || p.ServerID != 1 || p.SessionID != seatName(i) {
		return 0, errors.New("fixture identity mismatch")
	}
	return i - 1, nil
}
func (g *fixtureGate) authenticate(_ context.Context, ticket string, addr net.Addr) (gateway.Principal, error) {
	host, _, err := net.SplitHostPort(addr.String())
	if err != nil || host != clientIP {
		return gateway.Principal{}, gateway.ErrUnauthenticated
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	i, ok := g.tickets[ticket]
	if !ok {
		return gateway.Principal{}, gateway.ErrUnauthenticated
	}
	delete(g.tickets, ticket)
	return gateway.Principal{PlayerID: int64(i), ServerID: 1, SessionID: seatName(i)}, nil
}
func (g *fixtureGate) BeforeACK(_ context.Context, s gateway.ConnectionSession, _ string) error {
	i, err := seatIndex(s)
	if err != nil {
		return err
	}
	p, _ := sessionPath(s)
	g.mu.Lock()
	defer g.mu.Unlock()
	r := &g.seats[i]
	if r.Admission != 0 || s.Admission() == 0 || s.Generation() == 0 {
		return errors.New("duplicate or missing seat lifetime")
	}
	g.refs[i] = s
	r.Admission = s.Admission()
	r.Generation = s.Generation()
	r.Initial = p
	if p.protocol() != g.mode {
		return errors.New("negotiated mode mismatch")
	}
	return nil
}
func (g *fixtureGate) AfterACK(_ context.Context, s gateway.ConnectionSession) error {
	i, err := seatIndex(s)
	if err != nil {
		return err
	}
	if _, dup := g.names.LoadOrStore(nettransport.SessionID(s.Admission()), s.Principal().SessionID); dup {
		return errors.New("duplicate admission")
	}
	if err = g.room.attach(i+1, s.Admission()); err != nil {
		g.names.Delete(nettransport.SessionID(s.Admission()))
		return err
	}
	g.mu.Lock()
	g.seats[i].Join = fns()
	g.bound++
	if g.bound == fixtureN {
		close(g.all)
	}
	g.mu.Unlock()
	return nil
}
func (g *fixtureGate) Closed(s gateway.ConnectionSession) {
	i, err := seatIndex(s)
	if err != nil {
		return
	}
	ns := fns()
	p, d := sessionPath(s)
	g.names.Delete(nettransport.SessionID(s.Admission()))
	g.mu.Lock()
	r := &g.seats[i]
	r.Closed = ns
	r.Final = p
	if d != nil {
		r.Written = &d.WrittenBytes
		r.Cause = d.CloseCause
		if r.Cause == "" && d.Dual != nil {
			r.Cause = d.Dual.CloseCause
		}
	}
	g.mu.Unlock()
	g.room.detach(i+1, s.Admission())
}
func (g *fixtureGate) dispatch(_ context.Context, s gateway.Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (result any, err error) {
	i, err := seatIndex(s)
	if err != nil {
		return nil, err
	}
	at := fns()
	cs, ok := s.(gateway.ConnectionSession)
	if !ok {
		return nil, errors.New("missing live admission")
	}
	defer func() {
		if err != nil {
			g.mu.Lock()
			g.seats[i].Errors = append(g.seats[i].Errors, issue{fns(), "game dispatch: " + err.Error()})
			g.mu.Unlock()
		}
	}()
	if id == catchID && kind == wire.PayloadLockstep {
		return nil, g.room.command(i+1, cs.Admission(), payload)
	}
	if id != inputID || kind != wire.PayloadProtobuf {
		return nil, errors.New("unexpected game route")
	}
	n, ok := inputSeq(payload)
	if !ok {
		return nil, errors.New("invalid input body")
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	r := &g.seats[i]
	r.Received = append(r.Received, timedSeq{n, at})
	if r.Admission != cs.Admission() || r.Join == 0 || len(r.Accepted) >= 200 || (len(r.Accepted) > 0 && r.Accepted[len(r.Accepted)-1].Seq >= n) {
		return nil, errors.New("unbound or repeated input")
	}
	r.Accepted = append(r.Accepted, timedSeq{n, fns()})
	return &gateway.TCPResponse{MessageID: ackID, Sequence: seq, Payload: payload}, nil
}
func (g *fixtureGate) start(mode, privateDir string, b *bootMessage) error {
	g.mode = mode
	g.tickets = map[string]int{}
	g.all = make(chan struct{})
	for i := range b.Tickets {
		ticket, err := freshHex(32)
		if err != nil {
			return err
		}
		b.Tickets[i] = ticket
		g.tickets[ticket] = i + 1
	}
	b.Mode = mode
	cfg := gateway.DefaultTCPConfig()
	// Enable per-session logical WrittenBytes on both arms. The rolling trace
	// itself is not a lossless event stream and is deliberately not exported.
	trace, e := gateway.NewTCPWriteTrace(64)
	if e != nil {
		return e
	}
	cfg.WriteTrace = trace
	cfg.Enabled = true
	cfg.Addr = net.JoinHostPort(serverIP, "0")
	cfg.MaxConnections = fixtureN
	cfg.MaxConnectionsPerIP = fixtureN
	cfg.MaxHandshakes = fixtureN
	dc := gateway.DualConfig{Addr: cfg.Addr, Diagnostics: true, MaxSessions: fixtureN, MaxSessionsPerIP: fixtureN}
	switch mode {
	case "kcp":
		private, public, err := dualconn.GenerateKey()
		if err != nil {
			return err
		}
		dc.PrivateKey = private
		b.PublicKey = public
		cfg.Dual = dc
	case "quic":
		ca, cert, key, err := runCertificate(privateDir)
		if err != nil {
			return err
		}
		// Start loads the TLS key pair synchronously. Do not leave server key
		// material on disk during capture, nor on a failed start.
		defer os.Remove(key)
		defer os.Remove(cert)
		b.CA = ca
		cfg.QUIC = gateway.QUICConfig{DualConfig: dc, TLSCertFile: cert, TLSKeyFile: key}
	default:
		return errors.New("unknown fixture transport")
	}
	g.rt = gateway.NewTCPRuntime(func(_ uint32, v any) ([]byte, error) {
		b, ok := v.([]byte)
		if !ok {
			return nil, errors.New("expected encoded bytes")
		}
		return b, nil
	}, cfg.LoginTimeout)
	newSender := func(id uint32) (*lockstep.TCPSender, error) {
		return lockstep.NewTCPSenderWithFlush(id, wire.DefaultMaxPayload, func(id nettransport.SessionID) (string, bool) {
			s, ok := g.names.Load(id)
			if !ok {
				return "", false
			}
			return s.(string), true
		}, g.rt.PushLockstepSession, g.rt.PushLockstepSessionWritten, g.rt.FlushLockstepSessionWritten)
	}
	live, err := newSender(liveID)
	if err != nil {
		return err
	}
	reliable, err := newSender(reliableID)
	if err != nil {
		return err
	}
	g.room, err = newGameRoom(live, reliable, embeddedTrace, fns)
	if err != nil {
		return err
	}
	g.server, err = gateway.NewTCPServer(cfg, g.dispatch, gateway.AuthenticatorFunc(g.authenticate))
	if err != nil {
		return err
	}
	if err = g.server.ConnectRuntime(g.rt); err != nil {
		return err
	}
	if err = g.server.ConnectHandshake(g); err != nil {
		return err
	}
	if err = g.server.Start(); err != nil {
		return err
	}
	endpoint := g.server.DualAddr()
	if mode == "quic" {
		endpoint = g.server.QUICAddr()
	}
	p, err := boundPort(endpoint)
	if err != nil {
		return err
	}
	if _, err = boundPort(g.server.Addr()); err != nil {
		return err
	}
	b.Port = p
	return nil
}
func boundPort(a net.Addr) (int, error) {
	if a == nil {
		return 0, errors.New("missing fixture listener")
	}
	h, p, err := net.SplitHostPort(a.String())
	if err != nil || h != serverIP {
		return 0, errors.New("wrong fixture bind address")
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return 0, errors.New("missing bound port")
	}
	return n, nil
}
func runCertificate(dir string) (ca []byte, certPath, keyPath string, err error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return
	}
	now := time.Now()
	root := &x509.Certificate{Subject: pkix.Name{CommonName: "one-run lockstep100 root"}, SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, root, root, pub, priv)
	if err != nil {
		return
	}
	root, err = x509.ParseCertificate(der)
	if err != nil {
		return
	}
	ca = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	leafPub, leafKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return
	}
	leaf := &x509.Certificate{Subject: pkix.Name{CommonName: fixtureDNS}, SerialNumber: big.NewInt(2), DNSNames: []string{fixtureDNS}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err = x509.CreateCertificate(rand.Reader, leaf, root, leafPub, priv)
	if err != nil {
		return
	}
	certPath = filepath.Join(dir, "public.pem")
	keyPath = filepath.Join(dir, "gate-key.pem")
	if err = os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		return
	}
	der, err = x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		return
	}
	err = os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}), 0600)
	return
}

type appCount struct {
	Bytes    int64 `json:"app_bytes"`
	Messages int64 `json:"app_messages"`
}
type cliSeat struct {
	pathCuts
	Product    *robot.LockstepBotStats `json:"product_stats,omitempty"`
	Seat       int                     `json:"seat"`
	Generation uint64                  `json:"generation,omitempty"`
	Dial       int64                   `json:"dial_ns,omitempty"`
	Auth       int64                   `json:"auth_ack_ns,omitempty"`
	Armed      int64                   `json:"armed_ns,omitempty"`
	Stop       int64                   `json:"intentional_close_ns,omitempty"`
	ReaderEnd  int64                   `json:"reader_end_ns,omitempty"`
	ALPN       string                  `json:"tls_alpn,omitempty"`
	Initial    *pathStats              `json:"after_dial,omitempty"`
	Final      *pathStats              `json:"before_close,omitempty"`
	Up         *appCount               `json:"up,omitempty"`
	Down       *appCount               `json:"down,omitempty"`
	Offered    []timedSeq              `json:"offered"`
	Sent       []timedSeq              `json:"sent"`
	Acks       []timedSeq              `json:"acks"`
	Applied    []frameSample           `json:"applied,omitempty"`
	Snapshots  []snapshotSample        `json:"snapshots,omitempty"`
	Errors     []issue                 `json:"errors"`
	Close      *closeEvent             `json:"close,omitempty"`
	SetupError string                  `json:"setup_error,omitempty"`
}
type playerRun struct {
	mu    sync.Mutex
	r     cliSeat
	conn  transport.Conn
	game  *gameSeat
	wg    sync.WaitGroup
	armed chan struct{}
	alpn  atomic.Pointer[string]
}

func (c *playerRun) fail(s string) {
	c.mu.Lock()
	c.r.Errors = append(c.r.Errors, issue{fns(), s})
	c.mu.Unlock()
}
func (c *playerRun) write(p *wire.Packet) error {
	err := c.conn.WritePackets([]*wire.Packet{p})
	at := fns()
	if err == nil {
		c.mu.Lock()
		c.r.Up.Bytes += int64(len(p.Payload))
		c.r.Up.Messages++
		if p.MsgID == inputID {
			c.r.Sent = append(c.r.Sent, timedSeq{p.Seq, at})
		}
		c.mu.Unlock()
	}
	return err
}
func clientPath(c transport.Conn) *pathStats {
	s, ok := c.(interface{ DualStats() (dualconn.Stats, bool) })
	if !ok {
		return nil
	}
	begin := fns()
	stat, ok := s.DualStats()
	if !ok {
		return nil
	}
	return observePath(begin, &stat)
}
func (c *playerRun) open(ctx context.Context, b *bootMessage, seat int) error {
	c.r.Seat = seat
	c.r.Dial = fns()
	c.armed = make(chan struct{})
	cfg := transport.Config{Endpoint: net.JoinHostPort(serverIP, strconv.Itoa(b.Port)), DialTimeout: 5 * time.Second, MaxPayloadSize: wire.DefaultMaxPayload, Dual: transport.PlayerDualConfig{Mode: dualconn.Hybrid, Diagnostics: true}}
	switch b.Mode {
	case "kcp":
		cfg.Type = transport.PlayerDualType
		cfg.Dual.ServerPublicKey = b.PublicKey
	case "quic":
		cfg.Type = transport.PlayerQUICType
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(b.CA) {
			return errors.New("invalid fixture CA")
		}
		cfg.TLSConfig = &tls.Config{RootCAs: roots, ServerName: fixtureDNS, MinVersion: tls.VersionTLS13, VerifyConnection: func(s tls.ConnectionState) error {
			if len(s.VerifiedChains) == 0 || s.Version != tls.VersionTLS13 || s.NegotiatedProtocol != dualconn.QUICALPN {
				return errors.New("runtime TLS identity/ALPN mismatch")
			}
			p := s.NegotiatedProtocol
			c.alpn.Store(&p)
			return nil
		}}
	default:
		return errors.New("unexpected fixture mode")
	}
	conn, err := transport.Dial(ctx, cfg)
	if err != nil {
		return fmt.Errorf("transport dial: %w", err)
	}
	c.conn = conn
	c.r.Initial = clientPath(conn)
	if c.r.Initial.protocol() != b.Mode {
		return errors.New("runtime transport handshake mismatch")
	}
	if p := c.alpn.Load(); p != nil {
		c.r.ALPN = *p
	}
	ackTimeout := time.AfterFunc(5*time.Second, func() { _ = conn.Close() })
	defer ackTimeout.Stop()
	auth := transport.AuthPacket(b.Tickets[seat-1])
	_, c.r.Generation, err = wire.DecodeAuth(auth.Payload)
	if err != nil {
		return errors.New("auth envelope")
	}
	if err = conn.WritePackets([]*wire.Packet{auth}); err != nil {
		return errors.New("auth write failed")
	}
	ack, err := conn.ReadPacket()
	if err != nil || ack.Flags != 0 || ack.MsgID != transport.AuthMessageID || len(ack.Payload) != 0 {
		return errors.New("no valid authentication ACK")
	}
	if !ackTimeout.Stop() {
		return errors.New("auth deadline elapsed")
	}
	c.r.Auth = fns()
	c.game, err = newGameSeat(seat, func(payload []byte) error {
		return c.write(&wire.Packet{MsgID: catchID, Flags: wire.FlagLockstep, Payload: payload})
	}, fns)
	if err != nil {
		return err
	}
	c.r.Up, c.r.Down = &appCount{}, &appCount{}
	c.wg.Add(1)
	go c.read()
	<-c.armed
	return nil
}
func (c *playerRun) read() {
	defer c.wg.Done()
	defer func() { c.mu.Lock(); c.r.ReaderEnd = fns(); c.mu.Unlock() }()
	c.mu.Lock()
	c.r.Armed = fns()
	c.mu.Unlock()
	close(c.armed)
	for {
		p, err := c.conn.ReadPacket()
		at := fns()
		if err != nil {
			c.mu.Lock()
			c.r.Close = &closeEvent{at, err.Error(), c.r.Stop != 0 && at >= c.r.Stop, "client"}
			c.mu.Unlock()
			return
		}
		if p.MsgID == 0 {
			c.fail("unexpected post-auth control packet")
			return
		} // not application traffic
		c.mu.Lock()
		c.r.Down.Messages++
		c.r.Down.Bytes += int64(len(p.Payload))
		c.mu.Unlock()
		switch {
		case p.Flags == wire.FlagPush|wire.FlagLockstep && (p.MsgID == liveID || p.MsgID == reliableID):
			if err = c.game.receivePush(p.Payload, p.MsgID == reliableID); err != nil {
				c.fail("business apply: " + err.Error())
				return
			}
		case p.Flags == 0 && p.MsgID == ackID:
			n, ok := inputSeq(p.Payload)
			if !ok || n != p.Seq {
				c.fail("mismatched business ACK")
				return
			}
			c.mu.Lock()
			c.r.Acks = append(c.r.Acks, timedSeq{n, at})
			c.mu.Unlock()
		default:
			c.fail("unexpected application packet")
			return
		}
	}
}
func (c *playerRun) inputs(ctx context.Context, start int64) {
	q := make(chan uint32, 200)
	c.wg.Add(2)
	go func() {
		defer c.wg.Done()
		defer close(q)
		for n := uint32(1); n <= 200; n++ {
			at := start + int64(c.r.Seat-1)*500000 + int64(n-1)*50000000
			if !until(ctx, at) {
				return
			}
			c.mu.Lock()
			c.r.Offered = append(c.r.Offered, timedSeq{n, fns()})
			c.mu.Unlock()
			q <- n
		}
	}()
	go func() {
		defer c.wg.Done()
		for n := range q {
			if ctx.Err() != nil {
				return
			}
			if err := c.write(&wire.Packet{MsgID: inputID, Seq: n, Payload: packetSeq(n)}); err != nil {
				c.fail("business input write: " + err.Error())
				return
			}
		}
	}()
}
func (c *playerRun) finish() {
	if c.conn != nil {
		p := clientPath(c.conn)
		c.mu.Lock()
		c.r.Final = p
		c.r.Stop = fns()
		c.mu.Unlock()
		_ = c.conn.Close()
	}
	c.wg.Wait()
	if c.game != nil {
		c.r.Applied, c.r.Snapshots = c.game.samples()
		s := c.game.stats()
		c.r.Product = &s
	}
}
