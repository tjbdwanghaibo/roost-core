package relaydeliverytest

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 同一轨迹给 rt1 与 DL1：业务载荷逐字节相同。事件不含可被覆盖的位置引用。
type step struct {
	kind   byte
	number int
	body   []byte
}

func request(n int) string { return fmt.Sprintf("shot-%d", n) }
func item(kind byte, n int) step {
	size := 32
	if kind == latest {
		size = 128
	}
	b := make([]byte, size)
	binary.BigEndian.PutUint32(b, uint32(n))
	for i := 4; i < size; i++ {
		b[i] = byte(29*n + 13*i + int(kind))
	}
	return step{kind, n, b}
}
func trajectory(profile string) []step {
	var steps []step
	for i := 1; i <= 12; i++ {
		switch profile {
		case "operations":
			steps = append(steps, item(event, i))
		case "state":
			steps = append(steps, item(latest, i))
		case "mixed":
			steps = append(steps, item(latest, i))
			if i == 4 || i == 8 {
				steps = append(steps, item(event, i/4))
			}
		default:
			panic(profile)
		}
	}
	return steps
}
func (s step) packet(c *peer, session bool) *wire.Packet {
	id := uint32(eventID)
	if s.kind == latest {
		id = latestID
	}
	if !session {
		return &wire.Packet{Flags: wire.FlagRelayGame, MsgID: id, Payload: s.body}
	}
	m := meta{Msg: id, Stream: stream, Epoch: c.welcome.Epoch, Generation: 1}
	if s.kind == event {
		m.Request = request(s.number)
	} else {
		m.Key, m.Version = key, uint64(s.number)
	}
	return (message{s.kind, m, s.body}).packet()
}

// 每个客户端维护自己的账本；既不从发送计数倒推出收到数，也不排序后再比对。
type ledger struct {
	// 可选审计行，按真实下行到达顺序：负数是已应用操作号，正数是已显示状态版本。
	timeline               []int
	audit                  bool
	next, events, states   int
	versions               []int
	eventDelay, stateDelay []time.Duration
	err                    error
}

func (l *ledger) apply(c *peer, p *wire.Packet, steps []step, session bool, stamp []atomic.Int64, origin time.Time) error {
	var k byte
	var id uint32
	var body []byte
	var m meta
	if session {
		msg, e := unpack(p)
		if e != nil {
			return e
		}
		k, m, body = msg.kind, msg.meta, msg.body
		if m.Epoch != c.welcome.Epoch || m.Generation != 1 {
			return fmt.Errorf("wrong delivery term: epoch=%d generation=%d", m.Epoch, m.Generation)
		}
		id = m.Msg
	} else {
		if p.Flags != wire.FlagRelayGame || p.Seq != c.welcome.HostSlot {
			return fmt.Errorf("wrong legacy frame flags=%d from=%d", p.Flags, p.Seq)
		}
		id, body = p.MsgID, p.Payload
		if id == eventID {
			k = event
		} else if id == latestID {
			k = latest
		}
	}
	if (k != event || id != eventID) && (k != latest || id != latestID) || len(body) < 4 {
		return fmt.Errorf("unexpected game output kind=%d msg=%d bytes=%d code=%q", k, id, len(body), m.Code)
	}
	n := int(binary.BigEndian.Uint32(body))
	pos := l.next
	for pos < len(steps) && (steps[pos].kind != k || steps[pos].number != n) { // 可跳过的只有同一事件区间、同一键中被覆盖的中间状态。
		if !session || steps[pos].kind != latest || pos+1 == len(steps) || steps[pos+1].kind == event {
			return fmt.Errorf("missing/reordered input %d (kind=%d no=%d) before kind=%d no=%d", pos, steps[pos].kind, steps[pos].number, k, n)
		}
		pos++
	}
	if pos == len(steps) || !bytes.Equal(body, steps[pos].body) {
		return fmt.Errorf("unexpected/duplicate/corrupt kind=%d no=%d after %d", k, n, l.next)
	}
	if session && k == event && (m.Cursor != uint64(l.events+1) || m.Request != request(n) || m.Stream != stream) {
		return fmt.Errorf("event %d: cursor=%d request=%q stream=%q; wanted %d/%s/%s", n, m.Cursor, m.Request, m.Stream, l.events+1, request(n), stream)
	}
	if session && k == latest && (m.Key != key || m.Version != uint64(n)) {
		return fmt.Errorf("state body=%d meta key=%q version=%d", n, m.Key, m.Version)
	}
	delay := time.Duration(time.Since(origin).Nanoseconds() - stamp[pos].Load())
	l.next = pos + 1
	if l.audit {
		v := n
		if k == event {
			v = -n
		}
		l.timeline = append(l.timeline, v)
	}
	if k == event {
		l.events++
		l.eventDelay = append(l.eventDelay, delay)
	} else {
		l.states++
		l.versions = append(l.versions, n)
		l.stateDelay = append(l.stateDelay, delay)
	}
	return nil
}
func collect(c *peer, steps []step, session, audit bool, sent []atomic.Int64, start time.Time, ch chan<- ledger) {
	l := ledger{audit: audit}
	for l.next < len(steps) {
		p, e := c.read()
		if e == nil {
			e = l.apply(c, p, steps, session, sent, start)
		}
		if e != nil {
			l.err = fmt.Errorf("slot %d after input %d: %w", c.slot, l.next, e)
			break
		}
	}
	ch <- l
}

