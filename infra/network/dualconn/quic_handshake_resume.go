package dualconn

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"io"
	"math"
	"net"
	"sync"
	"sync/atomic"
	"time"
)

// 恢复只在原 Gate 的逻辑 Session 存活期内有效。generation 拒绝乱序完成的旧连接，
// proof 同时绑定最初的 TLS Session 和本次握手，抓取的绑定数据不能跨连接复用。
const resumeQUIC Mode = 4

type quicResume struct {
	master     []byte
	conn       *Conn
	host       string // listener.mu 保护，计入当前来源的 Session 限额。
	mu         sync.Mutex
	generation uint32
}

func resumeProof(master, exporter []byte, generation uint32) []byte {
	h := hmac.New(sha256.New, master)
	h.Write([]byte("roost-dual-quic-resume/1"))
	h.Write(binary.BigEndian.AppendUint32(nil, generation))
	h.Write(exporter)
	return h.Sum(nil)
}

func makeQUICResume(c *Conn, address string, cfg *tls.Config, master []byte, timeout time.Duration) func(context.Context) error {
	var attempts atomic.Uint64
	return func(ctx context.Context) error {
		generation := attempts.Add(1)
		if generation > math.MaxUint32 {
			return ErrCapacity
		}
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		d := &tls.Dialer{Config: cfg}
		raw, err := d.DialContext(ctx, "tcp", address)
		if err != nil {
			return err
		}
		tcp := raw.(*tls.Conn)
		adopted := false
		defer func() {
			if !adopted {
				_ = tcp.Close()
			}
		}()
		stop := context.AfterFunc(ctx, func() { _ = raw.Close() })
		defer stop()
		deadline, _ := ctx.Deadline()
		_ = tcp.SetDeadline(deadline)
		exporter, err := quicSecret(tcp.ConnectionState())
		if err != nil {
			return err
		}
		if err = writeQUICPreface(tcp, resumeQUIC, uint32(generation)); err != nil {
			return err
		}
		id := identify(master)
		if err = writeAll(tcp, append(id[:], resumeProof(master, exporter, uint32(generation))...)); err != nil {
			return err
		}
		if err = expectByte(tcp, byte(resumeQUIC)); err != nil {
			return err
		}
		if !stop() {
			return ctx.Err()
		}
		_ = tcp.SetDeadline(time.Time{})
		if err = c.reattachTCP(ctx, tcp); err != nil {
			return err
		}
		adopted = true
		return nil
	}
}

func (l *quicListener) resumeTCP(tcp *tls.Conn, host string, generation uint32, exporter []byte) bool {
	var id sessionID
	var proof [sha256.Size]byte
	if _, err := io.ReadFull(tcp, id[:]); err != nil {
		return false
	}
	if _, err := io.ReadFull(tcp, proof[:]); err != nil {
		return false
	}
	l.mu.Lock()
	r := l.resumable[id]
	l.mu.Unlock()
	if r == nil || !hmac.Equal(proof[:], resumeProof(r.master, exporter, generation)) || !r.mu.TryLock() {
		return false
	}
	defer r.mu.Unlock()
	if generation <= r.generation {
		return false
	}

	// 只有认证通过且目标 IP 尚有余量才换归属；整个过程沿用原 Session 的总配额。
	l.mu.Lock()
	if l.resumable[id] != r || (r.host != host && l.sessions.hosts[host] >= l.config.MaxSessionsPerIP) {
		l.mu.Unlock()
		return false
	}
	moved := r.host != host
	if moved {
		l.sessions.hosts[host]++
	}
	l.mu.Unlock()

	ctx, cancel := context.WithTimeout(l.ctx, l.config.HandshakeTimeout)
	defer cancel()
	held := &handshakeBarrier{Conn: tcp, ready: make(chan struct{})}
	err := r.conn.reattachTCP(ctx, held)
	if moved {
		l.mu.Lock()
		if err == nil && l.resumable[id] == r {
			l.sessions.releaseHost(r.host)
			r.host = host
		} else {
			l.sessions.releaseHost(host)
		}
		l.mu.Unlock()
	}
	if err != nil {
		return false
	}
	r.generation = generation
	// 先由运行时接管，确认字节必须早于重发的第一条业务消息。
	_ = tcp.SetWriteDeadline(time.Now().Add(l.config.HandshakeTimeout))
	if err = writeAll(tcp, []byte{byte(resumeQUIC)}); err != nil {
		_ = held.Close()
		return true
	}
	_ = tcp.SetDeadline(time.Time{})
	held.release()
	return true
}

type handshakeBarrier struct {
	net.Conn
	ready chan struct{}
	once  sync.Once
}

func (c *handshakeBarrier) release()                    { c.once.Do(func() { close(c.ready) }) }
func (c *handshakeBarrier) Read(p []byte) (int, error)  { <-c.ready; return c.Conn.Read(p) }
func (c *handshakeBarrier) Write(p []byte) (int, error) { <-c.ready; return c.Conn.Write(p) }
func (c *handshakeBarrier) Close() error                { err := c.Conn.Close(); c.release(); return err }
