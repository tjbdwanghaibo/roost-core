package sessroute

import (
	"slices"
	"strings"
	"testing"
)

func TestDirectoryFreezesIndependentGroups(t *testing.T) {
	ids := DefaultIDs()
	ids.FPSFrame, ids.FPSStreamReady = ids.FPSStreamReady, ids.FPSFrame
	fps := FPSGroup(ids, 8192)
	other := GroupSpec{Name: "puzzle/v1", OwnerRole: "puzzle", ReadyID: 21001, FrameIDs: []uint32{21002}, Messages: []Message{{"PuzzleFrame", 21002, Downlink, true, "tiles", 1, 300}, {"PuzzleReady", 21001, Uplink, true, "empty", 0, 0}}}
	d, err := FreezeDirectory(ids.Controls(), []GroupSpec{fps, other}, 5)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Freeze(ids, 8192)
	g, ok := d.Group(Group)
	if err != nil || !ok || g.Profile != c.Profile() {
		t.Fatal(g, err)
	}
	if p, _ := d.Group(other.Name); p.Profile == g.Profile || !strings.HasPrefix(p.Profile, "puzzle/v1@") {
		t.Fatal(p.Profile)
	}
	slices.Reverse(fps.Messages)
	fps.Profile = g.Profile
	if _, err = FreezeDirectory(ids.Controls(), []GroupSpec{fps}); err != nil {
		t.Fatal("order changed digest", err)
	}
	f, _ := d.Lookup(ids.FPSFrame)
	if f.OwnerRole != "fps" || !f.Frame || f.Ready || f.Direction != Downlink || f.Profile != g.Profile {
		t.Fatal(f)
	}
	other.FrameIDs[0] = 1
	other.Messages[0].Format = "changed"
	if p, _ := d.Group("puzzle/v1"); p.FrameIDs[0] != 21002 {
		t.Fatal(p)
	}
	g.Messages[0].ID = 1
	g.FrameIDs[0] = 0
	if f, _ := d.Lookup(ids.FPSStreamReady); !f.Ready || f.Frame {
		t.Fatal(f)
	}
	if err = d.CheckPayloadBudget(8192); err == nil {
		t.Fatal("omitted envelope")
	}
	if err = d.CheckPayloadBudget(8192 + 6); err != nil {
		t.Fatal(err)
	}
	if _, err := Freeze(ids, 8192, ids.FPSFrame); err == nil {
		t.Fatal("fixed business collision")
	}
	if _, err := FreezeDirectory(ids.Controls(), []GroupSpec{fps, other}); err == nil {
		t.Fatal("missing frame")
	}
	changed := FPSGroup(DefaultIDs(), 8192)
	changed.Profile = g.Profile
	if _, err = FreezeDirectory(ids.Controls(), []GroupSpec{changed}); err == nil {
		t.Fatal("wrong pinned profile")
	}
}
func TestRejectBadDirectories(t *testing.T) {
	ids := DefaultIDs()
	for _, mutate := range []func(*GroupSpec){func(g *GroupSpec) { g.Messages[0].ID = 0 }, func(g *GroupSpec) { g.Messages[1].ID = ids.RouteClosed }, func(g *GroupSpec) { g.Messages[2].Direction = Uplink }, func(g *GroupSpec) { g.Name = "x/v1"; g.ReadyID = g.Messages[2].ID }, func(g *GroupSpec) { g.FrameIDs = nil }, func(g *GroupSpec) { g.FrameIDs = append(g.FrameIDs, g.FrameIDs[0]) }, func(g *GroupSpec) { g.Messages[0].MaxBody = -1 }, func(g *GroupSpec) { g.Messages[0].Routed = false }, func(g *GroupSpec) { g.Messages[1].MinBody = 0 }, func(g *GroupSpec) { g.OwnerRole = "" }} {
		g := FPSGroup(ids, 2048)
		mutate(&g)
		if _, err := FreezeDirectory(ids.Controls(), []GroupSpec{g}); err == nil {
			t.Fatal(g)
		}
	}
}