// 主机同连接 Ping 只用来界定本批上行处理边界；不向成员发 Ping 唤醒末值。
// 必须看到每个 request 自己的 committed；主机收到自己广播的数据也是失败。
func commitFence(t testing.TB, c *peer, steps []step, session bool) {
	t.Helper()
	want := map[string]bool{}
	if session {
		for _, s := range steps {
			if s.kind == event {
				want[request(s.number)] = true
			}
		}
	}
	send(t, c, ping("host-end"))
	for {
		p := read(t, c)
		if pong(p, "host-end") {
			break
		}
		m, e := unpack(p)
		if e != nil || !session || m.kind != receipt || m.meta.Code != "committed" || !want[m.meta.Request] {
			t.Fatalf("unexpected host output: flags=%d op=%d kind=%d code=%q request=%q err=%v", p.Flags, p.MsgID, m.kind, m.meta.Code, m.meta.Request, e)
		}
		delete(want, m.meta.Request)
	}
	if len(want) > 0 {
		t.Fatalf("missing committed receipts: %v", want)
	}
}

// 终值和事件已从 TCP 读出、业务验证完成后才发 ACK；其后的 Pong 用于检查没有夹带额外游戏帧。
func finishSeat(c *peer, events int, session bool) error {
	wantApplied := session && events > 0
	seenApplied := false
	if wantApplied {
		if err := c.send((message{applied, meta{Generation: 1, Epoch: c.welcome.Epoch, Stream: stream, Cursor: uint64(events)}, nil}).packet()); err != nil {
			return err
		}
	}
	if err := c.send(ping("seat-end")); err != nil {
		return err
	}
	for {
		p, e := c.read()
		if e != nil {
			return e
		}
		if pong(p, "seat-end") {
			if wantApplied != seenApplied {
				return fmt.Errorf("missing cumulative applied receipt at %d", events)
			}
			return nil
		}
		m, e := unpack(p)
		if !wantApplied || seenApplied || e != nil || m.kind != receipt || m.meta.Code != "applied" || m.meta.Stream != stream || m.meta.Cursor != uint64(events) {
			return fmt.Errorf("unexpected trailing frame op=%d kind=%d code=%s err=%v", p.MsgID, m.kind, m.meta.Code, e)
		}
		seenApplied = true
	}
}

type totals struct {
	eventDelays, stateDelays         []time.Duration
	events, states, up, down, fanout int
	replaced, queuePeak, writingPeak int64
	trafficTime                      time.Duration
}

