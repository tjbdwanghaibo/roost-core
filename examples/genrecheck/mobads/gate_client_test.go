//go:build mobagate

package mobads

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/frame"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/robot/transport"
	"google.golang.org/protobuf/encoding/protowire"
)

const gateIOTimeout = 5 * time.Second

// 语法合法但从未签发；负例应由 account 会话校验拒绝，而不只是票据语法不对。
const gateUnissuedTicket = "session:1:unissued-mobads-probe"

type probeTarget struct {
	Addr string `json:"addr"`
	Key  string `json:"public_key"`
}

// 下行只量 PushBound 的 RF/RS 两层；不是对 KCP、TCP 或网卡的字节计数。
type gateFrameCount struct {
	Frames int `json:"frames"`
	RF     int `json:"rf_bytes"`
	RS     int `json:"rs_bytes"`
	MaxRF  int `json:"max_rf_frame_bytes"`
	MaxRS  int `json:"max_rs_frame_bytes"`
}

func (n *gateFrameCount) add(rs int) {
	rf := rs - wire.HeaderSize
	n.Frames++
	n.RF += rf
	n.RS += rs
	n.MaxRF = max(n.MaxRF, rf)
	n.MaxRS = max(n.MaxRS, rs)
}

type gatePaths struct {
	Mode       string `json:"negotiated_mode"`
	Compact    bool   `json:"compact_kcp"`
	Migration  bool   `json:"kcp_migration_negotiated"`
	First      string `json:"first_active"`
	Last       string `json:"last_active"`
	UDP        int    `json:"udp_observations"`
	TCP        int    `json:"tcp_observations"`
	Switches   uint64 `json:"switches"`
	Generation uint64 `json:"last_path_generation"`
	Segments   uint64 `json:"kcp_sent_segments"`
	Retransmit uint64 `json:"kcp_retransmits"`
}

func (p *gatePaths) observe(s dualconn.Stats) error {
	if s.Mode != dualconn.Hybrid || !s.CompactKCP || !s.Diagnostics {
		return errors.New("Dual Hybrid compact KCP was not negotiated or diagnostics missing")
	}
	switch s.Active {
	case dualconn.UDP:
		p.Last = "udp_kcp"
		p.UDP++
	case dualconn.TCP:
		p.Last = "tcp"
		p.TCP++
	default:
		return fmt.Errorf("unexpected active Dual path: %d", s.Active)
	}
	if p.First == "" {
		p.First = p.Last
	}
	p.Mode, p.Compact, p.Migration = "hybrid", s.CompactKCP, s.KCPMigration
	p.Switches, p.Generation = s.Switches, s.PathGeneration
	p.Segments, p.Retransmit = s.KCPSentSegments, s.KCPRetransmits
	return nil
}

type gatePeer struct {
	*client  // 复用已验证的 RF Receiver、白名单与真实反馈判据；此 Conn 是 Dual，不是参考 TCP。
	raw      *dualconn.Conn
	paths    *gatePaths
	sequence uint32 // 每条 RS 连接递增，与重连前后持续的 intent.seq 独立。
	end      time.Time
}

func openGatePeer(ctx context.Context, dst probeTarget, seat int, paths *gatePaths) (*gatePeer, error) {
	raw, err := dualconn.Dial(ctx, dualconn.DialOptions{Address: dst.Addr, ServerPublicKey: dst.Key, Mode: dualconn.Hybrid, Diagnostics: true, HandshakeTimeout: gateIOTimeout})
	if err != nil {
		return nil, err
	}
	end, ok := ctx.Deadline()
	if !ok {
		raw.Close()
		return nil, errors.New("missing scene deadline")
	}
	c := &gatePeer{client: &client{Conn: raw, seat: seat, rx: frame.NewReceiver(frame.DefaultLimits())}, raw: raw, paths: paths, end: end}
	if err = paths.observe(raw.Stats()); err == nil {
		err = c.deadline()
	}
	if err != nil {
		raw.Close()
		return nil, err
	}
	return c, nil
}

// 整次逻辑往返共享一个期限，不能靠不停收到旧状态或空增量续期。
func (c *gatePeer) deadline() error {
	d := time.Now().Add(gateIOTimeout)
	if c.end.Before(d) {
		d = c.end
	}
	return c.SetDeadline(d)
}

func (c *gatePeer) packet(id uint32, payload []byte) ([]byte, error) {
	c.sequence++
	return wire.Encode([]*wire.Packet{{MsgID: id, Seq: c.sequence, Payload: payload}}, maxPacket)
}

func (c *gatePeer) send(id uint32, payload []byte) error {
	b, err := c.packet(id, payload)
	if err != nil {
		return err
	}
	n, err := c.Write(b)
	if err == nil && n != len(b) {
		return io.ErrShortWrite
	}
	return err
}

func (c *gatePeer) auth(ticket string) error {
	// setup 已含完整的 account 票据。只包 RS 的新连接代号；不解析、拼接或记录票据。
	p := transport.AuthPacket(ticket)
	return c.send(p.MsgID, p.Payload)
}

func (c *gatePeer) join(ticket string) error {
	if err := c.auth(ticket); err != nil {
		return err
	}
	ack, err := wire.Read(c.raw, maxPacket)
	if err != nil {
		return fmt.Errorf("auth ACK: %w", err)
	}
	if ack.MsgID != transport.AuthMessageID || ack.Flags != 0 || ack.Seq != c.sequence || len(ack.Payload) != 0 {
		return errors.New("wrong RS auth ACK")
	}
	return c.send(gateJoinID, nil) // Empty PB；身份/席位不从客户端自报。
}

func (c *gatePeer) receiveState() (received, error) {
	p, err := wire.Read(c.raw, maxPacket)
	if err != nil {
		return received{}, err
	}
	if p.MsgID != gateFrameID || p.Flags != wire.FlagPush|wire.FlagSync {
		return received{}, fmt.Errorf("expected Push+Sync RS state, got id=%d flags=%d", p.MsgID, p.Flags)
	}
	rec, err := c.applyRF(p.Payload, wire.HeaderSize+len(p.Payload))
	if err == nil {
		err = c.paths.observe(c.raw.Stats()) // 在共同的 appliedAt 终点之后观测，非延时终点。
	}
	return rec, err
}

func gateInput(c intent) []byte {
	return protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), c.bytes())
}

func (c *gatePeer) round(cmd intent, fight bool, count *gateFrameCount) (time.Duration, error) {
	if err := c.deadline(); err != nil {
		return 0, err
	}
	b, err := c.packet(gateInputID, gateInput(cmd))
	if err != nil {
		return 0, err
	}
	return c.observeInput(cmd, fight, b, c.receiveState, count.add)
}

func rejectBadGateTicket(ctx context.Context, dst probeTarget) error {
	c, err := openGatePeer(ctx, dst, 0, &gatePaths{})
	if err != nil {
		return err // 拨号失败不是拒绝坏票的证据。
	}
	defer c.Close()
	if err = c.auth(gateUnissuedTicket); err != nil {
		return err
	}
	var b [1]byte
	if _, err = io.ReadFull(c.raw, b[:]); !errors.Is(err, io.EOF) {
		return fmt.Errorf("unissued ticket: expected peer EOF before any ACK/state bytes, got %v", err)
	}
	return nil
}
