package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
	"github.com/tjbdwanghaibo/roost-core/service/dungeon"
)

// 单元测试专用不动三球：没有尾鞭轨迹，不可充当动作证据；原生负对照用它验证必然不能过验收。
func stationaryTestInput() string {
	const poses = `[{"p":[0,0,0],"q":[0,0,0,1]},{"p":[1,0,0],"q":[0,0,0,1]},{"p":[2,0,0],"q":[0,0,0,1]}]`
	return fmt.Sprintf(`{"version":1,"sourceSHA256":"%s","clip":"UNIT-ONLY stationary spheres, not a dragon","hz":60,"active":[0,0.045],"parts":[{"id":"a","bone":"a","radius":0.1},{"id":"b","bone":"b","radius":0.1},{"id":"c","bone":"c","radius":0.1}],"frames":[{"t":0,"poses":%s},{"t":0.045,"poses":%s}]}`, strings.Repeat("0", 64), poses, poses)
}

const testScene = `{"version":1,"tickHz":60,"chain":["a","b","c"],"players":[{"id":1,"center":[1,0,0],"radius":0.1},{"id":2,"center":[2,0,0],"radius":0.1},{"id":3,"center":[0,0,0],"radius":0.1},{"id":4,"center":[0,0,3],"radius":0.1},{"id":5,"center":[0,0,4],"radius":0.1}],"protectedPlayer":1,"pillar":{"center":[6,0,0],"halfExtents":[0.5,0.5,0.5]},"drive":{"massKg":1,"kp":180,"kd":22,"maxForceN":250}}`

