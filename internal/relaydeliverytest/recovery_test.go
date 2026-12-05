package relaydeliverytest

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	sdk "github.com/tjbdwanghaibo/roost-core/client/relay"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
)

// 玩法本地持久进度与应用效果作为一个账本保存；只有连续的下一条能产生效果。
type appBook struct {
	ids        []string
	duplicates int
}

func (b *appBook) apply(t testing.TB, m message, n int) {
	t.Helper()
	if m.kind != event || m.meta.Msg != eventID || m.meta.Stream != stream || m.meta.Cursor != uint64(n) || m.meta.Request != request(n) || !bytes.Equal(m.body, item(event, n).body) {
		t.Fatalf("unexpected replay/live event, want no=%d: kind=%d meta=%+v body=%x", n, m.kind, m.meta, m.body)
	}
	if n <= len(b.ids) {
		if b.ids[n-1] != m.meta.Request {
			t.Fatalf("cursor %d changed identity", n)
		}
		b.duplicates++
		return
	}
	if n != len(b.ids)+1 {
		t.Fatalf("gap before %d, applied=%v", n, b.ids)
	}
	b.ids = append(b.ids, m.meta.Request)
}
func submitEvents(t testing.TB, host *peer, ns ...int) {
	t.Helper()
	ss := make([]step, 0, len(ns))
	for _, n := range ns {
		s := item(event, n)
		ss = append(ss, s)
		send(t, host, s.packet(host, true))
	}
	commitFence(t, host, ss, true)
}

func TestTCPResumeFromAppliedBook(t *testing.T) {
	withRoom(t, 3, true, 0, func(f *room) {
		host, member, fast := f.seats[0], f.seats[1], f.seats[2]
		var book, fastBook appBook
		submitEvents(t, host, 1)
		book.apply(t, readMessage(t, member), 1)
		fastBook.apply(t, readMessage(t, fast), 1)
		// 已应用第 1 笔，但 ACK 尚未交给 TCP；先观察生产房间的离席通知，再让房主提交离线应收的 2、3。
		if e := member.Close(); e != nil {
			t.Fatal(e)
		}
		expectMember(t, host, wire.RelayOpMemberLeft, 2, member.slot)
		submitEvents(t, host, 2, 3)
		for _, n := range []int{2, 3} {
			fastBook.apply(t, readMessage(t, fast), n)
		}
		rejoinStart := time.Now()
		rejoined := f.join(t, 2)
		expectMember(t, host, wire.RelayOpMemberJoined, 2, member.slot)
		if f.admissions.Load() != 4 || rejoined.slot != member.slot {
			t.Fatal("rejoin did not reauthenticate the same seat")
		}
		send(t, rejoined, (message{resume, meta{Stream: stream, Generation: 1, Epoch: rejoined.welcome.Epoch, Cursor: uint64(len(book.ids))}, nil}).packet())
		for {
			m := readMessage(t, rejoined)
			if m.kind == receipt {
				if m.meta.Code != "caught_up" || len(book.ids) != 3 || m.meta.Stream != stream || m.meta.Cursor != 3 {
					t.Fatalf("invalid replay boundary %+v after %v", m.meta, book.ids)
				}
				break
			}
			if m.meta.Cursor > 3 || m.meta.Cursor == 0 {
				t.Fatalf("unexpected replay cursor %d", m.meta.Cursor)
			}
			book.apply(t, m, int(m.meta.Cursor))
		}
		t.Logf("rejoin + catch-up %s; applications=%v raw duplicate replays=%d", time.Since(rejoinStart), book.ids, book.duplicates)
		submitEvents(t, host, 4)
		book.apply(t, readMessage(t, rejoined), 4)
		fastBook.apply(t, readMessage(t, fast), 4)
		want := []string{request(1), request(2), request(3), request(4)}
		if !slices.Equal(book.ids, want) || !slices.Equal(fastBook.ids, want) {
			t.Fatalf("rejoined=%v fast=%v want=%v", book.ids, fastBook.ids, want)
		}
		for _, c := range []*peer{fast, rejoined} {
			if e := finishSeat(c, 4, true); e != nil {
				t.Fatal(e)
			}
		}
	})
}

const unseen = "halftime-bonus"

// 成员不能猜离线期间才出现的流名。房主确认离席后提交固定输入，本函数返回后不再写任何字节。
func makeOfflineHistory(t testing.TB, f *room) appBook {
	t.Helper()
	host, member := f.seats[0], f.seats[1]
	submitEvents(t, host, 1)
	var local appBook
	local.apply(t, readMessage(t, member), 1)
	if err := member.Close(); err != nil {
		t.Fatal(err)
	}
	expectMember(t, host, wire.RelayOpMemberLeft, 2, member.slot)
	// 已知流多一笔；新流从 1 起连续两笔。三笔 request 不复用。
	ss := []step{item(event, 2), item(event, 3), item(event, 4)}
	for i, s := range ss {
		name := unseen
		if i == 0 {
			name = stream
		}
		send(t, host, (message{event, meta{Stream: name, Request: request(s.number), Msg: eventID, Generation: 1, Epoch: host.welcome.Epoch}, s.body}).packet())
	}
	commitFence(t, host, ss, true)
	return local
}

