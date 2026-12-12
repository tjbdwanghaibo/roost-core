package mobads

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const period = 20 * time.Millisecond
const maxPacket = 65536

// 每帧一次 Write，4 字节长度前缀也计入应用层下行；不等同于 TCP 包或网卡突发。
func writePacket(c net.Conn, raw []byte) error {
	b := make([]byte, len(raw)+4)
	be.PutUint32(b, uint32(len(raw)))
	copy(b[4:], raw)
	n, err := c.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	return err
}
func readPacket(c net.Conn) ([]byte, error) {
	var h [4]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		return nil, err
	}
	n := be.Uint32(h[:])
	if n == 0 || n > maxPacket {
		return nil, fmt.Errorf("bad packet size %d", n)
	}
	b := make([]byte, n)
	_, err := io.ReadFull(c, b)
	return b, err
}

type peer struct {
	net.Conn
	seat    int
	stream  stream
	pending []intent
}
type request struct {
	kind byte
	p    *peer
	cmd  intent
}

const (
	join byte = iota + 1
	leave
	command
)

type server struct {
	addr      string
	keys      [seats + 1][16]byte
	listener  net.Listener
	ctx       context.Context
	cancel    context.CancelFunc
	in        chan request
	start     chan struct{}
	durations chan chan []time.Duration
	stopped   chan error
	wg        sync.WaitGroup
	mu        sync.Mutex
	conns     map[net.Conn]bool
}

func listen(fight bool) (*server, error) {
	r, err := newRoom(fight)
	if err != nil {
		return nil, err
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &server{addr: l.Addr().String(), listener: l, ctx: ctx, cancel: cancel, in: make(chan request, 128), start: make(chan struct{}, 1), durations: make(chan chan []time.Duration), stopped: make(chan error, 1), conns: map[net.Conn]bool{}}
	for seat := 1; seat <= seats; seat++ {
		rand.Read(s.keys[seat][:])
	}
	s.wg.Add(1)
	go s.accept()
	go func() { s.stopped <- s.run(r) }()
	return s, nil
}
func (s *server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.ctx.Err() != nil {
			s.mu.Unlock()
			c.Close()
			return
		}
		s.conns[c] = true
		s.mu.Unlock()
		s.wg.Add(1)
		go s.readClient(c)
	}
}
func (s *server) post(q request) bool {
	select {
	case s.in <- q:
		return true
	case <-s.ctx.Done():
		return false
	}
}
func (s *server) readClient(c net.Conn) {
	defer s.wg.Done()
	defer func() { c.Close(); s.mu.Lock(); delete(s.conns, c); s.mu.Unlock() }()
	// 不接受客户端自报席位。夹具在 TCP 外发一次随机票据，重连按票据绑定原席；非生产鉴权。
	c.SetReadDeadline(time.Now().Add(30 * time.Second))
	var key [16]byte
	if _, err := io.ReadFull(c, key[:]); err != nil {
		return
	}
	seat := 0
	for i := 1; i <= seats; i++ {
		if key == s.keys[i] {
			seat = i
			break
		}
	}
	if seat == 0 {
		return
	}
	p := &peer{Conn: c, seat: seat}
	if !s.post(request{kind: join, p: p}) {
		return
	}
	defer s.post(request{kind: leave, p: p})
	for {
		var b [7]byte
		c.SetReadDeadline(time.Now().Add(30 * time.Second))
		if _, err := io.ReadFull(c, b[:]); err != nil {
			return
		}
		cmd, err := parseIntent(b[:])
		if err != nil {
			return
		}
		if !s.post(request{command, p, cmd}) {
			return
		}
	}
}
func (s *server) close() error {
	s.cancel()
	s.listener.Close()
	s.mu.Lock()
	for c := range s.conns {
		c.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
	return <-s.stopped
}
func (s *server) run(r *room) error {
	var peers [seats + 1]*peer
	var epochs [seats + 1]uint32
	var ticks <-chan time.Time
	var elapsed []time.Duration
	send := func(p *peer, v [units + 1]bool) error {
		raw, err := p.stream.encode(r, p.seat, v)
		if err != nil {
			return err
		}
		p.SetWriteDeadline(time.Now().Add(time.Second))
		if err = writePacket(p.Conn, raw); err != nil {
			p.Close()
			peers[p.seat] = nil
		}
		return nil
	}
	for {
		select {
		case <-s.ctx.Done():
			return nil
		case <-s.start:
			if ticks != nil {
				return fmt.Errorf("already running")
			}
			clk := time.NewTicker(period)
			defer clk.Stop()
			ticks = clk.C
		case ch := <-s.durations:
			ch <- append([]time.Duration(nil), elapsed...)
		case q := <-s.in:
			p := q.p
			switch q.kind {
			case join:
				if old := peers[p.seat]; old != nil {
					old.Close()
				}
				epochs[p.seat]++
				p.stream.epoch = epochs[p.seat]
				peers[p.seat] = p
				if err := send(p, r.sight((p.seat-1)/5)); err != nil {
					return err
				}
			case leave:
				if peers[p.seat] == p {
					peers[p.seat] = nil
				}
			case command:
				if peers[p.seat] == p && len(p.pending) < 8 {
					p.pending = append(p.pending, q.cmd)
				}
			}
		case <-ticks:
			at := time.Now()
			r.tick++
			clear(r.hits[:])
			for seat := 1; seat <= seats; seat++ {
				p := peers[seat]
				if p != nil && len(p.pending) > 0 {
					if err := r.apply(seat, p.pending[0]); err != nil {
						return err
					}
					p.pending = p.pending[1:]
				}
			}
			vision := [2][units + 1]bool{r.sight(0), r.sight(1)}
			for _, p := range peers {
				if p != nil {
					if err := send(p, vision[(p.seat-1)/5]); err != nil {
						return err
					}
				}
			}
			elapsed = append(elapsed, time.Since(at))
		}
	}
}
