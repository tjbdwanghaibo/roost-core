package mobads

import (
	"encoding/json"
	"fmt"
	"math"
	"net"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/frame"
	"github.com/tjbdwanghaibo/roost-core/infra/base/spatial"
)

const samples = 500

type quantiles struct {
	N   int     `json:"samples"`
	P95 float64 `json:"p95_ms"`
	P99 float64 `json:"p99_ms"`
}

func quant(data []time.Duration) quantiles {
	v := slices.Clone(data)
	slices.Sort(v)
	q := func(p float64) float64 { return float64(v[int(math.Ceil(p*float64(len(v))))-1]) / 1e6 }
	return quantiles{len(v), q(.95), q(.99)}
}

type seatResult struct {
	Seat         int       `json:"seat"`
	Initial      traffic   `json:"initial_full"`
	Delta        traffic   `json:"live_delta"`
	Duration     float64   `json:"live_window_s"`
	Rate         float64   `json:"live_bytes_per_s"`
	Feedback     quantiles `json:"input_to_client_applied"`
	Hits         int       `json:"hit_samples"`
	Moves        int       `json:"move_samples"`
	Rejoin       traffic   `json:"reconnect_full"`
	After        traffic   `json:"reconnect_following_delta"`
	ReplayedOnce bool      `json:"replayed_cast_no_second_effect"`
}
type sceneResult struct {
	Name  string       `json:"scene"`
	Seats []seatResult `json:"seats"`
	Tick  quantiles    `json:"owner_tick_including_writes"`
}

func parallel10(t *testing.T, fn func(int) error) {
	t.Helper()
	var wg sync.WaitGroup
	var errs [seats]error
	for i := range seats {
		wg.Add(1)
		go func() { defer wg.Done(); errs[i] = fn(i + 1) }()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("seat %d: %v", i+1, err)
		}
	}
}

func scenario(t *testing.T, fight bool) sceneResult {
	t.Helper()
	s, err := listen(fight)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	}()
	result := sceneResult{Name: "three_lane", Seats: make([]seatResult, seats)}
	if fight {
		result.Name = "ten_hero_fight"
	}
	var cs [seats + 1]*client
	var endpoints []string
	connect := func(seat int, reconnect bool) error {
		c, err := dial(s, seat)
		if err != nil {
			return err
		}
		rec, err := c.receive()
		if err != nil {
			c.Close()
			return err
		}
		if err = audit(c, rec, fight); err != nil {
			c.Close()
			return err
		}
		wantEpoch := uint32(1)
		if reconnect {
			wantEpoch = 2
		}
		if rec.Kind != frame.Full || rec.Epoch != wantEpoch {
			c.Close()
			return fmt.Errorf("expected scoped full, epoch %d", wantEpoch)
		}
		row := &result.Seats[seat-1]
		if !reconnect {
			row.Seat = seat
			row.Initial.add(rec.size)
		} else {
			row.Rejoin.add(rec.size)
			old := cs[seat]
			last, mana := c.own()
			lastOld, manaOld := old.own()
			primary := int(order(fight, seat, samples).target)
			if last != samples || last != lastOld || mana != manaOld || c.hp(primary) != old.hp(primary) {
				c.Close()
				return fmt.Errorf("rejoin lost authoritative continuation")
			}
			old.Close()
		}
		cs[seat] = c
		return nil
	}
	defer func() {
		for _, c := range cs {
			if c != nil {
				c.Close()
			}
		}
	}()
	for i := 1; i <= seats; i++ {
		if err := connect(i, false); err != nil {
			t.Fatal(err)
		}
		a := cs[i].LocalAddr().String()
		if slices.Contains(endpoints, a) {
			t.Fatal("reused endpoint", a)
		}
		endpoints = append(endpoints, a)
	}
	s.start <- struct{}{}
	parallel10(t, func(seat int) error {
		c := cs[seat]
		row := &result.Seats[seat-1]
		var times []time.Duration
		start := time.Now()
		for seq := uint32(1); seq <= samples; seq++ {
			cmd := order(fight, seat, seq)
			lag, err := c.roundTrip(cmd, fight, &row.Delta)
			if err != nil {
				return err
			}
			times = append(times, lag)
			if cmd.op == strike {
				row.Hits++
			} else {
				row.Moves++
			}
		}
		row.Duration = time.Since(start).Seconds()
		row.Rate = float64(row.Delta.Bytes) / row.Duration
		row.Feedback = quant(times)
		return nil
	})
	ch := make(chan []time.Duration, 1)
	s.durations <- ch
	result.Tick = quant(<-ch)
	// 断开全部十条连接，复用同一房间中的原席/幂等账本，重新拨号而非本地 Receiver.Reset。
	for i := 1; i <= seats; i++ {
		cs[i].Close()
	}
	parallel10(t, func(seat int) error { return connect(seat, true) })
	parallel10(t, func(seat int) error {
		c := cs[seat]
		row := &result.Seats[seat-1]
		prev := order(fight, seat, samples)
		if _, err := c.Write(prev.bytes()); err != nil {
			return err
		}
		next := prev
		next.seq++
		if _, err := c.roundTrip(next, fight, &row.After); err != nil {
			return err
		}
		row.ReplayedOnce = true
		return nil
	})
	return result
}
func machine(cmd string, args ...string) string {
	out, err := exec.Command(cmd, args...).Output()
	if err != nil {
		return "unavailable"
	}
	return strings.TrimSpace(string(out))
}
func TestTenSeatsLoopback(t *testing.T) {
	var runs []sceneResult
	when := time.Now().UTC()
	for _, fight := range []bool{false, true} {
		runs = append(runs, scenario(t, fight))
	}
	cpu := runtime.GOARCH
	osVersion := runtime.GOOS
	if runtime.GOOS == "darwin" {
		cpu = machine("sysctl", "-n", "machdep.cpu.brand_string")
		osVersion = machine("sw_vers", "-productVersion")
	}
	report := map[string]any{"schema": "moba-ds-loopback/1", "started_utc": when.Format(time.RFC3339Nano), "conditions": map[string]any{"go_version": runtime.Version(), "os": runtime.GOOS, "os_version": osVersion, "arch": runtime.GOARCH, "cpu": cpu, "logical_cpus": runtime.NumCPU(), "gomaxprocs": runtime.GOMAXPROCS(0), "checkout_head": machine("git", "rev-parse", "HEAD"), "network": "IPv4 TCP loopback; 10 independent connections; TCP_NODELAY; Go server + clients in one process", "rooms": 1, "teams": 2, "heroes_per_team": 5, "practice_creatures": 10, "tick_hz": int(time.Second / period), "inputs_per_seat_per_scene": samples, "load": "closed loop: at most 1 fresh input outstanding per seat; each success requires an observed movement or hit + mana change", "wire": "RF v2, private example components, uint32 big-endian TCP length; one Write per server frame; excludes IP/TCP/link bytes", "live_window": "per-seat elapsed wall time from first loop iteration through final observed state check; counts all delta frames consumed in this interval", "quantiles": "nearest rank; input clock immediately before client Write to completed Receiver.Receive applying matching state", "tick_scope": "owner wall time: apply pending intents, project, encode, write 10 peers; excludes wait for ticker", "limits": "synthetic short fixed formations, one process and room; no Gate Dual, weak network, production auth, skill content, crowds, long match or capacity conclusion"}, "scenes": runs}
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("MOBA_DS_RESULT=%s", b)
}