func TestTCPResumeDiscoversUnseenOfflineStream(t *testing.T) {
	withRoom(t, 2, true, 0, func(f *room) {
		local := makeOfflineHistory(t, f)
		host := f.seats[0]
		member := f.join(t, 2)
		expectMember(t, host, wire.RelayOpMemberJoined, 2, member.slot)
		// 请求端仅有掉线前的玩法账本。下列客户端分支不使用测试预言机中的 unseen 名称来构造请求。
		progress := map[string]uint64{stream: uint64(len(local.ids))}
		requested := map[string]bool{}
		appliedIDs := map[string][]string{stream: slices.Clone(local.ids)}
		resumeAt := func(name string) {
			requested[name] = true
			send(t, member, (message{resume, meta{Stream: name, Generation: 1, Epoch: member.welcome.Epoch, Cursor: progress[name]}, nil}).packet())
		}
		resumeAt("")
		reached := map[string]bool{}
		for !reached[stream] || !reached[unseen] {
			m := readMessage(t, member)
			name := m.meta.Stream
			switch {
			case m.kind == receipt && m.meta.Code == "resume_required":
				if name == "" {
					t.Fatal("empty resume_required stream")
				}
				if !requested[name] {
					resumeAt(name)
				}
			case m.kind == event:
				if name == "" || !requested[name] || m.meta.Cursor != progress[name]+1 {
					t.Fatalf("undiscovered stream or cursor gap: %+v after %v", m.meta, progress)
				}
				n := int(m.meta.Cursor)
				if name == unseen {
					n += 2
				}
				if (name != stream && name != unseen) || m.meta.Request != request(n) || m.meta.Msg != eventID || !bytes.Equal(m.body, item(event, n).body) {
					t.Fatalf("unexpected replay on %q: %+v %x", name, m.meta, m.body)
				}
				progress[name] = m.meta.Cursor
				appliedIDs[name] = append(appliedIDs[name], m.meta.Request)
			case m.kind == receipt && m.meta.Code == "caught_up":
				if name == "" {
					continue
				}
				if !requested[name] || m.meta.Cursor != progress[name] || m.meta.Cursor != 2 {
					t.Fatalf("unearned boundary %+v after %v", m.meta, progress)
				}
				reached[name] = true
			default:
				t.Fatalf("unexpected enumeration/replay output: kind=%d %+v", m.kind, m.meta)
			}
		}
		if !slices.Equal(appliedIDs[stream], []string{request(1), request(2)}) || !slices.Equal(appliedIDs[unseen], []string{request(3), request(4)}) {
			t.Fatalf("incorrect per-stream books: %v", appliedIDs)
		}
		t.Logf("idle publisher; discovered and applied: %v", appliedIDs)
	})
}

// 检查点与就绪只在换主回归里用到；编号见线协议的 kind 表。
const (
	checkpoint = 9
	ready      = 10
	authority  = "authority"
)

