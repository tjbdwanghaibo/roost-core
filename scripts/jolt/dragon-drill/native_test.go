//go:build jolt && cgo

package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/infra/physics/jolt"
	"github.com/tjbdwanghaibo/roost-core/service/dungeon"
)

// 真 SDK + CLI 全路径负对照。静止测试包装置不能假装过关；trace 保留建场帧与完整末步。
func TestNativeStationaryControlMustFailCLI(t *testing.T) {
	dir := t.TempDir()
	clip, scenePath, trace := filepath.Join(dir, "stationary.json"), filepath.Join(dir, "fixture.json"), filepath.Join(dir, "trace.jsonl")
	raw := []byte(stationaryTestInput())
	if err := os.WriteFile(clip, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(scenePath, []byte(testScene), 0600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	args := []string{"-clip", clip, "-scene", scenePath, "-trace", trace, "-diagnostics"}
	if command(args, &out, &stderr) == 0 {
		t.Fatal("stationary control incorrectly passed")
	}
	var r report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	if r.Pass || r.Error != "" || r.Checks == nil || !r.Checks.Frames || !r.Checks.Independent || !r.Checks.Unique || !r.Checks.OpenHit || r.Checks.PillarMiss || r.Checks.Contact || r.Checks.Blocked || r.Witness != nil {
		t.Fatalf("unexpected report: %s", out.Bytes())
	}
	if r.Identity.Package != fmt.Sprintf("%x", sha256.Sum256(raw)) || r.Identity.Scene != fmt.Sprintf("%x", sha256.Sum256([]byte(testScene))) {
		t.Fatal("file digest mismatch")
	}
	for _, w := range []*worldResult{r.Open, r.Pillar} {
		if w.Steps != 3 || w.Frames != 4 || len(w.Players) != 5 || w.Players[0].Count != 1 || w.Players[1].Count != 1 || w.Players[2].Count != 0 || w.Players[2].Closest == nil {
			t.Fatalf("wrong per-player measurements: %+v", w)
		}
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	scan := bufio.NewScanner(bytes.NewReader(data))
	if !scan.Scan() {
		t.Fatal("no metadata")
	}
	var head struct{ Type string }
	if json.Unmarshal(scan.Bytes(), &head) != nil || head.Type != "metadata" {
		t.Fatal("bad trace header")
	}
	for n := 0; n < 4; n++ {
		if !scan.Scan() {
			t.Fatal("missing trace tick", n)
		}
		var f traceFrame
		if err := json.Unmarshal(scan.Bytes(), &f); err != nil {
			t.Fatal(err)
		}
		if f.Tick != n || len(f.Open.Centers) != 3 || len(f.Pillar.Centers) != 3 || f.Open.InContact != nil || n > 0 && len(f.Pillar.InContact) != 2 {
			t.Fatal(f)
		}
		if n == 3 && (f.T1 <= f.BakedEnd || f.BakedEnd != 0.045) {
			t.Fatal("partial step lost", f)
		}
	}
	if scan.Scan() || scan.Err() != nil {
		t.Fatal("unexpected trace tail")
	}
	out.Reset()
	if command(args, &out, &stderr) == 0 {
		t.Fatal("overwrote an existing trace")
	}
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Error == "" {
		t.Fatal("expected trace collision error")
	}
	again, err := os.ReadFile(trace)
	if err != nil || !bytes.Equal(data, again) {
		t.Fatal("existing trace changed")
	}
}

// 机械标定，不是龙动作：仅对末端施加恒力，同 tick 对照有柱/无柱场，检查 native InContact 和量距取证。
func TestNativeForceAndContactMeasurement(t *testing.T) {
	d := testSetup(t)
	d.Pillar = box{Center: &v3{2, 0, 0.5}, Half: &v3{0.3, 0.5, 0.1}}
	a, err := d.open("control", false)
	if err != nil {
		t.Fatal(err)
	}
	defer a.manager.Shutdown()
	b, err := d.open("contact", true)
	if err != nil {
		t.Fatal(err)
	}
	defer b.manager.Shutdown()
	h := dungeon.Hooks{Forces: func(_ dungeon.TickInfo, _ dungeon.Frame) ([]dungeon.Force, error) {
		return []dungeon.Force{{ID: 3, F: jolt.Vec3{0, 0, 12}}}, nil
	}}
	var best *blocking
	for n := 1; n <= 60; n++ {
		af, err := a.manager.Tick(a.ref, h)
		if err != nil {
			t.Fatal(err)
		}
		bf, err := b.manager.Tick(b.ref, h)
		if err != nil {
			t.Fatal(err)
		}
		x, err := sampleFrame(d, af, false)
		if err != nil {
			t.Fatal(err)
		}
		y, err := sampleFrame(d, bf, true)
		if err != nil {
			t.Fatal(err)
		}
		best = measure(d, n, x, y, best)
	}
	if best == nil || best.Saved < minBlockedMetres {
		t.Fatalf("no native contact + measured obstruction: %+v", best)
	}
	t.Logf("mechanical calibration ONLY: tick=%d part=%s separation=%.6fm clearanceGain=%.6fm", best.Tick, best.Part, best.Separation, best.Saved)
}