// 专门构造「施法者可见、目标不可见」：红方仍收到施法者的公开状态，但不能借命中事件推出目标 ID。
// 再撤掉其最后的视野来源，下一增量只含旧 id 的 remove；之后的重连全量没有它。
func TestFogEventAndRevocation(t *testing.T) {
	r, err := newRoom(false)
	if err != nil {
		t.Fatal(err)
	}
	if err = r.move(6, spatial.Point{X: 122, Y: 100}); err != nil {
		t.Fatal(err)
	}
	if !r.aoi.Move(16, r.bodies[16].at, spatial.Point{X: 133, Y: 100}) {
		t.Fatal("move test minion")
	}
	r.bodies[16].at = spatial.Point{X: 133, Y: 100}
	s := stream{epoch: 1}
	decode := func() frame.Frame {
		raw, err := s.encode(r, 1, r.sight(0))
		if err != nil {
			t.Fatal(err)
		}
		f, err := frame.Decode(raw, frame.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	full := decode()
	seen := false
	for _, o := range full.Objects {
		if o.Ref.ID == 6 {
			seen = true
		}
		if o.Ref.ID == 16 {
			t.Fatal("initial baseline exposed hidden target")
		}
	}
	if !seen {
		t.Fatal("caster must be visible")
	}
	r.tick++
	if err = r.apply(6, intent{seq: 1, op: strike, target: 16}); err != nil || r.bodies[16].life.Health != health-10 {
		t.Fatal("expected real hit", err)
	}
	for _, o := range decode().Objects {
		if o.Ref.ID == 16 {
			t.Fatal("hidden target update")
		}
		for _, c := range o.Components {
			if c.TypeID == hit {
				t.Fatal("hidden hit on observer wire")
			}
		}
	}
	r.tick++
	if err = r.move(6, spatial.Point{X: 150, Y: 100}); err != nil {
		t.Fatal(err)
	}
	removed := false
	for _, o := range decode().Objects {
		if o.Ref.ID == 6 {
			if o.Operation != frame.ObjectRemove || len(o.Components) != 0 {
				t.Fatal("leaked removed caster")
			}
			removed = true
		}
	}
	if !removed {
		t.Fatal("no revoke")
	}
	s = stream{epoch: 2}
	for _, o := range decode().Objects {
		if o.Ref.ID == 6 || o.Ref.ID == 16 {
			t.Fatal("reconnect leaked hidden fields")
		}
	}
	// 直接指向敌方隐藏 ID 不能消耗法力或造成伤害。
	if err = r.apply(1, intent{seq: 1, op: strike, target: 6}); err != nil || r.mana[1] != initialMana || r.bodies[6].life.Health != health {
		t.Fatal("invalid cast had effect", err)
	}
}
func TestUnknownTicketCannotJoin(t *testing.T) {
	s, err := listen(false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.close()
	c, err := net.DialTimeout("tcp4", s.addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	if _, err = c.Write(make([]byte, 16)); err != nil {
		t.Fatal(err)
	}
	if _, err = readPacket(c); err == nil {
		t.Fatal("unknown ticket received state")
	} else if e, ok := err.(net.Error); ok && e.Timeout() {
		t.Fatal("expected close, not timeout")
	}
}
