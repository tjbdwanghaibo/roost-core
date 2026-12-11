package fpsroom

import (
	"bytes"
	"context"
	"math"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

func TestFrameBoundsAndFixedInputSchema(t *testing.T) {
	in := fpsarena.Input{Seq: 123, MoveX: -.9, MoveZ: .1, Aim: fpsarena.Vec3{X: 1, Y: -.5, Z: .01}, Action: "use", SeenTick: 7}
	b, e := inputFrame(in)
	if e != nil {
		t.Fatal(e)
	}
	p, e := readFrame(bytes.NewReader(b), inputMsg, inputSize)
	if e != nil {
		t.Fatal(e)
	}
	out, e := parseInput(p, false)
	if e != nil || in != out {
		t.Fatalf("round trip: %+v %v", out, e)
	}
	for _, h := range [][]byte{{0, 0, 0, 0, inputMsg}, {255, 255, 255, 255, inputMsg}, {0, 0, 0, inputSize + 1, hello}, b[:len(b)-1]} {
		if _, e = readFrame(bytes.NewReader(h), inputMsg, inputSize); e == nil {
			t.Fatal("invalid header or truncation accepted")
		}
	}
	if _, e = parseInput(append(p, 0), false); e == nil {
		t.Fatal("unexpected client field accepted")
	}
	p[4] = 255
	if _, e = parseInput(p, false); e == nil {
		t.Fatal("unknown action accepted")
	}
	p[4] = 0
	be.PutUint64(p[13:], math.Float64bits(math.NaN()))
	if _, e = parseInput(p, false); e == nil {
		t.Fatal("non-finite motion accepted")
	}
	if _, e = inputFrame(fpsarena.Input{Aim: fpsarena.Vec3{X: math.Inf(1)}}); e == nil {
		t.Fatal("non-finite local input accepted")
	}
}

func TestUpdateEnvelopeIntegrity(t *testing.T) {
	ev := []fpsarena.Event{{Tick: 1, Actor: 1, Target: 2, Seq: 1, Kind: "a"}, {Tick: 2, Actor: 2, Target: 2, Seq: 2, Kind: "b"}}
	rep := []byte{4, 5, 6}
	b, e := updateFrame(123, rep, ev)
	if e != nil {
		t.Fatal(e)
	}
	stamp, r, v, e := parseUpdate(b[5:], 2)
	if e != nil || stamp != 123 || !bytes.Equal(r, rep) || !slices.Equal(v, ev) {
		t.Fatal(stamp, r, v, e)
	}
	if _, _, _, e = parseUpdate(b[5:], 3); e == nil {
		t.Fatal("out-of-seat event accepted")
	}
	for n := 0; n < len(b)-5; n++ {
		if _, _, _, e = parseUpdate(b[5:5+n], 2); e == nil {
			t.Fatalf("truncated envelope at %d", n)
		}
	}
	if _, _, _, e = parseUpdate(append(b[5:], 0), 2); e == nil {
		t.Fatal("trailing data accepted")
	}
}

func TestWriteDeadlineWithoutOwnerIO(t *testing.T) {
	cfg := config()
	cfg.WriteTimeout = 20 * time.Millisecond
	s, e := New(cfg)
	if e != nil {
		t.Fatal(e)
	}
	idx, e := fpsrep.Build(s.world.Step())
	if e != nil {
		t.Fatal(e)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := &peer{id: 1, view: 1, ctx: ctx, cancel: cancel, out: make(chan publication, 1)}
	p.out <- publication{index: idx, source: time.Now().UnixNano()}
	done := make(chan struct{})
	go func() { s.writePeer(a, p); close(done) }()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("stalled TCP writer did not honor deadline")
	}
}

func TestInputQueueAndDefaultRunningClock(t *testing.T) {
	cfg := config()
	cfg.Start = make(chan struct{})
	f := runRoom(t, cfg, false)
	c := f.dial(t, "one")
	for n := 1; n <= inputDepth+1; n++ {
		if e := c.Send(fpsarena.Input{Seq: uint32(n)}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := c.Read(); e == nil {
		t.Fatal("accepted more than bounded pre-start input queue")
	}
	await(t, func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.active[1] == nil })
	cfg.Start = nil
	g := runRoom(t, cfg, false)
	live := g.dial(t, "one")
	if u := read(t, live); u.Tick < 2 || u.Tick%2 != 0 {
		t.Fatalf("nil Start did not run: %d", u.Tick)
	}
}
