package navasset

import (
	"bytes"
	"errors"
	"io"
	"math"
	"strings"
	"testing"
	"testing/iotest"
)

func TestRejectMalformedAsset(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*doc)
	}{
		{"format", func(d *doc) { d.Format = "other" }}, {"version", func(d *doc) { d.Version = 2 }}, {"up", func(d *doc) { d.Up = "Z" }}, {"units", func(d *doc) { d.Units = "cm" }}, {"missing version string", func(d *doc) { d.Unity = "" }}, {"radius", func(d *doc) { d.Radius = -1 }}, {"height", func(d *doc) { d.Height = 0 }},
		{"empty", func(d *doc) { d.Polys = []testPoly{} }}, {"missing area", func(d *doc) { d.Polys[0].Area = 1 }}, {"duplicate area", func(d *doc) { d.Areas = append(d.Areas, d.Areas[0]) }}, {"area range", func(d *doc) { d.Areas[0].ID = 32 }}, {"cost", func(d *doc) { d.Areas[0].Cost = 0 }}, {"duplicate id", func(d *doc) { d.Polys[0].ID = d.Polys[1].ID }}, {"negative id", func(d *doc) { d.Polys[0].ID = -1 }},
		{"short", func(d *doc) { d.Polys[0].V = d.Polys[0].V[:2] }}, {"repeated vertex", func(d *doc) { d.Polys[0].V[2] = d.Polys[0].V[0] }}, {"vertical", func(d *doc) { d.Polys[0].V = []Vec3{{0, 0, 0}, {0, 1, 0}, {2, 1, 0}} }}, {"bow tie", func(d *doc) { d.Polys[0].V[2], d.Polys[0].V[3] = d.Polys[0].V[3], d.Polys[0].V[2] }}, {"concave", func(d *doc) { d.Polys[0].V[2] = Vec3{.4, 0, .4} }}, {"coordinate bound", func(d *doc) { d.Polys[0].V[0].Y = 1e8 }}, {"polygon count limit per face", func(d *doc) {
			for len(d.Polys[0].V) <= maxPerPoly {
				d.Polys[0].V = append(d.Polys[0].V, Vec3{})
			}
		}},
		{"unknown source", func(d *doc) { d.Doors[0].From = 4 }}, {"self", func(d *doc) { d.Doors[0].To = d.Doors[0].From }}, {"duplicate directed pair", func(d *doc) { d.Doors = append(d.Doors, d.Doors[0]) }}, {"point portal", func(d *doc) { d.Doors[0].Right = d.Doors[0].Left }}, {"portal overhang", func(d *doc) { d.Doors[0].Left.Z = -.1 }}, {"outside source", func(d *doc) { d.Doors[0].Left.X -= .02 }}, {"one sided", func(d *doc) {
			for i := range d.Polys[1].V {
				d.Polys[1].V[i].X += .01
			}
		}}, {"straddles distinct edges", func(d *doc) { d.Doors[0].Left = Vec3{0, 0, 0}; d.Doors[0].Right = Vec3{2, 1, 2} }},
		{"vertically detached", func(d *doc) { d.Doors[0].Right.Y += 2 }}, {"wrong level", func(d *doc) {
			for i := range d.Polys[1].V {
				d.Polys[1].V[i].Y += 4
			}
		}}, {"same interior side", func(d *doc) { d.Polys[1].V = d.Polys[0].V }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := ramp()
			tc.change(&d)
			if m, e := Load(bytes.NewReader(encode(t, d))); e == nil || m != nil {
				t.Fatalf("accepted %s", tc.name)
			}
		})
	}
}
func TestStrictJSONAndFailures(t *testing.T) {
	base := string(encode(t, ramp()))
	for _, sample := range []string{"", base[:len(base)-1], base + "{}", base + " junk", strings.Replace(base, `"agentTypeId":-7,`, "", 1), strings.Replace(base, `"agentTypeId":-7`, `"agentTypeId":-7,"agentTypeId":0`, 1), strings.Replace(base, `"portals":`, `"offMeshConnections":[],"portals":`, 1), strings.Replace(base, `"areas":`, `"Areas":`, 1), strings.Replace(base, `"x":0,`, "", 1), strings.Replace(base, `"x":0`, `"x":1e999`, 1), strings.Replace(base, `"x":0`, `"x":null`, 1), strings.Replace(base, `"x":0`, `"x":NaN`, 1), strings.Replace(base, `"from":30`, `"from":null`, 1), strings.Replace(base, `"from":30`, `"from":1.5`, 1), strings.Replace(base, `"from":30`, `"from":2147483648`, 1)} {
		if m, e := Load(strings.NewReader(sample)); m != nil || e == nil {
			t.Fatalf("accepted invalid JSON %.160s", sample)
		}
	}
	if m, e := Load(nil); m != nil || e == nil {
		t.Fatal("nil reader")
	}
	bad := errors.New("read failed")
	if m, e := Load(io.MultiReader(strings.NewReader(base), iotest.ErrReader(bad))); m != nil || !errors.Is(e, bad) {
		t.Fatalf("lost read error: %v", e)
	}
	if _, e := Load(iotest.OneByteReader(strings.NewReader(base))); e != nil {
		t.Fatal(e)
	}
}

