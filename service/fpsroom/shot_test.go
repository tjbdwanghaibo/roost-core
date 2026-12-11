package fpsroom

import (
	"bytes"
	"encoding/hex"
	"math"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
)

func shotScenario(t *testing.T, start chan struct{}) Config {
	cfg := config()
	cfg.Start = start
	cfg.Scenario.Players = 32
	cfg.Tokens["far"] = 17
	cfg.BeforeStep = func(n uint64, w *fpsarena.World) {
		switch n {
		case 1:
			if err := w.Submit(1, fpsarena.Input{Seq: 11, Action: "fire", Aim: fpsarena.Vec3{X: 1}}); err != nil {
				t.Error(err)
			}
		case 2:
			if err := w.Submit(1, fpsarena.Input{Seq: 12, Action: "fire", Aim: fpsarena.Vec3{X: 1}}); err == nil {
				t.Error("cooldown rejected input expected")
			}
			if err := w.Submit(5, fpsarena.Input{Seq: 75, Action: "bolt", Aim: fpsarena.Vec3{Y: 1}}); err != nil {
				t.Error(err)
			}
		}
	}
	return cfg
}

func TestMixedStreamShotsAndPrivateEvents(t *testing.T) {
	start := make(chan struct{})
	f := runRoom(t, shotScenario(t, start), false)
	var clients []*Client
	for _, tok := range []string{"one", "two", "three", "far"} {
		var c *Client
		if tok == "two" {
			c = f.dial(t, tok)
		} else {
			var err error
			c, err = DialWithShots(f.ctx, f.addr, tok)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { c.Close() })
		}
		clients = append(clients, c)
	}
	close(start)
	for idx, c := range clients {
		u := read(t, c)
		if u.Tick != 2 {
			t.Fatal(u.Tick)
		}
		if idx < 2 {
			if len(u.Events) != 1 || u.Events[0].Target != 2 || u.Events[0].Tick != 1 || u.Events[0].Kind != "hit" {
				t.Fatal("private hit missing", u.Events)
			}
		} else if len(u.Events) != 0 {
			t.Fatal("private receipts leaked", u.Events)
		}
		if idx == 1 || idx == 3 {
			if len(u.Shots) != 0 {
				t.Fatalf("legacy/far seat got shots: %+v", u.Shots)
			}
			continue
		}
		if len(u.Shots) != 2 {
			t.Fatalf("not exactly odd and even: %+v", u.Shots)
		}
		a, b := u.Shots[0], u.Shots[1]
		if a.Kind != fpsarena.ShotFire || a.Tick != 1 || a.Actor != 1 || a.Seq != 11 || math.Abs(a.End.X+.32) > .0001 || b.Kind != fpsarena.ShotBolt || b.Tick != 2 || b.Actor != 5 || b.Seq != 75 || b.End.Y != 3.55 || b.Start.Y != 1.55 {
			t.Fatal(u.Shots)
		}
	}
	for _, c := range clients {
		u := read(t, c)
		if u.Tick != 4 || len(u.Shots) != 0 || len(u.Events) != 0 {
			t.Fatal("replay or continuing bolt emitted again", u.Tick, u.Shots, u.Events)
		}
	}
}

func TestLegacyGoldenAndShotEnvelopeBounds(t *testing.T) {
	rep := []byte{0xa1, 0xb2}
	old, err := updateFrame(123, rep, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hex.EncodeToString(old) != "0000001114000000000000007b000000020000a1b2" {
		t.Fatalf("legacy bytes changed: %x", old)
	}
	v := fpsarena.Shot{Tick: 11, Actor: 2, Seq: 123, Kind: fpsarena.ShotFire, Start: fpsarena.Vec3{X: -10.51}, End: fpsarena.Vec3{X: 13.49}}
	b, err := encodeUpdate(123, rep, nil, true, []fpsarena.Shot{v})
	if err != nil {
		t.Fatal(err)
	}
	if b[4] != shotUpdate || int(be.Uint32(b)) != len(b)-4 || !bytes.Equal(old[5:], b[7+shotSize:]) {
		t.Fatal("did not preserve nested legacy envelope")
	}
	body, shots, err := splitShots(b[5:])
	if err != nil || len(shots) != 1 || shots[0] != v || !bytes.Equal(body, old[5:]) {
		t.Fatal(shots, err)
	}
	for n := 0; n < 2+shotSize; n++ {
		if _, _, err = splitShots(b[5 : 5+n]); err == nil {
			t.Fatalf("truncated shot at %d", n)
		}
	}
	for _, delta := range []func([]byte){func(p []byte) { be.PutUint16(p, 257) }, func(p []byte) { p[22] = 3 }, func(p []byte) { be.PutUint32(p[18:], 0) }, func(p []byte) { be.PutUint32(p[35:], 100000) }} {
		bad := bytes.Clone(b[5:])
		delta(bad)
		if _, _, err = splitShots(bad); err == nil {
			t.Fatal("malformed shot accepted", bad)
		}
	}
	if _, err = encodeUpdate(1, rep, nil, true, make([]fpsarena.Shot, maxShots+1)); err == nil {
		t.Fatal("unbounded encode")
	}
	if _, _, _, err = parseUpdate(b[5:], 2); err == nil {
		t.Fatal("legacy parser accepted extended envelope")
	}
}
