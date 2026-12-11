package fpsroom

import (
	"context"
	"errors"
	"maps"
	"net"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

// Update 是完整应用成功的一帧；Objects 是调用方可保留的独立完整视图，非变更列表。
type Update struct {
	Epoch, Tick uint64
	Objects     map[uint64]fpsrep.Sample
	Events      []fpsarena.Event
	Shots       []fpsarena.Shot // 仅显式协商的表现流；普通 Dial 为空
	// WireBytes 是本次 Read 的整个下行应用帧（4 字节长度、类型、时间戳、复制负载及事件）。不含握手、上行或 TCP/IP 头。
	WireBytes int
	// SourceUnixNano 在该权威步 World.Step 之前采集，包含模拟、投影、排队、编码及传输延迟；只能在同一时钟域比较。
	SourceUnixNano int64
}

// Welcome 是本次握手时的权威水位；不会随 Send 推测性前移。
type Welcome struct {
	Seat, Epoch     uint64
	LastAcceptedSeq uint32
}

// NextInputSeq 给出新动作可用的起始序号；本 epoch 序号耗尽时不返回可用值。
func (w Welcome) NextInputSeq() (uint32, bool) {
	if w.LastAcceptedSeq == ^uint32(0) {
		return 0, false
	}
	return w.LastAcceptedSeq + 1, true
}

// Client 封装一个座席的一条有序流。读写可并行，Close 或 Dial 上下文取消可解除阻塞。
type Client struct {
	conn           net.Conn
	hello          Welcome
	graphics       bool
	stopWatch      func() bool
	readMu, sendMu sync.Mutex
	dec            fpsrep.Decoder
}

// Dial 等待服务端确认并登记座席，不等待 Start 或首个更新。ctx 的生命周期覆盖整个连接。
func Dial(ctx context.Context, addr, token string) (*Client, error) {
	return dial(ctx, addr, token, false)
}

// DialWithShots 明确请求权威发射表现；旧服不支持时握手失败，不重试或降级。
func DialWithShots(ctx context.Context, addr, token string) (*Client, error) {
	return dial(ctx, addr, token, true)
}
func dial(ctx context.Context, addr, token string, graphics bool) (*Client, error) {
	if !validToken(token) {
		return nil, errors.New("fpsroom: invalid token length")
	}
	nc, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: nc, graphics: graphics}
	c.stopWatch = context.AfterFunc(ctx, func() { nc.Close() })
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	if err = nc.SetDeadline(time.Now().Add(handshakeTimeout)); err != nil {
		return nil, err
	}
	hk, wk := hello, welcome
	if graphics {
		hk, wk = shotHello, shotWelcome
	}
	b := frame(hk, len(token))
	copy(b[5:], token)
	if err = writeAll(nc, b); err != nil {
		return nil, err
	}
	p, err := readFrame(nc, wk, 20)
	if err != nil {
		return nil, err
	}
	if len(p) != 20 || be.Uint64(p) == 0 || be.Uint64(p[8:]) == 0 {
		return nil, errWire
	}
	c.hello = Welcome{Seat: be.Uint64(p), Epoch: be.Uint64(p[8:]), LastAcceptedSeq: be.Uint32(p[16:])}
	if err = nc.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	ok = true
	return c, nil
}

// Welcome 返回当前连接成功注册时的座席、epoch 和权威输入水位。
func (c *Client) Welcome() Welcome { return c.hello }

// Read 阻塞至一条完整下行帧已解码并应用。返回解码后状态和对应原始帧的实际长度，不把握手记作更新。
// 断流、错序或非法帧是终止错误；以新的 Dial 获取新基线，不复用旧 Decoder。
func (c *Client) Read() (Update, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	u, err := c.read()
	if err != nil {
		c.Close()
	}
	return u, err
}
func (c *Client) read() (Update, error) {
	kind := updateMsg
	if c.graphics {
		kind = shotUpdate
	}
	p, err := readFrame(c.conn, kind, maxUpdate)
	if err != nil {
		return Update{}, err
	}
	wireBytes := len(p) + 5
	var shots []fpsarena.Shot
	if c.graphics {
		p, shots, err = splitShots(p)
		if err != nil {
			return Update{}, err
		}
	}
	stamp, rep, ev, err := parseUpdate(p, c.hello.Seat)
	if err != nil {
		return Update{}, err
	}
	prev, epoch := c.dec.Tick, c.dec.Epoch
	if err = c.dec.Apply(rep); err != nil {
		return Update{}, err
	}
	t := c.dec.Tick
	if c.dec.Epoch != c.hello.Epoch || t == 0 || t%2 != 0 || (prev != 0 && (t != prev+2 || c.dec.Epoch != epoch)) {
		return Update{}, errWire
	}
	for i, v := range ev {
		if v.Tick < t-1 || v.Tick > t || (i > 0 && v.Tick < ev[i-1].Tick) {
			return Update{}, errWire
		}
	}
	for _, v := range shots {
		if v.Tick < t-1 || v.Tick > t || c.dec.Objects[v.Actor].Kind != fpsarena.Player {
			return Update{}, errWire
		}
	}
	return Update{Epoch: c.dec.Epoch, Tick: t, SourceUnixNano: stamp, WireBytes: wireBytes, Events: ev, Shots: shots, Objects: maps.Clone(c.dec.Objects)}, nil
}

// Send 只提交此连接座席的意图；写入成功不是权威世界接受/命中的回执。
func (c *Client) Send(in fpsarena.Input) error {
	b, e := inputFrame(in)
	if e != nil {
		return e
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if e = c.conn.SetWriteDeadline(time.Now().Add(time.Second)); e == nil {
		e = writeAll(c.conn, b)
	}
	if e != nil {
		c.Close()
	}
	return e
}

// Close 不等待持有读写锁的 goroutine。
func (c *Client) Close() error { c.stopWatch(); return c.conn.Close() }
