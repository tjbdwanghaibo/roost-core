package battleasset_test

import (
	"math"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
)

const good = `{"version":1,"sourceSHA256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","clip":"TailSwipe","hz":4,"parts":[{"id":"tip","bone":"Tail.End","radius":0.2}],"frames":[{"t":0,"poses":[{"p":[0,1,0],"q":[0,0,0,1]}]},{"t":0.25,"poses":[{"p":[1,1,0],"q":[0,-0.8660254037844386,0,-0.5]}]}],"active":[0.05,0.2]}`

func TestSample(t *testing.T) {
	c, err := battleasset.Load(strings.NewReader(good))
	if err != nil {
		t.Fatal(err)
	}
	dst := make([]battleasset.Pose, 1)
	if err = c.Sample(.125, dst); err != nil {
		t.Fatal(err)
	}
	p := dst[0]
	if p.P[0] != .5 || math.Abs(p.Q[1]-.5) > 1e-8 || math.Abs(p.Q[3]-math.Sqrt(.75)) > 1e-8 {
		t.Fatalf("midpoint shortest arc: %+v", p)
	}
	if err = c.Sample(.26, dst); err == nil {
		t.Fatal("implicitly looped")
	}
	if err = c.Sample(math.NaN(), dst); err == nil {
		t.Fatal("NaN time")
	}
	parts := c.Parts()
	parts[0].ID = "bad"
	if c.Parts()[0].ID != "tip" {
		t.Fatal("mutated shared clip")
	}
}
func TestMalformed(t *testing.T) {
	for _, edit := range [][2]string{{`"version":1`, `"version":2`}, {`"t":0.25`, `"t":0`}, {`"p":[0,1,0]`, `"p":[0,1]`}, {`[0,0,0,1]`, `[0,0,0,2]`}, {`0.05,0.2`, `0,1`}, {`"radius":0.2`, `"radius":0`}, {`"poses":`, `"unknown":`}} {
		if _, err := battleasset.Load(strings.NewReader(strings.Replace(good, edit[0], edit[1], 1))); err == nil {
			t.Fatal(edit)
		}
	}
	if _, err := battleasset.Load(strings.NewReader(good + `{}`)); err == nil {
		t.Fatal("second object")
	}
}
