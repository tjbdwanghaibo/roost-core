package account

import (
	"context"
	"encoding/binary"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
)

type liveTestRaw struct {
	fnats.RawClient
	subject string
	handle  fnats.MsgHandler
	reply   []byte
	alter   func([]byte) []byte
	n       int
}

func (b *liveTestRaw) RequestContext(_ context.Context, subject string, data []byte) ([]byte, error) {
	b.n++
	b.reply = nil
	b.handle(&fnats.Msg{Subject: subject, Reply: "_INBOX.replica1.request2", Data: data})
	if b.reply == nil {
		return nil, errors.New("no response")
	}
	if b.alter != nil {
		return b.alter(b.reply), nil
	}
	return b.reply, nil
}

func (b *liveTestRaw) SubscribeBounded(subject string, _ fnats.PendingLimits, h fnats.MsgHandler) (fnats.DrainSubscription, error) {
	b.subject, b.handle = subject, h
	return &liveTestSub{}, nil
}

func (*liveTestRaw) FlushContext(context.Context) error { return nil }
func (b *liveTestRaw) PublishOnce(_ string, data []byte) error {
	b.reply = slices.Clone(data)
	return nil
}

type liveTestSub struct{ fnats.DrainSubscription }

func TestLiveOnlineWireAndDeadline(t *testing.T) {
	ctx := context.Background()
	b := &liveTestRaw{}
	owner := NewPresenceOwner()
	n, known := 4, true
	_, err := StartLiveOnlineResponder(ctx, b, 17, owner, func(int32) (int, bool) { return n, known })
	if err != nil {
		t.Fatal(err)
	}
	r := NewLiveOnlineReader(b)
	check := func(want int, known bool) {
		t.Helper()
		if got, ok, err := r.ReadOnline(ctx, 17, owner); err != nil || got != want || ok != known {
			t.Fatalf("got (%d, %t, %v), want (%d, %t, nil)", got, ok, err, want, known)
		}
	}
	check(4, true)
	n = 0
	check(0, true)
	n, known = 7, false
	check(0, false)
	n, known = -1, true
	check(0, false)
	n = 9
	for name, alter := range map[string]func([]byte) []byte{
		"truncated":     func(d []byte) []byte { return d[:len(d)-1] },
		"trailing byte": func(d []byte) []byte { return append(d, 1) },
		"other budget":  func(d []byte) []byte { d[7] ^= 1; return d },
		"other sid":     func(d []byte) []byte { d[11] ^= 1; return d },
		"other owner":   func(d []byte) []byte { d[12] ^= 1; return d },
		"not a bool":    func(d []byte) []byte { d[flagOffset] = 2; return d },
		"hidden count":  func(d []byte) []byte { d[flagOffset] = 0; return d },
		"negative":      func(d []byte) []byte { d[flagOffset+1] = 0xff; return d },
	} {
		t.Run(name, func(t *testing.T) {
			b.alter = alter
			if got, ok, err := r.ReadOnline(ctx, 17, owner); err == nil || got != 0 || ok {
				t.Fatalf("accepted malformed reply: (%d, %t, %v)", got, ok, err)
			}
		})
	}
	// 模拟底层在 ctx 结束后仍交付已拿到的合法回信。
	one, stop := context.WithTimeout(ctx, 20*time.Millisecond)
	defer stop()
	b.alter = func(d []byte) []byte { <-one.Done(); return d }
	if got, ok, err := r.ReadOnline(one, 17, owner); !errors.Is(err, context.DeadlineExceeded) || got != 0 || ok {
		t.Fatalf("accepted late reply: (%d, %t, %v)", got, ok, err)
	}
	before := b.n
	for _, id := range []string{"", owner + ".>", strings.Repeat("A", 32), "*" + owner[1:]} {
		if _, k, err := r.ReadOnline(ctx, 17, id); k || err == nil {
			t.Fatalf("accepted invalid owner %q", id)
		}
	}
	if _, k, err := r.ReadOnline(ctx, -1, owner); k || err == nil || before != b.n {
		t.Fatal("untrusted identity reached NATS")
	}
}

func TestLiveOnlineResponderOnlyAnswersItsInboxRequests(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	b := &liveTestRaw{}
	reads := 0
	_, err := StartLiveOnlineResponder(ctx, b, 1, NewPresenceOwner(), func(int32) (int, bool) { reads++; return 1, true })
	if err != nil {
		t.Fatal(err)
	}
	valid := binary.BigEndian.AppendUint64(nil, uint64(time.Second))
	inbox := liveReplyPrefix + NewPresenceOwner() + ".A123"
	b.handle(nil)
	for _, req := range []*fnats.Msg{
		{Subject: b.subject, Reply: b.subject, Data: valid},
		{Subject: b.subject, Reply: inbox + ".>", Data: valid},
		{Subject: b.subject + "x", Reply: inbox, Data: valid},
		{Subject: b.subject, Reply: inbox, Data: valid[:7]},
		{Subject: b.subject, Reply: inbox, Data: make([]byte, 8)},
		{Subject: b.subject, Reply: inbox, Data: binary.BigEndian.AppendUint64(nil, uint64(2*time.Second))},
	} {
		b.handle(req)
	}
	if reads != 0 || b.reply != nil {
		t.Fatal("out-of-scope request reached the runtime")
	}
	b.handle(&fnats.Msg{Subject: b.subject, Reply: inbox, Data: valid})
	if reads != 1 || len(b.reply) != replySize {
		t.Fatal("valid request did not reach runtime")
	}
	stop()
	b.reply = nil
	b.handle(&fnats.Msg{Subject: b.subject, Reply: inbox, Data: valid})
	if reads != 1 || b.reply != nil {
		t.Fatal("stopped responder still handled a request")
	}
}