// 成员（真实 Go SDK）离线期间积下多于一页的操作，回房后分页追赶；第一页还没处理完，房主把权威转交给另一席。
// 换主期间成员按旧任期发出的确认和下一页请求都被服务端按过期任期拒收。新任期确认后，成员必须自己重新接上
// 这条流：补齐剩下的历史，并收到新房主之后提交的实时操作。应用不调 Resume，也不重连。
func TestGoSDKCatchUpSurvivesHostChange(t *testing.T) {
	withRoom(t, 3, true, 0, func(f *room) {
		const backlog, live = 20, 21
		host, offline, successor := f.seats[0], f.seats[1], f.seats[2]
		send(t, host, (message{checkpoint, meta{Generation: 1, Epoch: host.welcome.Epoch}, []byte("court-at-zero")}).packet())
		commitFence(t, host, nil, true) // 检查点没有成功回执；被拒会在 Pong 之前出现
		if err := offline.Close(); err != nil {
			t.Fatal(err)
		}
		expectMember(t, host, wire.RelayOpMemberLeft, 2, offline.slot)
		numbers := make([]int, backlog)
		for i := range numbers {
			numbers[i] = i + 1
		}
		submitEvents(t, host, numbers...)
		var successorBook appBook
		for _, n := range numbers {
			successorBook.apply(t, readMessage(t, successor), n)
		}

		client := sdk.NewClient(nil, sdk.Options{Game: "court", Delivery: sdk.DeliverySession})
		defer func() {
			_ = client.Close()
			select {
			case <-client.Done():
			case <-time.After(ioLimit):
				t.Error("SDK did not shut down")
			}
		}()
		// 回调串行；账本先更新再返回 true。第一笔操作卡住读协程，直到换主在服务端完成。
		var mu sync.Mutex
		var book []string
		var bad error
		paged := false
		entered, release := make(chan struct{}), make(chan struct{})
		client.OnDelivery(func(_ *sdk.Delivery, m wire.DeliveryMessage) bool {
			switch m.Kind {
			case wire.DeliveryEvent:
				if m.Meta.Cursor == 1 {
					close(entered)
					<-release
				}
				mu.Lock()
				defer mu.Unlock()
				n := len(book) + 1
				if m.Meta.Stream != stream || m.Meta.Cursor != uint64(n) || m.Meta.Request != request(n) || !bytes.Equal(m.Body, item(event, n).body) {
					if bad == nil {
						bad = fmt.Errorf("gap, repeat or foreign event %+v after %d applied", m.Meta, len(book))
					}
					return false
				}
				book = append(book, m.Meta.Request)
				return true
			case wire.DeliveryReceipt:
				mu.Lock()
				defer mu.Unlock()
				if m.Meta.Code == "resume_page" && m.Meta.Stream == stream && len(book) < backlog {
					paged = true
				}
			}
			return false
		})
		changed := make(chan sdk.HostEvent, 1)
		client.OnHostChanged(func(e sdk.HostEvent) { changed <- e })
		const fence = "live-fence" // 不是 8 字节：SDK 自己的心跳 Ping 是 8 字节
		fenced := make(chan struct{})
		client.OnControl(wire.RelayOpPong, func(p sdk.Frame) {
			if string(p.Payload) == fence {
				close(fenced)
			}
		})
		ctx, cancel := context.WithTimeout(context.Background(), ioLimit)
		defer cancel()
		r := sdk.Room{ID: "court", Game: "court", Incarnation: "court-instance-1", Generation: "1", Delivery: sdk.DeliverySession}
		w, err := client.Connect(ctx, sdk.Ticket{Room: r, RelayAddr: f.addr, Token: f.ticket(t, 2, true), Delivery: r.Delivery, Generation: r.Generation, Incarnation: r.Incarnation})
		if err != nil || w.Slot != offline.slot || w.Epoch != host.welcome.Epoch {
			t.Fatalf("SDK join %+v: %v", w, err)
		}
		expectMember(t, host, wire.RelayOpMemberJoined, 2, w.Slot)
		wait := func(ch <-chan struct{}, what string) {
			t.Helper()
			select {
			case <-ch:
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", what)
			}
		}
		wait(entered, "the first replayed event")

		// 主动转交：服务端立即进入新任期，候选凭检查点和完整权威尾部就绪后才广播 HostChanged。
		term := host.welcome.Epoch + 1
		send(t, host, &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpTransfer, Seq: successor.slot, Payload: wire.EncodeRelayTransfer(wire.RelayTransfer{Epoch: host.welcome.Epoch})})
		offer := read(t, successor)
		if y, e := wire.DecodeRelayYouAreHost(offer.Payload); offer.MsgID != wire.RelayOpYouAreHost || e != nil || y.Epoch != term {
			t.Fatalf("expected the offer for term %d: op=%d %+v %v", term, offer.MsgID, y, e)
		}
		if m := readMessage(t, successor); m.kind != checkpoint || m.meta.Stream != authority || m.meta.Cursor != 0 || string(m.body) != "court-at-zero" {
			t.Fatalf("wrong recovery checkpoint: kind=%d %+v", m.kind, m.meta)
		}
		for _, n := range numbers {
			if m := readMessage(t, successor); m.kind != event || m.meta.Stream != authority || m.meta.Code != stream || m.meta.Cursor != uint64(n) || m.meta.Request != request(n) {
				t.Fatalf("authority tail %d: kind=%d %+v", n, m.kind, m.meta)
			}
		}
		if m := readMessage(t, successor); m.kind != receipt || m.meta.Code != "caught_up" || m.meta.Stream != authority || m.meta.Cursor != backlog {
			t.Fatalf("wrong recovery boundary: kind=%d %+v", m.kind, m.meta)
		}
		send(t, successor, (message{ready, meta{Generation: 1, Epoch: term, Cursor: backlog}, nil}).packet())
		if p := read(t, successor); p.MsgID != wire.RelayOpHostChanged || p.Seq != successor.slot {
			t.Fatalf("successor was not promoted: op=%d slot=%d", p.MsgID, p.Seq)
		}
		// 新房主当成员时没确认的那 20 条席位流事件，内容已在它恢复的权威状态里：就任时 relay 结清这笔欠账，
		// 给它一个 reset 边界，正好落在它那条席位流的末尾。
		if m := readMessage(t, successor); m.kind != receipt || m.meta.Code != "reset" || m.meta.Stream != stream || m.meta.Cursor != backlog || m.meta.Request != "" || m.meta.Epoch != term {
			t.Fatalf("expected the new host's seat-stream debt to end at %d: kind=%d %+v", backlog, m.kind, m.meta)
		}
		close(release)
		select {
		case e := <-changed:
			if e.Epoch != term || e.HostSlot != successor.slot {
				t.Fatalf("SDK saw the wrong host change: %+v", e)
			}
		case <-ctx.Done():
			t.Fatal("SDK never saw HostChanged")
		}

		// 新房主提交一笔实时操作并拿到 committed。成员此后发的 Ping 排在它为新任期写出的上行之后，
		// Pong 回来时这些上行引出的下行都已交给回调。
		next := item(event, live)
		send(t, successor, (message{event, meta{Stream: stream, Request: request(live), Msg: eventID, Generation: 1, Epoch: term}, next.body}).packet())
		commitFence(t, successor, []step{next}, true)
		if err := client.SendControl(wire.RelayOpPing, 0, []byte(fence)); err != nil {
			t.Fatal(err)
		}
		wait(fenced, "the member's fence")
		mu.Lock()
		defer mu.Unlock()
		if bad != nil {
			t.Fatal(bad)
		}
		if !paged {
			t.Fatal("the backlog fit in one page; the host change did not interrupt a paged catch-up")
		}
		if len(book) != live {
			t.Fatalf("member stopped receiving %q after the host change: applied %d of %d, live event %s missing", stream, len(book), live, request(live))
		}
		if got := client.DeliveryProgress().Applied[stream]; got != live {
			t.Fatalf("SDK progress %d, want %d", got, live)
		}
	})
}

