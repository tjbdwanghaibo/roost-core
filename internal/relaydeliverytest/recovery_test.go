package relaydeliverytest

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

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
