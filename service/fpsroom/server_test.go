package fpsroom

import (
	"context"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

func config() Config {
	return Config{Scenario: fpsarena.Scenario{Players: 3, Layout: "spread", Epoch: 7}, Mode: fpsrep.TieredDelta, Tokens: map[string]uint64{"one": 1, "two": 2, "three": 3}}
}

type fixture struct {
	*Server
	ctx    context.Context
	addr   string
	cancel context.CancelFunc
}

// 短内核缓冲确保慢读用例在真实 loopback TCP 上触发背压，而不依赖操作系统默认缓冲大小。
type limitedListener struct{ *net.TCPListener }

func (l limitedListener) Accept() (net.Conn, error) {
	c, e := l.AcceptTCP()
	if e != nil {
		return nil, e
	}
	if e = c.SetWriteBuffer(4096); e != nil {
		c.Close()
		return nil, e
	}
	return c, nil
}
func runRoom(t *testing.T, cfg Config, smallBuffer bool) fixture {
	t.Helper()
	s, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	if smallBuffer {
		ln = limitedListener{ln.(*net.TCPListener)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		select {
		case e := <-done:
			if e != nil {
				t.Error(e)
			}
		case <-time.After(2 * time.Second):
			t.Error("Serve did not join TCP sessions")
		}
	})
	return fixture{s, ctx, ln.Addr().String(), cancel}
}
func (f fixture) dial(t *testing.T, tok string) *Client {
	t.Helper()
	c, e := Dial(f.ctx, f.addr, tok)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
func read(t *testing.T, c *Client) Update {
	t.Helper()
	u, e := c.Read()
	if e != nil {
		t.Fatal(e)
	}
	return u
}
func await(t *testing.T, pred func() bool) {
	t.Helper()
	until := time.Now().Add(2 * time.Second)
	for !pred() {
		if time.Now().After(until) {
			t.Fatal("condition did not become true")
		}
		time.Sleep(time.Millisecond)
	}
}

type counted struct {
	net.Conn
	n int
}

func (c *counted) Read(b []byte) (int, error) { n, e := c.Conn.Read(b); c.n += n; return n, e }

func TestLoopbackStartReadBytesAndClock(t *testing.T) {
	for _, mode := range []fpsrep.Mode{fpsrep.GlobalFull, fpsrep.AOIFull, fpsrep.AOIDelta, fpsrep.TieredDelta} {
		t.Run(string(mode), func(t *testing.T) {
			start := make(chan struct{})
			cfg := config()
			cfg.Mode = mode
			cfg.Start = start
			var mu sync.Mutex
			var stamps []int64
			cfg.OnSnapshot = func(s fpsarena.Snapshot) {
				mu.Lock()
				defer mu.Unlock()
				if s.Tick != uint64(len(stamps)+1) {
					t.Errorf("nonconsecutive owner tick %d after %d", s.Tick, len(stamps))
				}
				stamps = append(stamps, time.Now().UnixNano())
			}
			f := runRoom(t, cfg, false)
			c := f.dial(t, "one")
			other := f.dial(t, "two")
			counter := &counted{Conn: c.conn}
			c.conn = counter
			mu.Lock()
			if len(stamps) != 0 {
				t.Error("Start did not hold simulation")
			}
			mu.Unlock()
			f.mu.Lock()
			if len(f.active) != 2 {
				t.Error("Dial returned before registration")
			}
			f.mu.Unlock()
			close(start)
			for _, want := range []uint64{2, 4, 6} {
				before := counter.n
				u := read(t, c)
				if u.Epoch != 7 || u.Tick != want || u.Objects[1].ID != 1 || u.Objects[1].SourceTick != want || u.WireBytes != counter.n-before {
					t.Fatalf("tick %d: epoch=%d tick=%d wire=%d actual=%d self=%+v", want, u.Epoch, u.Tick, u.WireBytes, counter.n-before, u.Objects[1])
				}
				mu.Lock()
				if len(stamps) < int(want) || u.SourceUnixNano <= 0 || u.SourceUnixNano > stamps[want-1] {
					t.Error("hook/source timestamp not before fanout")
				}
				mu.Unlock()
				if v := read(t, other); v.Tick != want || v.SourceUnixNano != u.SourceUnixNano {
					t.Fatalf("seat not on same sample: %d", v.Tick)
				}
				delete(u.Objects, 1) // 调用方改旧帧不能损坏下一帧的解码基线。
			}
		})
	}
}

func TestBoundSeatInputAndPrivateOddStepEvents(t *testing.T) {
	start := make(chan struct{})
	cfg := config()
	cfg.Start = start
	f := runRoom(t, cfg, false)
	actor := f.dial(t, "one")
	target := f.dial(t, "two")
	other := f.dial(t, "three")
	if c, e := Dial(f.ctx, f.addr, "bad"); e == nil {
		c.Close()
		t.Fatal("bad credential admitted")
	}
	if c, e := Dial(f.ctx, f.addr, "one"); e == nil {
		c.Close()
		t.Fatal("duplicate active credential admitted")
	}
	// 真实网络意图只含方向，无可伪造的 actor/target 字段。spread 的第 2 席在第 1 席 +X 方向。
	if e := actor.Send(fpsarena.Input{Seq: 1, Action: "fire", Aim: fpsarena.Vec3{X: 1}}); e != nil {
		t.Fatal(e)
	}
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.active[1].in) == 1 })
	close(start)
	for i, c := range []*Client{actor, target, other} {
		u := read(t, c)
		if u.Tick != 2 {
			t.Fatal(u.Tick)
		}
		if i == 2 {
			if len(u.Events) != 0 {
				t.Fatalf("spectator got private events: %+v", u.Events)
			}
			continue
		}
		want := fpsarena.Event{Tick: 1, Actor: 1, Target: 2, Seq: 1, Kind: "hit"}
		if !slices.Equal(u.Events, []fpsarena.Event{want}) {
			t.Fatalf("seat %d odd step event: %+v", i+1, u.Events)
		}
	}
	for _, c := range []*Client{actor, target, other} {
		if u := read(t, c); len(u.Events) != 0 {
			t.Fatalf("event replay: %+v", u.Events)
		}
	}
}