// uplinkTap 原样记下真实 SDK 写给 relay 的字节，事后按固定线格式解出它在恢复流上发过哪些 Resume。
// 它只旁录，不改、不延迟任何一次写。
type uplinkTap struct {
	mu  sync.Mutex
	buf bytes.Buffer
}
type tapConn struct {
	net.Conn
	tap *uplinkTap
}

func (c tapConn) Write(b []byte) (int, error) {
	c.tap.mu.Lock()
	c.tap.buf.Write(b)
	c.tap.mu.Unlock()
	return c.Conn.Write(b)
}
func (u *uplinkTap) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	return tapConn{conn, u}, nil
}
func (u *uplinkTap) recoveryResumes(t testing.TB) (cursors []uint64) {
	t.Helper()
	u.mu.Lock()
	r := bufio.NewReader(bytes.NewReader(bytes.Clone(u.buf.Bytes())))
	u.mu.Unlock()
	for {
		p, err := wire.ReadRelay(r, wire.DefaultMaxPayload)
		if errors.Is(err, io.EOF) {
			return cursors
		}
		if err != nil {
			t.Fatalf("SDK uplink is not a frame sequence: %v", err)
		}
		if p.Flags != wire.FlagRelayControl || p.MsgID != opUp {
			continue
		}
		p.MsgID = opDown // 上下行信封同一格式，借下行解码器读
		if m, err := unpack(p); err != nil {
			t.Fatalf("SDK wrote a malformed DL1 frame: %v", err)
		} else if m.kind == resume && m.meta.Stream == authority {
			cursors = append(cursors, m.meta.Cursor)
		}
	}
}

// candidateGame 是候选一侧的玩法：当成员时逐条应用席位流 play 并由 SDK 确认；成为候选后加载检查点、
// 逐条应用恢复流上的权威操作。两份进度分开记，只有连续的下一条才算应用。SDK 的回调串行。
type candidateGame struct {
	mu       sync.Mutex
	base     uint64 // 期望的检查点权威游标
	snapshot string
	seat     int // 席位流连续应用到第几条
	restored int // 权威状态恢复到第几条；-1 表示还没加载检查点
	applies  int // 恢复流上成功应用的次数（重复应用会让它超过尾部长度）
	receipts []wire.DeliveryMeta
	bad      error

	decline      func(n int) bool // 返回 true：这一次应用不了第 n 条权威操作
	onCheckpoint func(d *sdk.Delivery)
	onReceipt    func(d *sdk.Delivery, m wire.DeliveryMeta)
}

