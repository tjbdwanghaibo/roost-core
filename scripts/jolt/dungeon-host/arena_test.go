package main

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/scripts/jolt/dungeon-host/encounter"
)

// Transport/lifecycle regression ONLY. Three spheres move as a unit along Z;
// the fourth is a separate, non-tail weak point. Not evidence of a dragon animation.
func fixture(t *testing.T) (*battleasset.Clip, encounter.Scene) {
	t.Helper()
	const pose = `[{"p":[0,0,%d],"q":[0,0,0,1]},{"p":[1,0,%d],"q":[0,0,0,1]},{"p":[2,0,%d],"q":[0,0,0,1]},{"p":[8,0,0],"q":[0,0,0,1]}]`
	raw := fmt.Sprintf(`{"version":1,"clip":"mechanical-test-only","sourceSHA256":"%s","hz":30,"active":[0,0.5],"parts":[{"id":"root","bone":"a","radius":0.12},{"id":"mid","bone":"b","radius":0.12},{"id":"tip","bone":"c","radius":0.12},{"id":"weak","bone":"d","radius":0.2}],"frames":[{"t":0,"poses":%s},{"t":1,"poses":%s}]}`, strings.Repeat("0", 64), fmt.Sprintf(pose, 0, 0, 0), fmt.Sprintf(pose, 1, 1, 1))
	c, e := battleasset.Load(strings.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	s, e := encounter.LoadScene(strings.NewReader(`{"version":1,"tickHz":60,"chain":["root","mid","tip"],"players":[{"id":11,"center":[2,0,0],"radius":0.2},{"id":22,"center":[8,0,0.5],"radius":0.2},{"id":33,"center":[8,0,-1],"radius":0.2},{"id":44,"center":[8.5,0,1],"radius":0.2},{"id":55,"center":[7.3,0,0.7],"radius":0.2}],"protectedPlayer":22,"pillar":{"center":[2,0,0.6],"halfExtents":[0.2,0.5,0.1]},"drive":{"massKg":1,"kp":150,"kd":20,"maxForceN":180}}`))
	if e != nil {
		t.Fatal(e)
	}
	return c, s
}
func TestListenScope(t *testing.T) {
	for _, s := range []string{"localhost:7777", ":7777", "0.0.0.0:7777", "[::]:7777", "10.0.0.1:7777", "127.0.0.1:http", "[::1%lo0]:7777"} {
		if _, e := loopback(s); e == nil {
			t.Error(s)
		}
	}
	for _, s := range []string{"127.0.0.1:7777", "[::1]:0"} {
		if _, e := loopback(s); e != nil {
			t.Fatal(e)
		}
	}
}
func TestProxyCannotPassThroughThinPillar(t *testing.T) {
	b := encounter.Box{Center: &encounter.Vec{}, Half: &encounter.Vec{0.01, 2, 0.3}}
	p := walk(encounter.Vec{-2, 0, 0}, .2, 4, .05, b)
	if math.Abs(p[0]+.21) > 1e-8 || p[2] != .05 {
		t.Fatal(p)
	}
	if visible(encounter.Vec{-2, 0, 0}, encounter.Vec{2, 0, 0}, b) {
		t.Fatal("attack through pillar")
	}
	if !visible(encounter.Vec{-2, 0, 0}, encounter.Vec{-2, 0, 1}, b) {
		t.Fatal("unobstructed player blocked")
	}
}