func (a *totals) add(b totals) {
	a.eventDelays = append(a.eventDelays, b.eventDelays...)
	a.stateDelays = append(a.stateDelays, b.stateDelays...)
	a.events += b.events
	a.states += b.states
	a.up += b.up
	a.down += b.down
	a.fanout += b.fanout
	a.replaced += b.replaced
	a.queuePeak = max(a.queuePeak, b.queuePeak)
	a.writingPeak = max(a.writingPeak, b.writingPeak)
	a.trafficTime += b.trafficTime
}
func traffic(t testing.TB, f *room, profile string) totals {
	t.Helper()
	steps := trajectory(profile)
	sent := make([]atomic.Int64, len(steps))
	start := time.Now()
	channels := make([]chan ledger, len(f.seats)-1)
	out := totals{}
	for _, c := range f.seats {
		out.up -= int(c.up)
		out.down -= int(c.down)
		out.fanout -= int(c.playDown)
	}
	audit := os.Getenv("RELAY_DELIVERY_SEAT_LEDGER") == "1"
	for i, c := range f.seats[1:] {
		channels[i] = make(chan ledger, 1)
		go collect(c, steps, f.session, audit, sent, start, channels[i])
	}
	if f.gate != nil {
		f.gate.armed.Store(true)
	}
	for i, s := range steps {
		p := s.packet(f.seats[0], f.session)
		sent[i].Store(time.Since(start).Nanoseconds())
		send(t, f.seats[0], p)
		if i == 0 && f.gate != nil {
			select {
			case <-f.gate.hit:
			case <-time.After(ioLimit):
				t.Fatal("slow writer did not take the first output")
			}
		}
	}
	commitFence(t, f.seats[0], steps, f.session)
	for i, ch := range channels {
		if f.gate != nil && i == 1 {
			f.gate.open()
		} // 快席已独立核对完整账本和末值，才能解开慢席。
		l := <-ch
		if l.err != nil {
			t.Fatal(l.err)
		}
		if f.gate != nil && i == 1 {
			if f.session && fmt.Sprint(l.versions) != "[1 4 8 12]" {
				t.Fatalf("slow queue output versions=%v, want [1 4 8 12]", l.versions)
			}
			t.Logf("slow slot=%d versions=%v operations=%d", f.seats[i+1].slot, l.versions, l.events)
		}
		if audit {
			t.Logf("slot=%d timeline=%v", f.seats[i+1].slot, l.timeline)
		}
		out.events += l.events
		out.states += l.states
		out.eventDelays = append(out.eventDelays, l.eventDelay...)
		out.stateDelays = append(out.stateDelays, l.stateDelay...)
	}
	out.trafficTime = time.Since(start)
	acks := make(chan error, len(channels))
	n := 0
	for _, s := range steps {
		if s.kind == event {
			n++
		}
	}
	for _, c := range f.seats[1:] {
		go func() {
			err := finishSeat(c, n, f.session)
			if err != nil {
				err = fmt.Errorf("slot %d: %w", c.slot, err)
			}
			acks <- err
		}()
	}
	for range channels {
		if e := <-acks; e != nil {
			t.Fatal(e)
		}
	}
	for _, c := range f.seats {
		out.up += int(c.up)
		out.down += int(c.down)
		out.fanout += int(c.playDown)
	}
	if f.session {
		checkQueueOutput(t, f, len(steps)-n, &out)
	}
	return out
}