func (g *candidateGame) fail(format string, args ...any) bool {
	if g.bad == nil {
		g.bad = fmt.Errorf(format, args...)
	}
	return false
}
func (g *candidateGame) deliver(d *sdk.Delivery, m wire.DeliveryMessage) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	x := m.Meta
	switch m.Kind {
	case wire.DeliveryCheckpoint:
		if x.Stream != authority || x.Cursor != g.base || string(m.Body) != g.snapshot {
			return g.fail("wrong checkpoint %+v %q", x, m.Body)
		}
		if g.onCheckpoint != nil {
			g.onCheckpoint(d)
		}
		g.restored = int(g.base)
		return true
	case wire.DeliveryEvent:
		n := int(x.Cursor)
		if x.Msg != eventID || x.Request != request(n) || !bytes.Equal(m.Body, item(event, n).body) {
			return g.fail("foreign event %+v", x)
		}
		if x.Stream == stream {
			if n != g.seat+1 {
				return g.fail("seat stream gap or repeat: %d after %d", n, g.seat)
			}
			g.seat = n
			return true
		}
		if x.Stream != authority || x.Code != stream || g.restored < 0 || n != g.restored+1 {
			return g.fail("authority tail gap, repeat or early entry: %+v after %d", x, g.restored)
		}
		if g.decline != nil && g.decline(n) {
			return false
		}
		g.restored = n
		g.applies++
		return true
	case wire.DeliveryReceipt:
		g.receipts = append(g.receipts, x)
		if g.onReceipt != nil {
			g.onReceipt(d, x)
		}
	}
	return false
}

// sdkCandidate 在一个两席的会话房里把 2 号席换成真实 Go SDK，房主（固定线）提交 base 条操作、存检查点、
// 再提交到 tail 条，SDK 当成员逐条应用并确认；然后房主把权威转交给它。返回时 Transfer 已发出，候选恢复
// 由 SDK 和 game 自己完成。fence 等 SDK 此前的上行都被 relay 处理完。
type sdkCandidate struct {
	client  *sdk.Client
	tap     *uplinkTap
	slot    uint32
	term    uint64
	changed chan sdk.HostEvent
	fence   func()
}

func startSDKCandidate(t *testing.T, f *room, ctx context.Context, opts sdk.Options, game *candidateGame, base, tail int) *sdkCandidate {
	t.Helper()
	host, offline := f.seats[0], f.seats[1]
	if err := offline.Close(); err != nil {
		t.Fatal(err)
	}
	expectMember(t, host, wire.RelayOpMemberLeft, 2, offline.slot)
	c := &sdkCandidate{tap: &uplinkTap{}, changed: make(chan sdk.HostEvent, 1), term: host.welcome.Epoch + 1}
	opts.Game, opts.Delivery, opts.Dial = "court", sdk.DeliverySession, c.tap.dial
	c.client = sdk.NewClient(nil, opts)
	t.Cleanup(func() {
		_ = c.client.Close()
		select {
		case <-c.client.Done():
		case <-time.After(ioLimit):
			t.Error("SDK did not shut down")
		}
	})
	game.base, game.restored = uint64(base), -1
	c.client.OnDelivery(game.deliver)
	c.client.OnHostChanged(func(e sdk.HostEvent) { c.changed <- e })
	pongs := make(chan string, 4)
	c.client.OnControl(wire.RelayOpPong, func(p sdk.Frame) {
		if len(p.Payload) != 8 { // SDK 自己的心跳 Ping 是 8 字节
			pongs <- string(p.Payload)
		}
	})
	fences := 0
	c.fence = func() {
		t.Helper()
		// 第一个 Pong 回来时此前排给 SDK 的下行都已交给回调、确认已写出；第二个回来时 relay 已处理完那些确认。
		for range 2 {
			fences++
			tag := fmt.Sprintf("sdk-fence-%d", fences)
			if err := c.client.SendControl(wire.RelayOpPing, 0, []byte(tag)); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-pongs:
				if got != tag {
					t.Fatalf("pong %q, want %q", got, tag)
				}
			case <-ctx.Done():
				t.Fatal("timed out waiting for the SDK's fence")
			}
		}
	}
	r := sdk.Room{ID: "court", Game: "court", Incarnation: "court-instance-1", Generation: "1", Delivery: sdk.DeliverySession}
	w, err := c.client.Connect(ctx, sdk.Ticket{Room: r, RelayAddr: f.addr, Token: f.ticket(t, 2, true), Delivery: r.Delivery, Generation: r.Generation, Incarnation: r.Incarnation})
	if err != nil || w.Slot != offline.slot || w.Host {
		t.Fatalf("SDK join %+v: %v", w, err)
	}
	c.slot = w.Slot
	expectMember(t, host, wire.RelayOpMemberJoined, 2, w.Slot)
	commit := func(from, to int) {
		t.Helper()
		for from < to {
			n := min(100, to-from)
			batch := make([]int, n)
			for i := range batch {
				batch[i] = from + i + 1
			}
			submitEvents(t, host, batch...)
			from += n
			c.fence() // 成员边收边确认，席位欠账不成为房主提交的瓶颈
		}
	}
	commit(0, base)
	game.mu.Lock()
	game.snapshot = fmt.Sprintf("court-at-%d", base)
	game.mu.Unlock()
	send(t, host, (message{checkpoint, meta{Generation: 1, Epoch: host.welcome.Epoch, Cursor: uint64(base)}, []byte(game.snapshot)}).packet())
	commitFence(t, host, nil, true) // 检查点没有成功回执；被拒会在 Pong 之前出现
	commit(base, tail)
	game.mu.Lock()
	seat, bad := game.seat, game.bad
	game.mu.Unlock()
	if bad != nil || seat != tail {
		t.Fatalf("member applied %d of %d before the transfer: %v", seat, tail, bad)
	}
	send(t, host, &wire.Packet{Flags: wire.FlagRelayControl, MsgID: wire.RelayOpTransfer, Seq: c.slot, Payload: wire.EncodeRelayTransfer(wire.RelayTransfer{Epoch: host.welcome.Epoch})})
	return c
}