func TestStaleConnectionCannotSubmitToReplacement(t *testing.T) {
	start := make(chan struct{})
	cfg := config()
	cfg.Start = start
	f := runRoom(t, cfg, false)
	old := f.dial(t, "one")
	if e := old.Send(fpsarena.Input{Seq: 31, Action: "use", Aim: fpsarena.Vec3{Y: 1}}); e != nil {
		t.Fatal(e)
	}
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.active[1].in) == 1 })
	old.Close()
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.active[1] == nil })
	replacement := f.dial(t, "one")
	if e := replacement.Send(fpsarena.Input{Seq: 1, Action: "use", Aim: fpsarena.Vec3{Y: 1}}); e != nil {
		t.Fatal(e)
	}
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.active[1].in) == 1 })
	close(start)
	u := read(t, replacement)
	if len(u.Events) != 1 || u.Events[0].Seq != 1 || u.Objects[1].SourceTick != 2 {
		t.Fatalf("replacement did not start cleanly: %+v", u)
	}
}

func TestBoundedSlowReaderReconnectsWithNewBaseline(t *testing.T) {
	cfg := config()
	cfg.Start = make(chan struct{})
	cfg.Mode = fpsrep.AOIDelta
	cfg.QueueDepth = 1
	cfg.WriteTimeout = 8 * time.Second
	f := runRoom(t, cfg, true)
	slow := f.dial(t, "one")
	if e := slow.conn.(*net.TCPConn).SetReadBuffer(1024); e != nil {
		t.Fatal(e)
	}
	fast := f.dial(t, "two")
	// 冻结物理钟，只放大复制样本以稳定填满慢席位的真实 TCP 缓冲。第二席位在另一 AOI。
	snap := fpsarena.Snapshot{Epoch: 7, Entities: []fpsarena.Entity{{ID: 1, Kind: fpsarena.Player}, {ID: 2, Kind: fpsarena.Player, Pos: fpsarena.Vec3{X: 500}}}}
	for i := 0; i < 10000; i++ {
		snap.Entities = append(snap.Entities, fpsarena.Entity{ID: uint64(100 + i), Kind: fpsarena.Crate})
	}
	publish := func() {
		t.Helper()
		snap.Tick += 2
		idx, e := fpsrep.Build(snap)
		if e != nil {
			t.Fatal(e)
		}
		f.publish(nil, time.Now().UnixNano(), idx)
		u := read(t, fast)
		if u.Tick != snap.Tick || len(u.Objects) != 1 {
			t.Fatalf("healthy seat failed at %d", u.Tick)
		}
	}
	for i := 0; i < 30 && f.QueueDisconnects() == 0; i++ {
		publish()
	}
	if f.QueueDisconnects() != 1 {
		t.Fatal("slow connection not evicted by bounded queue")
	}
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.active[1] == nil })
	slow.Close()
	next := f.dial(t, "one")
	wait := make(chan Update, 1)
	go func() { v, _ := next.Read(); wait <- v }()
	publish()
	u := <-wait
	if u.Tick != snap.Tick || len(u.Objects) != 10001 || u.Objects[100].SourceTick != snap.Tick {
		t.Fatalf("replacement must get baseline: tick=%d objects=%d", u.Tick, len(u.Objects))
	}
}

