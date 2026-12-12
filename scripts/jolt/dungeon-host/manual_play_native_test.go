//go:build jolt && cgo

package main

import (
	"github.com/tjbdwanghaibo/roost-core/scripts/jolt/dungeon-host/encounter"
	"testing"
	"time"
)

// 单扫夹具只证明第一击。本例沿用原生世界的全部历史，不重置尾链、不免伤；
// 连续 128 次挥击以后还要能离开柱后、在同一局的暴露侧挨打、最后正常重开。
func TestManualDragonRepeatedCover(t *testing.T) {
	a, e := load("../testdata/dragon/TailSweep.battle.json", "../testdata/dragon/encounter.play.json")
	if e != nil {
		t.Fatal(e)
	}
	defer a.close()
	j, code := a.join()
	if code != 200 || j.ID != 1 {
		t.Fatal(code, j.ID)
	}
	seq := int64(0)
	walk := func(x, z float64, n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if i%6 == 0 {
				seq++
				if a.input(j.Token, seq, x, z, false) != 200 {
					t.Fatal("rejected input")
				}
			}
			if err := a.tick(time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	contact := 0
	cycle := int(2 * a.stepsPerLeg)
	for i := 0; i < 128; i++ {
		for k := 0; k < cycle; k++ {
			if err := a.tick(time.Now()); err != nil {
				t.Fatal(err)
			}
			if a.sample.Contact {
				contact++
			}
		}
		if a.slots[0].HP != 100 || a.sample.Tick != uint64((i+1)*cycle) {
			t.Fatalf("cover failed in swing %d hp=%d tick=%d", i, a.slots[0].HP, a.sample.Tick)
		}
	}
	if contact == 0 {
		t.Fatal("no native pillar contacts")
	}
	cover := a.slots[0].P
	// Three cardinal inputs walk around the end (not through the collider).
	walk(0, 1, 43)
	walk(-1, 0, 47)
	walk(0, -1, 43)
	exposed := a.slots[0].P
	if exposed[0] > .7 {
		t.Fatalf("did not walk around pillar: %v", exposed)
	}
	walk(0, 0, cycle*12)
	if a.slots[0].HP != 0 || !a.ended() {
		t.Fatalf("exposed player never defeated: %v hp=%d", exposed, a.slots[0].HP)
	}
	terminal := a.sample.Tick
	walk(1, 0, 12)
	if a.sample.Tick != terminal || a.slots[0].P != exposed {
		t.Fatal("terminal not frozen")
	}
	if a.leave(j.Token) != 200 {
		t.Fatal("leave")
	}
	j2, code := a.join()
	if code != 200 || j2.Token == j.Token || a.slots[0].HP != 100 || a.slots[0].P != cover || a.ended() {
		t.Fatal("fresh solo session not restored")
	}
	j = j2
	walk(0, 1, 12)
	if a.sample.Tick != 12 || a.slots[0].P == cover {
		t.Fatal("no movement after restart")
	}
	t.Logf("128 attacks shielded at %v, %d solver-contact steps, walked to %v and lost; new session moving", cover, contact, exposed)
	// 移走柱，在完全相同的出生坐标也必须中招，不能靠站在扫尾范围之外通过。
	a.close()
	b, e := load("../testdata/dragon/TailSweep.battle.json", "../testdata/dragon/encounter.play.json")
	if e != nil {
		t.Fatal(e)
	}
	defer b.close()
	b.release()
	b.scene.Pillar.Center = &encounter.Vec{40, 1.35, -5.35}
	if e = b.reset(); e != nil {
		t.Fatal(e)
	}
	if _, code = b.join(); code != 200 {
		t.Fatal(code)
	}
	for i := 0; i < cycle; i++ {
		if e = b.tick(time.Now()); e != nil {
			t.Fatal(e)
		}
	}
	if b.slots[0].P != cover || b.slots[0].HP != 88 {
		t.Fatalf("no-pillar control: %v hp=%d", b.slots[0].P, b.slots[0].HP)
	}
}