// promoted 等 SDK 成为新任期的房主，并核对它恢复出的权威状态：检查点之后的每一条恰好应用一次。
func (c *sdkCandidate) promoted(t *testing.T, ctx context.Context, game *candidateGame, tail int) {
	t.Helper()
	select {
	case e := <-c.changed:
		if e.Epoch != c.term || e.HostSlot != c.slot {
			t.Fatalf("SDK saw the wrong host change: %+v", e)
		}
	case <-ctx.Done():
		game.mu.Lock()
		defer game.mu.Unlock()
		t.Fatalf("the SDK candidate never became host: restored %d of %d, resumes on the recovery stream %v, receipts %+v, game error %v",
			game.restored, tail, c.tap.recoveryResumes(t), game.receipts, game.bad)
	}
	game.mu.Lock()
	defer game.mu.Unlock()
	if game.bad != nil {
		t.Fatal(game.bad)
	}
	if game.restored != tail || game.applies != tail-int(game.base) {
		t.Fatalf("became host with authority state at %d after %d applications; the tail is %d..%d", game.restored, game.applies, game.base+1, tail)
	}
	if !c.client.IsHost() {
		t.Fatal("HostChanged named this seat but the SDK does not consider itself host")
	}
}

// 候选恢复的权威尾部由 relay 按候选连接的发送进度分页（缺省一页 128 帧），页与页之间没有边界回执，也不需要候选
// 翻页。真实 Go SDK 当候选、尾部 900 条：它不发任何 Resume，按序把 900 条各应用一次，在追平边界上 Ready，
// 成为房主后提交的操作被 relay 接受。
func TestGoSDKCandidateRestoresPagedAuthorityTail(t *testing.T) {
	withRoom(t, 2, true, 0, func(f *room) {
		const tail = 900
		ctx, cancel := context.WithTimeout(context.Background(), 4*ioLimit)
		defer cancel()
		game := &candidateGame{}
		committed := make(chan struct{})
		game.onReceipt = func(_ *sdk.Delivery, m wire.DeliveryMeta) {
			if m.Code == "committed" && m.Request == request(tail+1) {
				close(committed)
			}
		}
		c := startSDKCandidate(t, f, ctx, sdk.Options{AutoHostReady: true}, game, 0, tail)
		c.promoted(t, ctx, game, tail)
		if got := c.tap.recoveryResumes(t); len(got) != 0 {
			t.Fatalf("a contiguous paged tail needs no Resume from the candidate; it sent %v", got)
		}
		d, err := c.client.Delivery()
		if err != nil {
			t.Fatal(err)
		}
		next := item(event, tail+1)
		if err := d.CommitEvent(wire.DeliveryMeta{Request: request(tail + 1), Msg: eventID, Stream: stream}, next.body); err != nil {
			t.Fatal(err)
		}
		select {
		case <-committed:
		case <-ctx.Done():
			t.Fatal("the new host's first commit was not accepted")
		}
	})
}

