package mmofight

import (
	"crypto/rand"
	"encoding/json"
	"maps"
	"math"
	"runtime"
	"slices"
	"testing"
	"time"
)

const rounds = 48
const period = 50 * time.Millisecond

// 独立验收预言：不调用战斗/可见性实现来生成断言。边界 x=5 的敌人命中，x=9 的敌人不命中。
var playerView = []int{1, 2, 3, 4, 5}

func allowed(id int) []int {
	switch id {
	case 6:
		return []int{6}
	case 7:
		return []int{3}
	default:
		return playerView
	}
}
func victims(caster int) []int {
	switch caster {
	case 1, 2:
		return []int{3, 4}
	case 3, 4:
		return []int{1, 2}
	default:
		return nil
	}
}
func checkState(t *testing.T, seat int, got, authority map[int]int64) {
	t.Helper()
	want := map[int]int64{}
	for _, id := range allowed(seat) {
		want[id] = authority[id]
	}
	if !maps.Equal(got, want) {
		t.Fatalf("seat %d state=%v, want %v", seat, got, want)
	}
}
func ids(units []unitHP) []int {
	out := make([]int, 0, len(units))
	for _, u := range units {
		out = append(out, u.ID)
	}
	return out
}

type sent struct {
	caster int
	start  time.Time
}

// 独立于序列去重的匿名 nonce：推送不携带对方的席号、全体命中名单、房间版本或权限外的施法者身份。
func issue(t *testing.T, c *client, seq int, status string) string {
	t.Helper()
	nonce := rand.Text()
	if _, err := c.write(request{Op: "wave", Seq: seq, Nonce: nonce}); err != nil {
		t.Fatal(err)
	}
	c.ack(t, nonce, status)
	return nonce
}

type quantiles struct {
	N   int     `json:"n"`
	P50 float64 `json:"p50_us,omitempty"`
	P95 float64 `json:"p95_us,omitempty"`
	P99 float64 `json:"p99_us,omitempty"`
	Max float64 `json:"max_us,omitempty"`
}

func distribution(v []time.Duration) quantiles {
	if len(v) == 0 {
		return quantiles{}
	}
	slices.Sort(v)
	q := func(p float64) float64 {
		return float64(v[int(math.Ceil(float64(len(v))*p))-1]) / float64(time.Microsecond)
	}
	return quantiles{len(v), q(.50), q(.95), q(.99), q(1)}
}

type steadySeat struct {
	Seat     int       `json:"seat"`
	Bytes    int       `json:"app_down_bytes"`
	Bps      float64   `json:"avg_app_down_Bps"`
	Peak     int       `json:"peak_sliding_1s_app_down_Bps"`
	MaxFrame int       `json:"max_app_frame_bytes"`
	Acks     int       `json:"ack_frames"`
	Latency  quantiles `json:"input_to_delta_applied"`
}
type resumeSeat struct {
	Seat    int       `json:"seat"`
	Units   []int     `json:"visible_units"`
	Sizes   []int     `json:"full_bytes_each"`
	Latency quantiles `json:"dial_to_full_applied"`
}
type coverage struct {
	Caster     int   `json:"caster"`
	Hits       []int `json:"damaged_units"`
	Recipients []int `json:"delta_applied_by"`
	Observed   []int `json:"spectator_received_units"`
}

