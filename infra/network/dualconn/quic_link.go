package dualconn

import (
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"github.com/quic-go/quic-go"
)

// 两条 stream 分别背压，一条慢 bulk 不占实时写队列。每条队列有单一生产者
// (Session.run)；每个 writer 和 reader 各至多持有一帧。
const quicQueueSize = 4
const quicReserve = 2 * (quicQueueSize + 2) * (maxQUICFrame + 2)

// QUIC 应用关闭码区分“退出业务 Session”和“释放一条传输路径”。
const sessionFinished quic.ApplicationErrorCode = 0x524f01

type quicLink struct {
	conn    *quic.Conn
	streams [2]*quic.Stream
	out     [2]chan []byte
	once    sync.Once
	paths   quicPaths
}

func newQUICLink(conn *quic.Conn, realtime, bulk *quic.Stream) *quicLink {
	q := &quicLink{conn: conn, streams: [2]*quic.Stream{realtime, bulk}}
	for i := range q.out {
		q.out[i] = make(chan []byte, quicQueueSize)
	}
	return q
}

func (q *quicLink) close() { q.shutdown(0) }
func (q *quicLink) shutdown(code quic.ApplicationErrorCode) {
	q.once.Do(func() {
		_ = q.conn.CloseWithError(code, "")
		q.paths.close()
	})
}

func (q *quicLink) start(c *Conn) {
	for lane, stream := range q.streams {
		c.workers.Go(func() {
			for {
				m, err := readQUICFrame(stream)
				if err == nil && (m.lane != byte(lane) || m.epoch != 1 || m.kind == msgSwitch) {
					err = ErrProtocol
				}
				c.feed(incoming{link: linkUDP, msg: m, err: err})
				if err != nil {
					return
				}
			}
		})
		c.workers.Go(func() {
			for {
				select {
				case <-c.done:
					return
				case <-q.conn.Context().Done():
					return
				case b := <-q.out[lane]:
					// 通知因满队列而停在发送前沿的 Session 可以再写。
					if len(q.out[lane]) == quicQueueSize-1 {
						select {
						case c.wake <- struct{}{}:
						default:
						}
					}
					if err := writeAll(stream, b); err != nil {
						c.feed(incoming{link: linkUDP, err: err})
						return
					}
				}
			}
		})
	}
}

func (q *quicLink) send(m message) bool {
	queue := q.out[m.lane]
	if len(queue) == cap(queue) {
		return false
	}
	queue <- appendQUICFrame(m)
	return true
}

// TLS/TCP 和 QUIC 各自已经验证了来源。只有生效路径可以结束业务 Session。
func (c *Conn) handleSecure(in incoming, now time.Time) error {
	if in.link == linkUDP && c.epoch == 2 {
		return nil
	}
	if in.err != nil {
		if errors.Is(in.err, ErrProtocol) {
			return in.err
		}
		if in.link == linkTCP {
			return c.loseTCP(in.err)
		}
		var appErr *quic.ApplicationError
		if errors.As(in.err, &appErr) && appErr.Remote && appErr.ErrorCode == sessionFinished {
			return io.EOF
		}
		c.udpFailed = true
		return nil
	}
	if in.link == linkUDP {
		c.lastUDP = now
	} else {
		c.lastTCP = now
	}
	return c.receive(in.msg, in.link, now)
}

func newQUICConn(cfg Config, mode Mode, tcp net.Conn, q *quicLink, b *budget) (*Conn, error) {
	if mode < TCP || mode > Hybrid || (mode != UDP && tcp == nil) || (mode == UDP && q == nil) || (mode == TCP && q != nil) {
		return nil, ErrProtocol
	}
	reserve := 0
	if q != nil {
		reserve = quicReserve
	}
	c, err := makeSession(cfg, mode, tcp, b, reserve)
	if err != nil {
		return nil, err
	}
	c.secureStreams, c.quicLink = true, q
	if mode == Hybrid {
		c.recovery = newLinkRecovery()
	}
	if tcp == nil {
		c.local, c.remote = q.conn.LocalAddr(), q.conn.RemoteAddr()
	}
	if mode == Hybrid && q == nil {
		c.active, c.epoch = TCP, 2
	}
	return c, nil
}
