//go:build jolt && cgo

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// 发行夹具用真实作者动作验收。标定球等机械替身不能通过这项测试。
// 整包重新烘焙由 verify-dragon.sh 负责；这里不把 Blender 放进服务器测试运行时。
func TestShippedDragonTailAgainstPillar(t *testing.T) {
	dir := filepath.Join("..", "testdata", "dragon")
	src, err := os.ReadFile(filepath.Join(dir, "Dragon@TailSweep.fbx"))
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := command([]string{"-clip", filepath.Join(dir, "TailSweep.battle.json"), "-scene", filepath.Join(dir, "encounter.json")}, &stdout, &stderr); code != 0 {
		t.Fatalf("native double scene failed: %s\n%s", stdout.String(), stderr.String())
	}
	var proof struct {
		Pass  bool `json:"pass"`
		Input struct {
			Source string `json:"sourceSHA256"`
		} `json:"input"`
		Open, Pillar struct {
			Players []struct {
				ID   int64 `json:"id"`
				Hits int   `json:"hitCount"`
			} `json:"players"`
		}
	}
	if err = json.Unmarshal(stdout.Bytes(), &proof); err != nil {
		t.Fatal(err)
	}
	if !proof.Pass || proof.Input.Source != fmt.Sprintf("%x", sha256.Sum256(src)) {
		t.Fatal("not the shipped source motion")
	}
	for i, v := range []struct {
		ID           int64
		Open, Pillar int
	}{{1, 1, 0}, {2, 1, 1}, {3, 1, 1}, {4, 0, 0}, {5, 0, 0}} {
		if len(proof.Open.Players) != 5 || len(proof.Pillar.Players) != 5 {
			t.Fatal("need five probes in each encounter")
		}
		a, b := proof.Open.Players[i], proof.Pillar.Players[i]
		if a.ID != v.ID || b.ID != v.ID || a.Hits != v.Open || b.Hits != v.Pillar {
			t.Errorf("probe %d: %+v %+v", v.ID, a, b)
		}
	}
}