// 玩法一时应用不了某条权威操作（回调返回 false）：SDK 因为后面的接不上自动重取一次，同一处再失败就停下，
// 追平边界到了也不 Ready。玩法恢复后显式 Resume 恢复流，relay 从候选已应用到的权威游标重放并重新给出边界，
// 候选补齐后 Ready 成为房主。重放与已在路上的帧交错时不能重复应用，也不能卡在一次被拒的 Ready 上。
func TestGoSDKCandidateRetriesDeclinedAuthorityEvent(t *testing.T) {
	withRoom(t, 2, true, 0, func(f *room) {
		const tail, hard = 300, 150
		ctx, cancel := context.WithTimeout(context.Background(), 4*ioLimit)
		defer cancel()
		game := &candidateGame{}
		able, declined := false, 0
		stuck := make(chan struct{})
		game.decline = func(n int) bool {
			if n != hard || able {
				return false
			}
			if declined++; declined == 2 {
				close(stuck)
			}
			return true
		}
		c := startSDKCandidate(t, f, ctx, sdk.Options{AutoHostReady: true}, game, 0, tail)
		select {
		case <-stuck:
		case <-ctx.Done():
			t.Fatalf("the declined entry was not offered again: resumes %v", c.tap.recoveryResumes(t))
		}
		game.mu.Lock()
		able = true
		game.mu.Unlock()
		d, err := c.client.Delivery()
		if err != nil {
			t.Fatal(err)
		}
		if err := d.Resume(authority); err != nil {
			t.Fatal(err)
		}
		c.promoted(t, ctx, game, tail)
		got := c.tap.recoveryResumes(t)
		if len(got) < 2 || slices.ContainsFunc(got, func(cursor uint64) bool { return cursor != hard-1 }) {
			t.Fatalf("every Resume on the recovery stream must start from the applied authority cursor %d (one automatic, one explicit); sent %v", hard-1, got)
		}
	})
}

// 候选在加载检查点之前就 Resume 恢复流（它此时没有权威游标，从 0 起），而检查点在第 5 条：relay 只回答
// gap(检查点游标)，不重放，已经排出的追平边界照旧有效，也不会再发一次。候选补齐尾部后，在这条 gap 之后
// 仍然能 Ready。
func TestGoSDKCandidateReadiesAfterRelayAnswersGap(t *testing.T) {
	withRoom(t, 2, true, 0, func(f *room) {
		const base, tail = 5, 15
		ctx, cancel := context.WithTimeout(context.Background(), ioLimit)
		defer cancel()
		game := &candidateGame{}
		var callErr error
		game.onCheckpoint = func(d *sdk.Delivery) { callErr = d.Resume(authority) }
		answered := make(chan struct{})
		game.onReceipt = func(d *sdk.Delivery, m wire.DeliveryMeta) {
			if m.Code == "gap" && m.Stream == authority {
				if callErr == nil {
					callErr = d.Ready(tail)
				}
				close(answered)
			}
		}
		c := startSDKCandidate(t, f, ctx, sdk.Options{}, game, base, tail)
		select {
		case <-answered:
		case <-ctx.Done():
			t.Fatalf("no gap answer on the recovery stream: resumes %v", c.tap.recoveryResumes(t))
		}
		game.mu.Lock()
		err, receipts := callErr, slices.Clone(game.receipts)
		game.mu.Unlock()
		boundary := slices.IndexFunc(receipts, func(m wire.DeliveryMeta) bool {
			return m.Code == "caught_up" && m.Stream == authority && m.Cursor == tail
		})
		gap := slices.IndexFunc(receipts, func(m wire.DeliveryMeta) bool { return m.Code == "gap" && m.Stream == authority && m.Cursor == base })
		if boundary < 0 || gap < boundary {
			t.Fatalf("expected the boundary at %d and then gap(%d): %+v", tail, base, receipts)
		}
		if err != nil {
			t.Fatalf("the relay kept the boundary at %d and will not repeat it, but the candidate could not Ready after the gap: %v", tail, err)
		}
		c.promoted(t, ctx, game, tail)
		if got := c.tap.recoveryResumes(t); !slices.Equal(got, []uint64{0}) {
			t.Fatalf("resumes on the recovery stream: %v", got)
		}
	})
}