type spaceReader struct{}

func (spaceReader) Read(b []byte) (int, error) {
	for i := range b {
		b[i] = ' '
	}
	return len(b), nil
}
func TestByteLimitIncludesTrailingWhitespace(t *testing.T) {
	base := encode(t, ramp())
	m, e := Load(io.MultiReader(bytes.NewReader(base), io.LimitReader(spaceReader{}, maxBytes+1-int64(len(base)))))
	if m != nil || e == nil || !strings.Contains(e.Error(), "bytes") {
		t.Fatalf("limit error: %v", e)
	}
}

func TestPolygonValidationSimpleConvexNotStar(t *testing.T) {
	p := testPoly{ID: 7}
	for i := 0; i < 5; i++ {
		a := float64((i*2)%5) * 2 * math.Pi / 5
		p.V = append(p.V, Vec3{math.Cos(a), 0, math.Sin(a)})
	}
	if _, err := Load(bytes.NewReader(encode(t, fixture(p)))); err == nil {
		t.Fatal("accepted pentagram")
	}
	p.V = []Vec3{{0, 0, 0}, {1, .1, 0}, {2, .2, 0}, {0, 0, 2}}
	m := mesh(t, fixture(p))
	s := Vec3{.3, .03, .2}
	r := route(t, m, s, s, 0)
	if len(r.Waypoints) != 1 {
		t.Fatal(r)
	}
}
func TestTrianglesNonAxisAlignedDoor(t *testing.T) {
	d := fixture(testPoly{71, 0, []Vec3{{-1, 0, -1}, {1, 0, -1}, {-1, 2, 1}}}, testPoly{900, 0, []Vec3{{1, 0, -1}, {1, 2, 1}, {-1, 2, 1}}})
	p := Portal{71, 900, Vec3{.5, .5, -.5}, Vec3{-.5, 1.5, .5}}
	d.Doors = []Portal{p, reverse(p)}
	m := mesh(t, d)
	r := route(t, m, Vec3{-.7, .3, -.7}, Vec3{.7, 1.7, .7}, 0)
	if !slicesEqualVec(r.Waypoints, []Vec3{{-.7, .3, -.7}, {0, 1, 0}, {.7, 1.7, .7}}) {
		t.Fatal(r)
	}
}
func slicesEqualVec(a, b []Vec3) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if dist(a[i], b[i]) > 1e-8 {
			return false
		}
	}
	return true
}
func FuzzLoad(f *testing.F) {
	f.Add(encode(f, ramp()))
	f.Add([]byte(`{"version":null}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 2<<20 {
			t.Skip()
		}
		m, e := Load(bytes.NewReader(b))
		if e == nil {
			if m == nil || m.Info().Polygons == 0 {
				t.Fatal("partial mesh")
			}
			_, _ = m.Route(Vec3{}, Vec3{}, .5)
		} else if m != nil {
			t.Fatal("invalid mesh returned")
		}
	})
}
