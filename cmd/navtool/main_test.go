package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestNavtoolStatus(t *testing.T) {
	var out, errbuf bytes.Buffer
	call := func(want int, args ...string) {
		t.Helper()
		out.Reset()
		errbuf.Reset()
		if have := run(args, &out, &errbuf); have != want {
			t.Fatalf("%q: exit %d != %d; %s %s", args, have, want, out.String(), errbuf.String())
		}
	}
	call(0, "--help")
	call(1, "route")
	call(1, "route", "missing", "-from", "NaN,0,0", "-to", "0,0,0")
	call(1, "route", "missing", "-from", "0,0,0", "-to", "0,0,0", "-vertical", "-1")
	call(1, "inspect", filepath.Join(t.TempDir(), "absent"))
	f := filepath.Join(t.TempDir(), "flat.nav.json")
	const pkg = `{"format":"roost.navmesh","version":1,"units":"m","up":"Y","agentTypeId":0,"unityVersion":"unit-test","agentRadius":0.5,"agentHeight":2,"areas":[{"id":0,"cost":1}],"polygons":[{"id":1,"area":0,"vertices":[{"x":0,"y":0,"z":0},{"x":4,"y":0,"z":0},{"x":0,"y":0,"z":4}]}],"portals":[]}`
	if e := os.WriteFile(f, []byte(pkg), 0600); e != nil {
		t.Fatal(e)
	}
	call(0, "inspect", f)
	var info struct{ Polygons int }
	if e := json.Unmarshal(out.Bytes(), &info); e != nil || info.Polygons != 1 {
		t.Fatalf("bad inspect: %s", out.String())
	}
	call(0, "route", f, "-from", "1,0,1", "-to", "1,0,2")
	var ok struct {
		Status   string
		Corridor []int
	}
	if e := json.Unmarshal(out.Bytes(), &ok); e != nil || ok.Status != "complete" || len(ok.Corridor) != 1 {
		t.Fatalf("bad route: %s", out.String())
	}
	call(3, "route", f, "-from", "1,20,1", "-to", "1,0,2")
	if !bytes.Contains(out.Bytes(), []byte("outside_mesh")) {
		t.Fatalf("bad error: %s", out.String())
	}
}
