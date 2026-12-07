//go:build jolt && cgo

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/service/dungeon"
)

type client struct {
	*http.Client
	base string
	cred joinDTO
	seq  int64
}

func newClient(t *testing.T, base string) *client {
	t.Helper()
	h := &http.Client{Transport: &http.Transport{}, Timeout: 3 * time.Second}
	t.Cleanup(h.CloseIdleConnections)
	return &client{Client: h, base: base}
}
func (c *client) req(t *testing.T, path string, body, out any, want int) {
	t.Helper()
	var res *http.Response
	var err error
	if body == nil {
		res, err = c.Get(c.base + path)
	} else {
		raw, e := json.Marshal(body)
		if e != nil {
			t.Fatal(e)
		}
		res, err = c.Post(c.base+path, "application/json", bytes.NewReader(raw))
	}
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != want {
		t.Fatalf("%s: HTTP %d want %d: %s", res.Request.URL.Path, res.StatusCode, want, b)
	}
	if out != nil {
		if err = json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	} else if body != nil && path != "/v1/join" {
		var r result
		if err = json.Unmarshal(b, &r); err != nil || r.OK != (want == 200) {
			t.Fatalf("bad response: %s", b)
		}
	}
}
func (c *client) join(t *testing.T) {
	t.Helper()
	c.req(t, "/v1/join", struct{}{}, &c.cred, 200)
	if len(c.cred.Token) != 64 || c.cred.ID <= 0 {
		t.Fatal("bad join response")
	}
}
func (c *client) frame(t *testing.T) frameDTO {
	t.Helper()
	var out frameDTO
	c.req(t, "/v1/frame?token="+c.cred.Token, nil, &out, 200)
	return out
}
func (c *client) input(t *testing.T, x, z float64, attack bool) {
	t.Helper()
	c.seq++
	c.req(t, "/v1/input", inputDTO{c.cred.Token, &c.seq, &x, &z, &attack}, nil, 200)
}
func (c *client) leave(t *testing.T) {
	t.Helper()
	c.req(t, "/v1/leave", tokenDTO{c.cred.Token}, nil, 200)
	c.req(t, "/v1/frame?token="+c.cred.Token, nil, nil, 401)
}
func start(t *testing.T, a *arena) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	ln, e := net.Listen("tcp4", "127.0.0.1:0")
	if e != nil {
		a.close()
		t.Fatal(e)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- serve(ctx, a, ln) }()
	return "http://" + ln.Addr().String(), stop, done
}
func stopHost(t *testing.T, cancel context.CancelFunc, done <-chan error) {
	t.Helper()
	cancel()
	select {
	case e := <-done:
		if e != nil {
			t.Error(e)
		}
	case <-time.After(4 * time.Second):
		t.Error("host did not shut down")
	}
}
func joinFive(t *testing.T, base string) []*client {
	t.Helper()
	var clients []*client
	ids := map[int64]bool{}
	tokens := map[string]bool{}
	for range 5 {
		c := newClient(t, base)
		c.join(t)
		if ids[c.cred.ID] || tokens[c.cred.Token] {
			t.Fatal("duplicate credentials")
		}
		ids[c.cred.ID] = true
		tokens[c.cred.Token] = true
		clients = append(clients, c)
	}
	newClient(t, base).req(t, "/v1/join", struct{}{}, nil, 409)
	var initial [5]frameDTO
	for i, c := range clients {
		initial[i] = c.frame(t)
		if len(initial[i].Players) != 5 {
			t.Fatal("clients do not share five slots")
		}
	}
	for i, c := range clients {
		start := initial[i]
		poll(t, c, start, 2*time.Second, func(f frameDTO) bool { return f.Tick > start.Tick })
	}
	return clients
}
func poll(t *testing.T, c *client, f frameDTO, d time.Duration, accept func(frameDTO) bool) frameDTO {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		next := c.frame(t)
		if next.Tick < f.Tick {
			t.Fatalf("tick regressed %d -> %d", f.Tick, next.Tick)
		}
		f = next
		if accept(f) {
			return f
		}
		time.Sleep(time.Millisecond * 4)
	}
	t.Fatalf("timed out, tick=%d clipTime=%f bossHP=%d", f.Tick, f.ClipTime, f.BossHP)
	return f
}
func TestFiveIndependentSessionsNative(t *testing.T) {
	clip, scene := fixture(t)
	a, e := newArena(clip, scene)
	if e != nil {
		t.Fatal(e)
	}
	first := a.world
	base, stop, done := start(t, a)
	defer stopHost(t, stop, done)
	cs := joinFive(t, base)
	c := cs[1]
	f := c.frame(t)
	initialTick := f.Tick
	c.input(t, 0, 1, true)
	zero := 0.0
	yes := true
	c.req(t, "/v1/input", inputDTO{c.cred.Token, &c.seq, &zero, &zero, &yes}, nil, 409)
	c.req(t, "/v1/input", map[string]any{"token": c.cred.Token, "sequence": 50, "attack": true, "x": 0, "z": 0, "bossHP": 0}, nil, 400)
	c.req(t, "/v1/input", map[string]any{"token": c.cred.Token, "sequence": 50, "attack": true, "x": 1, "z": 1}, nil, 400)
	f = poll(t, c, f, 2*time.Second, func(f frameDTO) bool {
		return f.Tick > initialTick && f.Players[0].HP == initialHP-tailDamage && f.Players[1].P[2] > .51 && f.BossHP == initialHP-skillDamage
	})
	hitTick := f.Tick
	c.input(t, 0, 0, true)
	f = poll(t, c, f, time.Second, func(f frameDTO) bool { return f.Tick > hitTick+4 })
	if f.BossHP != 90 || f.Players[0].HP != 88 {
		t.Fatalf("cooldown / tail activation not deduplicated: %+v", f)
	}
	oldID := cs[4].cred.ID
	cs[4].leave(t)
	if len(c.frame(t).Players) != 4 {
		t.Fatal("left session still playing")
	}
	cs[4].join(t)
	if cs[4].cred.ID != oldID {
		t.Fatal("wrong seat")
	}
	for _, x := range cs {
		x.leave(t)
	}
	if _, e := first.Manager.Snapshot(first.Ref); !errors.Is(e, dungeon.ErrClosed) {
		t.Fatalf("last leave did not release world: %v", e)
	}
	c.join(t)
	f = c.frame(t)
	if f.BossHP != 100 || f.Players[0].P != *scene.Players[0].Center {
		t.Fatal("next match did not restart")
	}
	a.mu.Lock()
	newRef := a.world.Ref
	a.mu.Unlock()
	if newRef == first.Ref {
		t.Fatal("stale generation reused")
	}
	c.leave(t)
	t.Logf("5 sessions; sixth refused; tick %d -> %d; one tail damage, non-tail weak-point damage, movement, leave/rejoin, native generation retired", initialTick, hitTick)
}
func TestNativeFailureStopsServing(t *testing.T) {
	c, s := fixture(t)
	a, e := newArena(c, s)
	if e != nil {
		t.Fatal(e)
	}
	w := a.world
	base, cancel, done := start(t, a)
	defer cancel()
	p := newClient(t, base)
	p.join(t)
	if err := w.Manager.Destroy(w.Ref); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-done:
		if !errors.Is(e, dungeon.ErrStale) {
			t.Fatal("native failure masked", e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("failed host left running")
	}
	if _, e := w.Manager.Snapshot(w.Ref); !errors.Is(e, dungeon.ErrClosed) {
		t.Fatal("manager leaked", e)
	}
}

// Default acceptance uses the real FBX package, and compares /info with the bytes of its source file.
// Override all three paths to repeat with the corresponding GLB extraction and the same calibration.
func TestDragonFixtureLiveHTTP(t *testing.T) {
	clip, scene, src := os.Getenv("DRAGON_CLIP"), os.Getenv("DRAGON_SCENE"), os.Getenv("DRAGON_SOURCE")
	if clip == "" && scene == "" && src == "" {
		const dir = "../testdata/dragon/"
		clip, scene, src = dir+"TailSweep.battle.json", dir+"encounter.json", dir+"Dragon@TailSweep.fbx"
	}
	source, err := os.ReadFile(src)
	if err != nil {
		t.Fatal("read independent source asset for checksum:", err)
	}
	hash := sha256.Sum256(source)
	pkg, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal("read exact battle package:", err)
	}
	packageHash := sha256.Sum256(pkg)
	a, e := load(clip, scene)
	if e != nil {
		t.Fatal(e)
	}
	w := a.world
	base, stop, done := start(t, a)
	defer stopHost(t, stop, done)
	cs := joinFive(t, base)
	c := cs[0]
	var info infoDTO
	c.req(t, "/v1/info", nil, &info, 200)
	if info.Source != hex.EncodeToString(hash[:]) || info.Package != hex.EncodeToString(packageHash[:]) || info.Hz != 120 || len(info.Parts) != len(a.clip.Parts()) || info.Duration != a.clip.Duration() {
		t.Fatal("bad info", info)
	}
	f := c.frame(t)
	first := f.Tick
	contact := false
	maxDelta := 0.0
	sampled := make([]battleasset.Pose, len(info.Parts))
	tailIdx := -1
	for i, p := range info.Parts {
		if p.ID == "tailTip" {
			tailIdx = i
		}
	}
	if tailIdx < 0 {
		t.Fatal("expected calibrated tailTip")
	}
	f = poll(t, c, f, 6*time.Second, func(f frameDTO) bool {
		contact = contact || f.Contact
		if len(f.Parts) != len(sampled) {
			t.Fatal("missing part poses")
		}
		if e := a.clip.Sample(f.ClipTime, sampled); e != nil {
			t.Fatal(e)
		}
		actual, baked := f.Parts[tailIdx].P, sampled[tailIdx].P
		maxDelta = math.Max(maxDelta, math.Hypot(actual[0]-baked[0], math.Hypot(actual[1]-baked[1], actual[2]-baked[2])))
		return f.ClipTime >= 1.30
	})
	if !contact || maxDelta < .01 || f.Tick <= first || len(f.Players) != 5 {
		t.Fatalf("no native contact/deflection or no progress: contact=%t delta=%.6f tick=%d", contact, maxDelta, f.Tick)
	}
	want := []int{100, 88, 88, 100, 100}
	for i, p := range f.Players {
		if p.ID != int64(i+1) || p.HP != want[i] {
			t.Fatalf("unexpected first sweep results: %+v", f.Players)
		}
	}
	t.Logf("%s %s %.6fs; tick %d..%d; first sweep HP %v; actual pillar contact observed, max sampled tip-to-target distance %.3fm", info.Clip, info.Source, info.Duration, first, f.Tick, want, maxDelta)
	// Number 5 is beside the chest, move it closer through normal input. All attacks below are intent only.
	cs[4].input(t, -1, 0, false)
	initialX := f.Players[4].P[0]
	f = poll(t, c, f, 2*time.Second, func(f frameDTO) bool { return f.Players[4].P[0] < initialX-.08 })
	cs[4].input(t, 0, 0, false)
	decreased := false
	deadline := time.Now().Add(8 * time.Second)
	for f.BossHP > 0 && time.Now().Before(deadline) {
		for _, x := range cs {
			x.input(t, 0, 0, true)
		}
		prev := f
		time.Sleep(60 * time.Millisecond)
		f = c.frame(t)
		if f.Tick < prev.Tick || f.BossHP > prev.BossHP {
			t.Fatal("invalid progression")
		}
		decreased = decreased || f.BossHP < prev.BossHP
	}
	if !decreased || f.BossHP != 0 {
		t.Fatal("boss not defeated", f.BossHP)
	}
	for _, x := range cs {
		end := x.frame(t)
		if end.Tick != f.Tick || end.BossHP != 0 {
			t.Fatal("end not shared")
		}
	}
	for _, x := range cs {
		x.leave(t)
	}
	if _, e := w.Manager.Snapshot(w.Ref); !errors.Is(e, dungeon.ErrClosed) {
		t.Fatal("world still live", e)
	}
	t.Logf("victory visible to all five at tick %d; movement %.3f m; all left and generation closed", f.Tick, initialX-f.Players[4].P[0])
}

func TestWipeAndSessionExpiry(t *testing.T) {
	c, s := fixture(t)
	a, e := newArena(c, s)
	if e != nil {
		t.Fatal(e)
	}
	defer a.close()
	j, status := a.join()
	if status != 200 {
		t.Fatal(status)
	}
	now := time.Now()
	for i := 0; i < 1100 && !a.ended(); i++ {
		if e := a.tick(now); e != nil {
			t.Fatal(e)
		}
	}
	f, status := a.frame(j.Token)
	if status != 200 || len(f.Players) != 1 || f.Players[0].HP != 0 || f.BossHP != 100 {
		t.Fatal("stationary target never wiped", f.Players, f.BossHP)
	}
	a.tick(now)
	if a.sample.Tick != f.Tick {
		t.Fatal("advanced after wipe")
	}
	if _, status := a.join(); status != 409 {
		t.Fatal("joined after wipe")
	}
	if e := a.tick(now.Add(sessionLifetime + time.Second)); e != nil || a.world != nil {
		t.Fatal("stale session not retired", e)
	}
}