func TestMMOFightLoopback(t *testing.T) {
	type resolution struct {
		ticket string
		caster int
		hits   []int
	}
	// 有界审计出口，只用于验证；客户端/输入调度不从这里取状态或计时。
	facts := make(chan resolution, 4*rounds+8)
	r, keys, err := startRoom(func(ticket string, caster int, hits []unitHP) { facts <- resolution{ticket, caster, ids(hits)} })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.close)
	addr := r.listener.Addr().String()
	clients := map[int]*client{}
	truth := map[int]int64{}
	for _, s := range seats {
		if s.id != observerSeat {
			truth[s.id] = initialHP
		}
	}
	for _, s := range seats {
		cl, n, _ := connect(t, addr, keys[s.id])
		clients[s.id] = cl
		checkState(t, s.id, n.state, truth)
	}
	// 预检：一次有效红方 AOE、相同输入重发、远方角色有效但打空、观战者无权施法。均不计入稳态。
	nonce := rand.Text()
	in := request{Op: "wave", Seq: 1, Nonce: nonce}
	for _, status := range []string{"ok", "repeat"} {
		if _, err := clients[1].write(in); err != nil {
			t.Fatal(err)
		}
		clients[1].ack(t, nonce, status)
	}
	truth[3]--
	truth[4]--
	farCast := issue(t, clients[6], 1, "ok")
	issue(t, clients[observerSeat], 1, "not_player")
	for _, s := range seats {
		n := clients[s.id].fence(t)
		checkState(t, s.id, n.state, truth)
		deltas := 0
		for _, rec := range n.trace {
			if rec.msg.Kind == "delta" {
				deltas++
				if rec.msg.Nonce != nonce {
					t.Fatalf("unexpected preflight delta: %+v", rec.msg)
				}
			}
		}
		want := 1
		if s.id == 6 {
			want = 0
		}
		if deltas != want {
			t.Fatalf("seat %d got %d preflight deltas, want %d", s.id, deltas, want)
		}
	}

	// 四个 TCP 输入端每一波并发发送。回执只用来排定下波；每席独立后台 goroutine 持续收包、验 HP 并应用。
	seq := map[int]int{1: 1}
	inputs := map[string]sent{}
	var begin time.Time
	next := time.Now()
	for range rounds {
		if wait := time.Until(next); wait > 0 {
			time.Sleep(wait)
		}
		next = next.Add(period)
		type result struct {
			key string
			s   sent
			err error
		}
		ch := make(chan result, 4)
		for _, id := range []int{1, 2, 3, 4} {
			seq[id]++
			n := seq[id]
			nonce := rand.Text()
			go func() {
				start, err := clients[id].write(request{Op: "wave", Seq: n, Nonce: nonce})
				ch <- result{nonce, sent{id, start}, err}
			}()
		}
		for range 4 {
			j := <-ch
			if j.err != nil {
				t.Fatal(j.err)
			}
			clients[j.s.caster].ack(t, j.key, "ok")
			inputs[j.key] = j.s
			if begin.IsZero() || begin.After(j.s.start) {
				begin = j.s.start
			}
			for _, target := range victims(j.s.caster) {
				truth[target]--
			}
		}
	}

	traces := map[int][]sample{}
	var end time.Time
	for _, s := range seats {
		n := clients[s.id].fence(t)
		checkState(t, s.id, n.state, truth)
		traces[s.id] = n.trace
		for _, m := range n.trace {
			if m.readAt.After(end) {
				end = m.readAt
			}
		}
	}
	// 权威命中（扣血前后差集）和客户端接收（TCP 解码并应用）是独立证据。
	actualHits := map[string][]int{}
	if count := len(facts); count != len(inputs)+2 {
		t.Fatalf("authority resolved %d casts, want %d incl preflight", count, len(inputs)+2)
	}
	for len(facts) > 0 {
		f := <-facts
		caster := inputs[f.ticket].caster
		switch f.ticket {
		case nonce:
			caster = 1
		case farCast:
			caster = 6
		}
		if _, dup := actualHits[f.ticket]; dup || caster == 0 || f.caster != caster || !slices.Equal(f.hits, victims(caster)) {
			t.Fatalf("unexpected authority resolution %+v", f)
		}
		actualHits[f.ticket] = f.hits
	}
	// 在场席（含未命中但应收包的 5）、远席 6、蓝方限权旁观 7 都以真正读到的包做断言。
	var steady []steadySeat
	deltaBy := map[string][]int{}
	observed := map[string][]int{}
	var pooled []time.Duration
	for _, s := range seats {
		id := s.id
		stat := steadySeat{Seat: id}
		seen := map[string]bool{}
		var delays []time.Duration
		rolling, first := 0, 0
		for i, m := range traces[id] {
			ticket := m.msg.Nonce
			inp, ok := inputs[ticket]
			if !ok {
				t.Fatalf("unknown ticket at %d: %s", id, ticket)
			}
			stat.Bytes += m.bytes
			stat.MaxFrame = max(stat.MaxFrame, m.bytes)
			rolling += m.bytes
			for m.readAt.Sub(traces[id][first].readAt) >= time.Second {
				rolling -= traces[id][first].bytes
				first++
			}
			stat.Peak = max(stat.Peak, rolling)
			switch m.msg.Kind {
			case "ack":
				if inp.caster != id || m.msg.Status != "ok" {
					t.Fatalf("misdirected ack at %d", id)
				}
				stat.Acks++
			case "delta":
				if seen[ticket] {
					t.Fatalf("repeated delta at %d: %s", id, ticket)
				}
				seen[ticket] = true
				targets := ids(m.msg.Units)
				var want []int
				for _, hit := range victims(inp.caster) {
					if slices.Contains(allowed(id), hit) {
						want = append(want, hit)
					}
				}
				if len(want) == 0 || !slices.Equal(targets, want) {
					t.Fatalf("seat %d input %s (%d) got targets %v want %v", id, ticket, inp.caster, targets, want)
				}
				latency := m.applied.Sub(inp.start)
				if latency < 0 {
					t.Fatalf("negative apply latency on seat %d event %d", id, i)
				}
				delays = append(delays, latency)
				deltaBy[ticket] = append(deltaBy[ticket], id)
				if id == observerSeat {
					observed[ticket] = targets
				}
			default:
				t.Fatalf("unexpected measured frame %s", m.msg.Kind)
			}
		}
		for ticket, inp := range inputs {
			want := false
			for _, v := range victims(inp.caster) {
				want = want || slices.Contains(allowed(id), v)
			}
			if seen[ticket] != want {
				t.Fatalf("seat %d missing/unwanted delivery for %s", id, ticket)
			}
		}
		wantAcks := 0
		if id >= 1 && id <= 4 {
			wantAcks = rounds
		}
		if stat.Acks != wantAcks {
			t.Fatalf("seat %d got %d acks want %d", id, stat.Acks, wantAcks)
		}
		pooled = append(pooled, delays...)
		stat.Latency = distribution(delays)
		stat.Bps = float64(stat.Bytes) / end.Sub(begin).Seconds()
		steady = append(steady, stat)
	}
	var byCaster []coverage
	for caster := 1; caster <= 4; caster++ {
		for ticket, e := range inputs {
			if e.caster == caster {
				byCaster = append(byCaster, coverage{caster, actualHits[ticket], deltaBy[ticket], append([]int{}, observed[ticket]...)})
				break
			}
		}
	}

	// 真断开旁观者，在断线期间发生一次红方 AOE。恢复后的第一个完整快照必须包含新 HP、没有圈外/非蓝方实体。
	clients[observerSeat].c.Close()
	seq[1]++
	issue(t, clients[1], seq[1], "ok")
	truth[3]--
	truth[4]--
	var resume []resumeSeat
	for _, s := range seats {
		id := s.id
		row := resumeSeat{Seat: id}
		var times []time.Duration
		for range 3 {
			clients[id].c.Close()
			cl, n, d := connect(t, addr, keys[id])
			clients[id] = cl
			checkState(t, id, n.state, truth)
			row.Units = ids(n.msg.Units)
			row.Sizes = append(row.Sizes, n.bytes)
			times = append(times, d)
		}
		row.Latency = distribution(times)
		resume = append(resume, row)
	}
	// 同一施法席断线换了 TCP 后，重放最后序号不能再次扣血。
	issue(t, clients[1], seq[1], "repeat")
	for _, s := range seats {
		n := clients[s.id].fence(t)
		checkState(t, s.id, n.state, truth)
		for _, m := range n.trace {
			if m.msg.Kind == "delta" {
				t.Fatal("reconnect retry emitted delta")
			}
		}
	}

	report := map[string]any{
		"schema": "mmofight-loopback-v1", "host": map[string]any{"os": runtime.GOOS, "arch": runtime.GOARCH, "go": runtime.Version(), "gomaxprocs": runtime.GOMAXPROCS(0)},
		"transport":     "same-process TCP4 loopback; JSON lines; one connection per seat; no Gate/Robot/Nest/persistence",
		"core":          []string{"gameplay/skill.Parse+Compile+Runtime.Activate+MemoryHost (circle + faction tag + true damage)", "infra/base/spatial.BlockIndex.QueryRect + WithinDistance (AOI); application spectator ACL"},
		"workload":      map[string]any{"connected_players": []int{1, 2, 3, 4, 5, 6}, "red": []int{1, 2, 6}, "blue": []int{3, 4, 5}, "spectator": 7, "active_inputs_from": []int{1, 2, 3, 4}, "rounds": rounds, "period_ms": period.Milliseconds(), "accepted_casts": len(inputs), "elapsed_s": end.Sub(begin).Seconds(), "authority": "one serialized room, one simulation tick per input, fixed positions"},
		"measurement":   "Combat JSON frames read on each client incl LF + caster acknowledgements; average over common first write to last frame read; peak max bytes in a sliding 1 s. Delta latencies: input Write start to visible HP applied, nearest-rank. Join, fences, preflight, reconnect and TCP/IP headers excluded.",
		"cast_coverage": byCaster, "all_input_to_delta_applied": distribution(pooled), "steady_by_seat": steady,
		"preflight": "Same input resent: one authority resolution. Seat 6 cast out of range: no damage. Spectator cast rejected. After recovery, stale input sequence still rejected.", "reconnect": "3 fresh TCP dials/seat; full frame only; bytes incl LF; latency dial start to permitted snapshot applied; not merged into steady traffic", "reconnect_by_seat": resume,
	}
	b, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("MMOFIGHT_JSON=%s", b)
}
