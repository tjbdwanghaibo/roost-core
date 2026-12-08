package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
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

// 席位 ID 是角色 ID，宿主按 int64 收、按 int64 发；查看器的回执、帧成员和校验要用同样宽的类型，
// 否则超过 32 位的合法 ID 在查看器里读不出来。宿主一半实跑；查看器在 Unity 里编译，这里核对它的线上类型声明。
func TestSeatIDsWiderThan32BitsReachTheViewerIntact(t *testing.T) {
	raw, err := os.ReadFile("../testdata/dragon/encounter.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{math.MaxInt32, math.MaxInt32 + 1, math.MaxInt64} {
		var input encounter.Scene
		if err := json.Unmarshal(raw, &input); err != nil {
			t.Fatal(err)
		}
		input.Players[0].ID, input.Protected = id, id
		body, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		scene, err := encounter.LoadScene(bytes.NewReader(body))
		if err != nil {
			t.Fatalf("scene with seat id %d: %v", id, err)
		}
		// join 和 frame 只读已建好的席位，不需要物理世界。
		a := &arena{world: &encounter.World{}, bossHP: initialHP}
		for i, p := range scene.Players {
			a.slots[i] = slot{playerDTO: playerDTO{p.ID, initialHP, *p.Center}, radius: p.Radius}
		}
		ticket, status := a.join()
		if status != 200 || ticket.ID != id {
			t.Fatalf("join answered status %d id %d, want id %d", status, ticket.ID, id)
		}
		frame, status := a.frame(ticket.Token)
		if status != 200 || len(frame.Players) != 1 || frame.Players[0].ID != id {
			t.Fatalf("frame for seat id %d: status %d players %+v", id, status, frame.Players)
		}
		sent, err := json.Marshal(frame.Players[0])
		if err != nil || !strings.Contains(string(sent), fmt.Sprintf(`"id":%d,`, id)) {
			t.Fatalf("seat id %d is not sent as an exact JSON integer: %s %v", id, sent, err)
		}
	}
	wire, err := os.ReadFile("../../../client/dungeon-viewer/DungeonWire.cs")
	if err != nil {
		t.Fatal(err)
	}
	for _, need := range []struct{ what, pattern string }{
		{"Ticket.id", `class Ticket \{[^}]*\bpublic long id\b`},
		{"Member.id", `class Member \{[^}]*\bpublic long id\b`},
		{"the seat id Wire.Validate compares members with", `Validate\(Snapshot f,\s*Info i,\s*long id\)`},
		{"the member set in Wire.Validate", `var members\s*=\s*new HashSet<long>\(\)`},
	} {
		if !regexp.MustCompile(need.pattern).Match(wire) {
			t.Errorf("client/dungeon-viewer/DungeonWire.cs: %s must be a C# long, the host sends an int64", need.what)
		}
	}
}