// 独立 TCP 接收事实反查生产计量。驱动不会制造其他业务、丢包或下行心跳。
func checkQueueOutput(t testing.TB, f *room, statesPublished int, r *totals) {
	t.Helper()
	var received int64
	for _, c := range f.seats {
		received += int64(c.downAll)
	}
	q := f.server.DeliveryStats()
	// 内核可先唤醒读方，再轮到服务端 writer 结算该次 Write；不发额外网络流量。
	deadline := time.Now().Add(ioLimit)
	for q.FanoutBytes < received && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		q = f.server.DeliveryStats()
	}
	if q.FanoutBytes != received {
		t.Fatalf("production net.Conn writes=%d, complete RS frames actually read=%d", q.FanoutBytes, received)
	}
	missingVersions := int64(statesPublished*(len(f.seats)-1) - r.states)
	if q.Replaced != missingVersions || q.QueueRefused != 0 || q.GapReceipts != 0 || q.RejectReceipts != 0 || q.SlowConsumers != 0 || q.StoreSaves != 0 {
		t.Fatalf("scoreboard: %d legal intermediate versions absent, stats=%+v", missingVersions, q)
	}
	limit := int64(f.server.Config().SendQueueBytes)
	if q.QueuePeakBytes <= 0 || q.WritingPeakBytes <= 0 || q.QueuePeakBytes > limit || q.WritingPeakBytes > limit {
		t.Fatalf("queue peak=%d writing peak=%d cap=%d", q.QueuePeakBytes, q.WritingPeakBytes, limit)
	}
	r.replaced, r.queuePeak, r.writingPeak = q.Replaced, q.QueuePeakBytes, q.WritingPeakBytes
}
func matrix(run func(string, int, bool, string)) {
	for _, n := range []int{2, 8, 20, 60, 100} {
		for _, profile := range []string{"operations", "state", "mixed"} {
			for _, session := range []bool{false, true} {
				mode := "legacy"
				if session {
					mode = "session"
				}
				run(fmt.Sprintf("seats=%d/%s/%s", n, profile, mode), n, session, profile)
			}
		}
	}
}
func TestTCPMatrix(t *testing.T) {
	matrix(func(name string, n int, session bool, profile string) {
		t.Run(name, func(t *testing.T) {
			withRoom(t, n, session, 0, func(f *room) {
				r := traffic(t, f, profile)
				t.Logf("recipients=%d applied-events=%d displayed-states=%d RS-up=%d RS-down=%d bytes", n-1, r.events, r.states, r.up, r.down)
			})
		})
	})
}
func TestTCPSlowSeat(t *testing.T) {
	for _, session := range []bool{false, true} {
		t.Run(fmt.Sprintf("session=%t", session), func(t *testing.T) { withRoom(t, 3, session, 3, func(f *room) { traffic(t, f, "mixed") }) })
	}
}
func quantile(a []time.Duration, p int) float64 {
	sort.Slice(a, func(i, j int) bool { return a[i] < a[j] })
	return float64(a[(len(a)*p+99)/100-1]) / float64(time.Microsecond)
}
func BenchmarkRelayDeliveryTCP(b *testing.B) {
	matrix(func(name string, n int, session bool, profile string) {
		b.Run(name, func(b *testing.B) {
			var all totals
			for i := 0; i < b.N; i++ {
				withRoom(b, n, session, 0, func(f *room) { all.add(traffic(b, f, profile)) })
			}
			b.StopTimer() // 统计分位数不算入整房生命周期测量。
			b.ReportMetric(float64(all.events)/float64(b.N), "events/trace")
			b.ReportMetric(float64(all.states)/float64(b.N), "states/trace")
			b.ReportMetric(float64(all.up)/float64(b.N), "RS-up-B/trace")
			b.ReportMetric(float64(all.down)/float64(b.N), "RS-down-B/trace")
			b.ReportMetric(float64(all.fanout)/float64(b.N), "RS-game-fanout-B/trace")
			if session {
				b.ReportMetric(float64(all.replaced)/float64(b.N), "replaced/trace")
				b.ReportMetric(float64(all.queuePeak), "queue-peak-B")
				b.ReportMetric(float64(all.writingPeak), "writing-peak-B")
			}
			b.ReportMetric(float64(all.trafficTime.Microseconds())/float64(b.N), "delivery-us/trace")
			for _, v := range []struct {
				tag string
				a   []time.Duration
			}{{"event", all.eventDelays}, {"state", all.stateDelays}} {
				if len(v.a) > 0 {
					for _, q := range []int{50, 95, 99} {
						b.ReportMetric(quantile(v.a, q), fmt.Sprintf("%s-p%d-us", v.tag, q))
					}
				}
			}
		})
	})
}