func testSetup(t *testing.T) *setup {
	t.Helper()
	s, _, err := loadScene(strings.NewReader(testScene))
	if err != nil {
		t.Fatal(err)
	}
	c, err := battleasset.Load(strings.NewReader(stationaryTestInput()))
	if err != nil {
		t.Fatal(err)
	}
	d, err := prepare(c, s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestFixtureRejectsInvalidGeometryOrRoster(t *testing.T) {
	for _, tc := range [][2]string{{`"version":1`, `"version":2`}, {`"version":1`, `"extra":true,"version":1`}, {`"a","b","c"`, `"a","b"`}, {`"a","b","c"`, `"a","b","a"`}, {`"id":5`, `"id":2`}, {`"protectedPlayer":1`, `"protectedPlayer":9`}, {`"center":[0,0,3]`, `"center":[0,null,3]`}, {`"center":[0,0,3]`, `"center":[0,3]`}, {`"center":[0,0,3]`, `"center":null`}, {`"center":[0,0,3]`, `"center":[6,0,0]`}, {`"halfExtents":[0.5,0.5,0.5]`, `"halfExtents":[0.5,0.5,0]`}, {`"maxForceN":250`, `"maxForceN":-2`}} {
		if _, _, err := loadScene(strings.NewReader(strings.Replace(testScene, tc[0], tc[1], 1))); err == nil {
			t.Errorf("accepted %s", tc[1])
		}
	}
	if _, _, err := loadScene(strings.NewReader(testScene + " {}")); err == nil {
		t.Fatal("trailing data accepted")
	}
	d := testSetup(t)
	d.Chain[1] = "unmapped"
	if _, err := prepare(d.clip, d.scene); err == nil {
		t.Fatal("accepted unknown clip part")
	}
}

func TestTwinSpecificationsAndLastStep(t *testing.T) {
	d := testSetup(t)
	a, b := d.spec("a", false), d.spec("b", true)
	if len(a.Members) != 5 || len(a.Bodies) != 3 || len(b.Bodies) != 4 || len(a.ContactPairs) != 0 || len(b.ContactPairs) != 2 || len(a.Points) != 2 {
		t.Fatalf("specs: %+v, %+v", a, b)
	}
	for i, v := range a.Bodies {
		if v != b.Bodies[i] || v.Shape != jolt.Sphere || i == 0 && v.Motion != jolt.Kinematic || i > 0 && (v.Motion != jolt.Dynamic || v.Mass != 1) {
			t.Fatalf("body %d %+v", i, v)
		}
	}
	if a.Points[0].Anchor != (jolt.Vec3{0.5, 0, 0}) || b.Points[1] != a.Points[1] || b.Bodies[3].Motion != jolt.Static || b.ContactPairs[1] != (dungeon.Pair{A: 3, B: 0}) {
		t.Fatal("setup mismatch")
	}
	id := d.identity("scene-hash")
	if id.StepNs != 16666666 || id.Expected != 3 || id.LastClip[1] != 0.045 || id.LastPhysics[1] <= id.LastClip[1] || id.NativeStepS != float64(float32(id.StepS)) {
		t.Fatalf("wrong final interval: %+v", id)
	}
}

func TestForceCapAndVelocityFeedback(t *testing.T) {
	d := drive{Mass: 3, KP: 140, KD: 20, Limit: 7}
	f := pd(d, v3{}, v3{3, 4, 0}, v3{}, v3{}, 0.05)
	if math.Abs(norm(f)-7) > 1e-10 || math.Abs(f[0]/f[1]-0.75) > 1e-10 {
		t.Fatal(f)
	}
	f = pd(d, v3{}, v3{0.05, 0, 0}, v3{}, v3{1, 0, 0}, 0.05)
	if norm(f) > 1e-10 {
		t.Fatal("force for matched velocity and position", f)
	}
}

func TestWitnessRequiresMatchingContactAndImaginaryPenetration(t *testing.T) {
	d := testSetup(t)
	a := worldSample{Centers: []v3{{}, {6, 0, 0}, {2, 0, 0}}}
	b := worldSample{Centers: []v3{{}, {5.4, 0, 0}, {3, 0, 0}}, InContact: []bool{false, true}}
	if measure(d, 2, a, b, nil) != nil {
		t.Fatal("different link contact misattributed")
	}
	b.InContact[0] = true
	w := measure(d, 3, a, b, nil)
	if w == nil || w.Part != "b" || w.Tick != 3 || math.Abs(w.Saved-0.6) > 1e-6 || math.Abs(w.Separation-0.6) > 1e-6 {
		t.Fatalf("witness %+v", w)
	}
}

func TestVerdictNeedsAllEvidence(t *testing.T) {
	d := testSetup(t)
	makeReport := func() *report {
		build := func(gen uint64) *worldResult {
			w := &worldResult{Instance: dungeon.Ref{Generation: gen}, Steps: d.ticks, Frames: d.ticks + 1}
			for _, p := range d.Players {
				w.Players = append(w.Players, playerResult{ID: uint64(p.ID)})
			}
			return w
		}
		r := &report{Open: build(1), Pillar: build(2), Witness: &blocking{Saved: 0.2}}
		r.Open.Players[0].Count = 1
		r.Pillar.Players[1].Count = 1
		r.Pillar.ContactTicks = 2
		return r
	}
	r := makeReport()
	r.evaluate(d)
	if !r.Pass {
		t.Fatalf("%+v", r.Checks)
	}
	for _, f := range []func(*report){func(r *report) { r.Pillar.Instance = r.Open.Instance }, func(r *report) { r.Open.Frames-- }, func(r *report) { r.Pillar.ContactTicks = 0 }, func(r *report) { r.Witness = nil }, func(r *report) { r.Witness.Saved = 1e-8 }, func(r *report) { r.Open.Players[0].Count = 0 }, func(r *report) { r.Pillar.Players[0].Count = 1 }, func(r *report) { r.Pillar.Players[1].Count = 0 }, func(r *report) { r.Open.Players[3].Count = 2 }} {
		r := makeReport()
		f(r)
		r.evaluate(d)
		if r.Pass {
			t.Fatal("incomplete evidence passed")
		}
	}
}

func TestMissingInputReturnsFailureJSON(t *testing.T) {
	var out, stderr bytes.Buffer
	code := command(nil, &out, &stderr)
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || code == 0 || r.Pass || r.Error == "" {
		t.Fatalf("code=%d output=%s", code, out.Bytes())
	}
}