// 缺省配置的 relay 单帧上限是 64 KiB，超过的帧按协议错误断开连接。真实 Go SDK 不改任何缺省值，
// 发一份超过单帧、远小于基线上限的 Latest：它必须分片通过 relay、完整到达房主，成员的连接保留。
func TestGoSDKLargeLatestPassesDefaultRelay(t *testing.T) {
	withRoom(t, 2, true, 0, func(f *room) {
		host, offline := f.seats[0], f.seats[1]
		if err := offline.Close(); err != nil {
			t.Fatal(err)
		}
		expectMember(t, host, wire.RelayOpMemberLeft, 2, offline.slot)
		client := sdk.NewClient(nil, sdk.Options{Game: "court", Delivery: sdk.DeliverySession})
		defer func() {
			_ = client.Close()
			select {
			case <-client.Done():
			case <-time.After(ioLimit):
				t.Error("SDK did not shut down")
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), ioLimit)
		defer cancel()
		r := sdk.Room{ID: "court", Game: "court", Incarnation: "court-instance-1", Generation: "1", Delivery: sdk.DeliverySession}
		w, err := client.Connect(ctx, sdk.Ticket{Room: r, RelayAddr: f.addr, Token: f.ticket(t, 2, true), Delivery: r.Delivery, Generation: r.Generation, Incarnation: r.Incarnation})
		if err != nil || w.Slot != offline.slot {
			t.Fatalf("SDK join %+v: %v", w, err)
		}
		expectMember(t, host, wire.RelayOpMemberJoined, 2, w.Slot)
		d, err := client.Delivery()
		if err != nil {
			t.Fatal(err)
		}
		body := bytes.Repeat([]byte{0xe0, 0x00, 0xff}, 32<<10) // 96 KiB
		if err := d.PublishLatest(wire.DeliveryMeta{Msg: latestID, Key: key, Version: 1}, body); err != nil {
			t.Fatal(err)
		}
		var assembly wire.DeliveryAssembler
		for {
			p := read(t, host)
			if p.Flags != wire.FlagRelayControl || p.MsgID != wire.RelayOpDeliveryChunkDown || p.Seq != 0 {
				t.Fatalf("host expected the member's baseline in chunks, got op=%d slot=%d bytes=%d payload=%x", p.MsgID, p.Seq, len(p.Payload), p.Payload[:min(len(p.Payload), 16)])
			}
			full, err := assembly.Push(p.Payload, 0, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if full == nil {
				continue
			}
			m, err := wire.DecodeDelivery(full)
			if err != nil || m.Kind != wire.DeliveryLatest || m.Meta.From != w.Slot || m.Meta.Key != key || m.Meta.Version != 1 || !bytes.Equal(m.Body, body) {
				t.Fatalf("baseline changed in transit: %+v %v", m.Meta, err)
			}
			break
		}
		checkPong(t, host, "after-state") // 之后没有成员离席通知
		if _, err := client.Delivery(); err != nil {
			t.Fatalf("member lost its connection: %v", err)
		}
	})
}

func expectClosed(t testing.TB, c *peer, allowed ...wire.RelayReason) {
	t.Helper()
	p := read(t, c)
	if p.MsgID != wire.RelayOpClosed || p.Flags != wire.FlagRelayControl || len(p.Payload) != 1 || !slices.Contains(allowed, wire.RelayReason(p.Payload[0])) {
		t.Fatalf("expected Closed %v, got flags=%d op=%d payload=%x", allowed, p.Flags, p.MsgID, p.Payload)
	}
}
func checkPong(t testing.TB, c *peer, tag string) {
	t.Helper()
	send(t, c, ping(tag))
	p := read(t, c)
	if !pong(p, tag) {
		t.Fatalf("unexpected output before pong, slot=%d op=%d payload=%x", c.slot, p.MsgID, p.Payload)
	}
}

func TestTCPProtocolIsolation(t *testing.T) {
	for _, session := range []bool{false, true} {
		t.Run(fmt.Sprintf("session=%t", session), func(t *testing.T) {
			withRoom(t, 2, session, 0, func(f *room) {
				host, member := f.seats[0], f.seats[1]
				rt1, rt2 := f.ticket(t, 2, false), f.ticket(t, 2, true)
				// 用已就座的账号：如果错误协商成功，将顶掉在线成员，而非仅因满房巧合地拒绝。
				for _, raw := range []string{"DL1\n" + rt1, rt2} {
					bad := f.dial(t, raw)
					expectClosed(t, bad, wire.RelayReasonTokenRejected, wire.RelayReasonProtocol)
				}
				wrongMode := rt1
				if !session {
					wrongMode = "DL1\n" + rt2
				}
				bad := f.dial(t, wrongMode)
				expectClosed(t, bad, wire.RelayReasonLobbyRejected, wire.RelayReasonProtocol, wire.RelayReasonTokenRejected)
				if got := f.admissions.Load(); got != 2 {
					t.Fatalf("unexpected successful admissions after mismatched tickets: %d", got)
				}
				checkPong(t, member, "original-slot")
				// 正确协商的房间先证实能收同一笔；再发该房间不支持的通道，应拒绝连接，不能把数据传给对方。
				s := item(event, 1)
				send(t, host, s.packet(host, session))
				commitFence(t, host, []step{s}, session)
				if session {
					var b appBook
					b.apply(t, readMessage(t, member), 1)
				} else {
					p := read(t, member)
					if p.MsgID != eventID || p.Flags != wire.FlagRelayGame || p.Seq != host.slot || !bytes.Equal(p.Payload, s.body) {
						t.Fatal("legacy gameplay forwarding changed")
					}
				}
				if session {
					send(t, member, item(event, 2).packet(member, false))
				} else {
					send(t, member, item(event, 2).packet(member, true))
				}
				expectClosed(t, member, wire.RelayReasonProtocol)
				expectMember(t, host, wire.RelayOpMemberLeft, 2, member.slot)
				checkPong(t, host, "still-host")
			})
		})
	}
}
