package relaydeliverytest

import (
	"bytes"
	"context"
	"fmt"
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
