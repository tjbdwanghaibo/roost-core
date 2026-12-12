package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// fakeHelperEnv 让本测试二进制充当 roost-navbake 子进程：读 RNB1，按输入三角形各出一个面、
// 不出门，写回 RNO1。它不做 Recast，只用来走通 edit 的命令行、退出码与输出格式；
// 真实烘焙见 gameplay/navbake 的 navintegration 测试。
const fakeHelperEnv = "NAVTOOL_FAKE_NAVBAKE"

func TestMain(m *testing.M) {
	if os.Getenv(fakeHelperEnv) == "1" {
		if err := fakeNavbake(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "fake navbake:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeNavbake(r io.Reader, w io.Writer) error {
	in, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(in) < 4 || string(in[:4]) != "RNB1" {
		return fmt.Errorf("bad magic")
	}
	in = in[4:]
	u32 := func() uint32 { v := binary.LittleEndian.Uint32(in); in = in[4:]; return v }
	f32 := func() float64 { return float64(math.Float32frombits(u32())) }
	u32() // nx
	u32() // nz
	u32() // tileSize
	agent := int32(u32())
	var cfg [12]float64
	for i := range cfg {
		cfg[i] = f32()
	}
	type vec struct {
		X float64 `json:"x"`
		Y float64 `json:"y"`
		Z float64 `json:"z"`
	}
	type face struct {
		ID       int   `json:"id"`
		Area     int   `json:"area"`
		Vertices []vec `json:"vertices"`
	}
	faces := []face{}
	for i, n := 0, int(u32()); i < n; i++ {
		u32() // area: the fixture only uses area 0
		f := face{ID: i}
		for k := 0; k < 3; k++ {
			f.Vertices = append(f.Vertices, vec{f32(), f32(), f32()})
		}
		faces = append(faces, f)
	}
	tiles := int(u32())
	var out bytes.Buffer
	put := func(v uint32) { _ = binary.Write(&out, binary.LittleEndian, v) }
	out.WriteString("RNO1")
	put(uint32(tiles))
	for i := 0; i < tiles; i++ {
		n := u32()
		if n == math.MaxUint32 { // rebuild: an empty tile is enough for the fake
			put(0)
			continue
		}
		put(n) // reuse: return the cached bytes unchanged
		out.Write(in[:n])
		in = in[n:]
	}
	graph, err := json.Marshal(map[string]any{
		"format": "roost.navmesh", "version": 1, "units": "m", "up": "Y", "agentTypeId": agent,
		"unityVersion": "fake", "agentRadius": cfg[8], "agentHeight": cfg[9],
		"areas": []map[string]any{{"id": 0, "cost": 1}}, "polygons": faces, "portals": []any{},
	})
	if err != nil {
		return err
	}
	put(uint32(len(graph)))
	out.Write(graph)
	_, err = w.Write(out.Bytes())
	return err
}

// 两块互不相连的三角形地面：floor 在原点附近，pad 在 (10..14, 0, 10..14)。
const editSource = `{"format":"roost.navsource","version":1,"agentTypeId":0,"boundsMin":{"x":-16,"y":-2,"z":-16},"boundsMax":{"x":16,"y":8,"z":16},"cellSize":0.25,"cellHeight":0.1,"tileSize":16,"agentRadius":0.5,"agentHeight":1.8,"agentClimb":0.4,"agentSlope":45,"objects":[
{"id":"floor","area":0,"vertices":[{"x":0,"y":0,"z":0},{"x":0,"y":0,"z":4},{"x":4,"y":0,"z":0}],"indices":[0,1,2]},
{"id":"pad","area":0,"vertices":[{"x":10,"y":0,"z":10},{"x":10,"y":0,"z":14},{"x":14,"y":0,"z":10}],"indices":[0,1,2]}]}`

func TestNavtoolEdit(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "map.navsource.json")
	moved := filepath.Join(dir, "pad.json")
	for name, data := range map[string]string{
		src:   editSource,
		moved: `{"id":"pad","area":0,"vertices":[{"x":-12,"y":0,"z":-12},{"x":-12,"y":0,"z":-8},{"x":-8,"y":0,"z":-12}],"indices":[0,1,2]}`,
	} {
		if err := os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	helper, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(fakeHelperEnv, "1")

	type check struct {
		Revision uint64 `json:"revision"`
		Status   string `json:"status"`
	}
	type report struct {
		Object string          `json:"editedObject"`
		Before check           `json:"before"`
		After  check           `json:"after"`
		Pinned check           `json:"oldTickAfterPublish"`
		Full   json.RawMessage `json:"full"`
		Update json.RawMessage `json:"update"`
	}
	edit := func(t *testing.T, want int, args ...string) (report, map[string]json.RawMessage) {
		t.Helper()
		var out, diag bytes.Buffer
		args = append([]string{"edit", src, "-helper", helper}, args...)
		if have := run(args, &out, &diag); have != want {
			t.Fatalf("%q: exit %d != %d; stdout %s stderr %s", args[4:], have, want, out.String(), diag.String())
		}
		var r report
		var keys map[string]json.RawMessage
		if want != 1 {
			if err := json.Unmarshal(out.Bytes(), &r); err != nil {
				t.Fatalf("bad edit output: %v: %s", err, out.String())
			}
			_ = json.Unmarshal(out.Bytes(), &keys)
		}
		return r, keys
	}

	t.Run("complete", func(t *testing.T) {
		// Route stays inside the untouched floor: every query completes.
		r, keys := edit(t, 0, "-remove", "pad", "-from", "1,0,1", "-to", "1,0,2")
		if r.Object != "pad" || r.Before.Status != "complete" || r.After.Status != "complete" || r.Pinned.Status != "complete" ||
			r.Before.Revision != 1 || r.After.Revision != 2 {
			t.Fatalf("bad edit report: %+v", r)
		}
		for _, k := range []string{"full", "update"} {
			if len(keys[k]) == 0 || keys[k][0] != '{' {
				t.Fatalf("edit output lacks camelCase %q stats: %v", k, keys)
			}
		}
		for _, k := range []string{"Full", "Update"} {
			if _, ok := keys[k]; ok {
				t.Fatalf("edit output still has Go field name %q", k)
			}
		}
	})
	t.Run("after_not_complete", func(t *testing.T) {
		// The route is on the removed pad: the new map has no projection, so the command promises exit 3.
		r, _ := edit(t, 3, "-remove", "pad", "-from", "11,0,11", "-to", "11,0,12")
		if r.Before.Status != "complete" || r.After.Status != "outside_mesh" || r.Pinned.Status != "complete" {
			t.Fatalf("bad report after removal: %+v", r)
		}
	})
	t.Run("before_not_complete", func(t *testing.T) {
		// -put moves the pad onto the query: the old map had no projection there.
		r, _ := edit(t, 3, "-put", moved, "-from", "-11,0,-11", "-to", "-11,0,-10")
		if r.Object != "pad" || r.Before.Status != "outside_mesh" || r.After.Status != "complete" {
			t.Fatalf("bad report after put: %+v", r)
		}
	})
	// Option, input and helper-path errors exit 1 with nothing on stdout.
	var out, diag bytes.Buffer
	for _, args := range [][]string{
		{"edit"},
		{"edit", src, "-remove", "pad", "-from", "1,0,1", "-to", "1,0,2"},                                   // no helper
		{"edit", src, "-helper", helper, "-from", "1,0,1", "-to", "1,0,2"},                                  // neither -remove nor -put
		{"edit", src, "-helper", helper, "-remove", "pad", "-put", moved, "-from", "1,0,1", "-to", "1,0,2"}, // both
		{"edit", src, "-helper", helper, "-remove", "pad", "-from", "1,0", "-to", "1,0,2"},                  // bad point
		{"edit", src, "-helper", helper, "-remove", "pad", "-from", "1,0,1", "-to", "1,0,2", "-vertical", "-1"},
		{"edit", src, "-helper", helper, "-remove", "absent", "-from", "1,0,1", "-to", "1,0,2"},                // unknown object
		{"edit", src, "-helper", "relative/roost-navbake", "-remove", "pad", "-from", "1,0,1", "-to", "1,0,2"}, // helper must be absolute
		{"edit", filepath.Join(dir, "absent.json"), "-helper", helper, "-remove", "pad", "-from", "1,0,1", "-to", "1,0,2"},
	} {
		out.Reset()
		diag.Reset()
		if have := run(args, &out, &diag); have != 1 || out.Len() != 0 {
			t.Fatalf("%q: exit %d, stdout %q", args, have, out.String())
		}
	}
}