func TestCancelUnblocksPartialHandshakeAndRead(t *testing.T) {
	for _, by := range []string{"client-context", "client-close", "server-context"} {
		t.Run(by, func(t *testing.T) {
			cfg := config()
			cfg.Start = make(chan struct{})
			f := runRoom(t, cfg, false)
			ctx, cancel := context.WithCancel(f.ctx)
			defer cancel()
			c, e := Dial(ctx, f.addr, "one")
			if e != nil {
				t.Fatal(e)
			}
			defer c.Close()
			partial, e := net.Dial("tcp", f.addr)
			if e != nil {
				t.Fatal(e)
			}
			defer partial.Close()
			if _, e = partial.Write([]byte{0}); e != nil {
				t.Fatal(e)
			}
			ch := make(chan error, 1)
			go func() { _, e := c.Read(); ch <- e }()
			switch by {
			case "server-context":
				f.cancel()
			case "client-context":
				cancel()
			case "client-close":
				c.Close()
			}
			select {
			case e := <-ch:
				if e == nil {
					t.Error("expected close")
				}
			case <-time.After(time.Second):
				t.Fatal("Read blocked after cancellation")
			}
		})
	}
}

func TestLateOwnerDoesNotSkipSteps(t *testing.T) {
	if got := deadline(time.Unix(0, 0), 60); got.UnixNano() != int64(time.Second) {
		t.Fatal(got)
	}
	start := make(chan struct{})
	cfg := config()
	cfg.Start = start
	var done atomic.Uint64
	cfg.BeforeStep = func(n uint64, w *fpsarena.World) {
		if n == 1 {
			time.Sleep(70 * time.Millisecond)
		}
	}
	cfg.OnSnapshot = func(s fpsarena.Snapshot) {
		if old := done.Swap(s.Tick); s.Tick != old+1 {
			t.Errorf("owner skipped %d -> %d", old, s.Tick)
		}
	}
	f := runRoom(t, cfg, false)
	c := f.dial(t, "one")
	close(start)
	for tick := uint64(2); tick <= 6; tick += 2 {
		if u := read(t, c); u.Tick != tick {
			t.Fatalf("missed publish %d -> %d", tick, u.Tick)
		}
	}
}
