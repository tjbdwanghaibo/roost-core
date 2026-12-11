// Package fpsarenacheck measures the *decoded* state of real loopback TCP clients.
// Hooks only generate the same gameplay inputs for all arms and keep an independent oracle.
package fpsarenacheck

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"sort"
	"sync/atomic"
	"time"

	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	rep "github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
	"github.com/tjbdwanghaibo/roost-core/infra/base/worker"
	room "github.com/tjbdwanghaibo/roost-core/service/fpsroom"
)

const grace = 50 * time.Millisecond // loopback test freshness deadline; not a WAN promise

type Quantiles struct{ P50, P95, P99, Max float64 }

func dist(x []float64) Quantiles {
	if len(x) == 0 {
		return Quantiles{}
	}
	sort.Float64s(x)
	get := func(p float64) float64 { return x[int(math.Ceil(p*float64(len(x))))-1] }
	return Quantiles{get(.5), get(.95), get(.99), get(1)}
}

type Report struct {
	SeatOneLimitKiBps, SeatOneTimelySamples, OtherSeatsMinTimely   int
	Layout                                                         string
	Mode                                                           rep.Mode
	Players, Seconds, WarmupTicks                                  int
	WorldSHA256                                                    string
	SimHz                                                          float64
	SimStepIntervalMs                                              Quantiles
	SamplesPerSeat                                                 int
	MinSeatAppliedHz                                               float64
	ActualAppBytes                                                 uint64
	MeanKBytesPerSeatSec                                           float64
	MeanObjectsPerSeatSample, MeanFreshObjectsPerSeatSample        float64
	HotOpportunities, HotFresh, HotTimely, NonSelfHotOpportunities uint64
	// Per tier: [hot,warm,cold]. Slots count visible object x observer x output frame. Empty tier has rate 0.
	TierVisibleSlots, TierFreshSamples [3]uint64
	TierEffectiveHz                    [3]float64
	WorstSeatHotTimelyPercent          float64
	MinTimelySamplesPerSeat            int
	// Worst gap is measured between application of distinct source ticks, not receipt of TCP segments.
	ApplyGapMs, SourceAgeMs, SlotLatenessMs Quantiles
	MaxSeatGapMs                            float64
}
type oracle struct {
	players []arena.Entity
}
type seatResult struct {
	seat, count, timely, objects, fresh     int
	bytes, required, covered, onTime, other uint64
	tierSlots, tierSamples                  [3]uint64
	first, last                             time.Time
	gaps, ages, lateness                    []float64
	err                                     error
}

type benchJob func()

func (benchJob) OnRelease() {}
func (j benchJob) run()     { j() }

// 池会隔离 panic；有返回值的任务必须先把异常交还调用方，不能丢失完成通知。
func catchBenchPanic(where string, err *error) {
	if v := recover(); v != nil {
		*err = fmt.Errorf("fpsarenacheck: %s panic: %v", where, v)
	}
}

// 每个已准入的 reader 恰好交回一项结果；中途 panic 的半份报告不能算作成功样本。
func seatReader(seat int, res chan<- seatResult, read func(*seatResult)) benchJob {
	return func() {
		r := seatResult{seat: seat}
		defer func() { res <- r }()
		defer catchBenchPanic("seat reader", &r.err)
		read(&r)
	}
}

func ms(d time.Duration) float64 { return float64(d) / 1e6 }
func samePosition(a, b arena.Vec3) bool {
	// FPSR rounds to the nearest mm (or mm/s). Allow only half the quantization step.
	const half = .000500001
	return math.Abs(a.X-b.X) <= half && math.Abs(a.Y-b.Y) <= half && math.Abs(a.Z-b.Z) <= half
}
func closePlayers(a, b arena.Vec3) bool {
	x, y, z := a.X-b.X, a.Y-b.Y, a.Z-b.Z
	return x*x+y*y+z*z <= 15*15
}

// Run: 1 s warm-up, then exactly seconds worth of source slots. It fails on a missing
// sampled tick, missing/incorrect close player, client error or non-contiguous decoder state.
// A late but correct sample remains in the byte totals and is counted separately, not discarded.
func Run(parent context.Context, players, seconds int, layout string, mode rep.Mode, seatOneKiBps int) (Report, error) {
	out := Report{SeatOneLimitKiBps: seatOneKiBps, OtherSeatsMinTimely: seconds * 30, Players: players, Seconds: seconds, WarmupTicks: 60, Layout: layout, Mode: mode, WorstSeatHotTimelyPercent: 100, MinSeatAppliedHz: math.Inf(1), MinTimelySamplesPerSeat: seconds * 30}
	if seatOneKiBps < 0 || seatOneKiBps > 4096 {
		return out, fmt.Errorf("seat 1 limit must be 0..4096 KiB/s")
	}
	if players < 2 || players > 80 || seconds < 2 || seconds > 120 {
		return out, fmt.Errorf("players must be 2..80 and seconds 2..120")
	}
	last := 60 + seconds*60
	refs := make([]atomic.Pointer[oracle], last+1)
	ticks := make([]time.Time, last+1)
	sum := sha256.New()
	var submitErr error
	ctx, cancel := context.WithTimeout(parent, time.Duration(seconds+20)*time.Second)
	defer cancel()
	start := make(chan struct{})
	var scheduleOrigin atomic.Pointer[time.Time]
	tokens := map[string]uint64{}
	for i := 1; i <= players; i++ {
		tokens[fmt.Sprintf("local-check-%d", i)] = uint64(i)
	}
	srv, err := room.New(room.Config{Scenario: arena.Scenario{Players: players, Layout: layout, Epoch: 1, TraceMode: "proxy"}, Mode: mode, Tokens: tokens, Start: start, BeforeStep: func(next uint64, w *arena.World) {
		if next > uint64(last) || next%2 == 0 {
			return
		}
		for i := 1; i <= players; i++ {
			a := float64((i*37)%360)*math.Pi/180 + float64((next-1)/30%4)*math.Pi/2
			e := w.Submit(uint64(i), arena.Input{Seq: uint32(next/2 + 1), MoveX: .7 * math.Cos(a), MoveZ: .7 * math.Sin(a), Aim: arena.Vec3{X: 1}})
			if e != nil && submitErr == nil {
				submitErr = e
			}
		}
	}, OnSnapshot: func(s arena.Snapshot) {
		if s.Tick > uint64(last) {
			return
		}
		now := time.Now()
		ticks[s.Tick] = now
		if s.Tick%2 != 0 {
			return
		}
		o := &oracle{players: make([]arena.Entity, players+1)}
		var buf [96]byte
		for _, e := range s.Entities {
			if e.Kind == arena.Player && e.ID <= uint64(players) {
				o.players[e.ID] = e
			}
			b := binary.BigEndian.AppendUint64(buf[:0], s.Tick)
			b = binary.BigEndian.AppendUint64(b, e.ID)
			b = append(b, byte(e.Kind))
			for _, f := range []float64{e.Pos.X, e.Pos.Y, e.Pos.Z, e.Vel.X, e.Vel.Y, e.Vel.Z} {
				b = binary.BigEndian.AppendUint64(b, math.Float64bits(f))
			}
			b = binary.BigEndian.AppendUint16(b, uint16(e.HP))
			b = binary.BigEndian.AppendUint16(b, e.Flags)
			sum.Write(b)
		}
		refs[s.Tick].Store(o)
	}})
	if err != nil {
		return out, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return out, err
	}
	// 固定 worker 只跑 Serve。会阻塞的 I/O 走 TryGo，每席一个 reader，单席代理至多再用两个任务。
	pool := worker.NewPool(worker.PoolConfig{Name: "fpsarenacheck.io", WorkerNum: 1, QueueCap: 1}, benchJob.run)
	pool.Start()
	stop := func() {
		cancel()
		ln.Close()
		pool.Stop()
	}
	defer stop()
	var listenErr error // only read after Stop joins Serve
	if err := pool.TryDispatch(0, func() {
		defer cancel() // a failed Serve must also interrupt Dial and the socket readers
		defer catchBenchPanic("Serve", &listenErr)
		listenErr = srv.Serve(ctx, ln)
	}); err != nil {
		return out, err
	}
	clients := make([]*room.Client, 0, players)
	defer func() {
		for _, c := range clients {
			c.Close()
		}
	}()
	for i := 1; i <= players; i++ {
		addr := ln.Addr().String()
		if i == 1 && seatOneKiBps > 0 {
			a, e := limitedDownlink(ctx, pool, addr, seatOneKiBps)
			if e != nil {
				return out, e
			}
			addr = a
		}
		c, e := room.Dial(ctx, addr, fmt.Sprintf("local-check-%d", i))
		if e != nil {
			return out, e
		}
		clients = append(clients, c)
	}
	res := make(chan seatResult, players)
	for j, c := range clients {
		reader := seatReader(j+1, res, func(r *seatResult) {
			seat := r.seat
			for {
				u, e := c.Read()
				applied := time.Now()
				if e != nil {
					r.err = e
					return
				}
				if u.Tick <= 60 {
					continue
				}
				if u.Tick > uint64(last) || u.Tick != uint64(62+r.count*2) {
					r.err = fmt.Errorf("seat %d got tick %d after %d samples", seat, u.Tick, r.count)
					return
				}
				o := refs[u.Tick].Load()
				if o == nil || o.players[seat].ID == 0 || u.Epoch != 1 {
					r.err = fmt.Errorf("missing oracle or epoch at %d", u.Tick)
					return
				}
				r.count++
				if r.count == 1 {
					r.first = applied
				} else {
					r.gaps = append(r.gaps, ms(applied.Sub(r.last)))
				}
				r.last = applied
				r.bytes += uint64(u.WireBytes)
				r.objects += len(u.Objects)
				for _, v := range u.Objects {
					if v.Tier > 2 {
						r.err = fmt.Errorf("invalid tier %d", v.Tier)
						return
					}
					r.tierSlots[v.Tier]++
					if v.SourceTick == u.Tick {
						r.tierSamples[v.Tier]++
						r.fresh++
					}
				}
				age := time.Duration(applied.UnixNano() - u.SourceUnixNano)
				if age < 0 || u.SourceUnixNano <= 0 {
					r.err = fmt.Errorf("sample clock mismatch")
					return
				}
				r.ages = append(r.ages, ms(age))
				// Independent nominal source slot. A late owner catching up in a burst does not get free credit.
				late := applied.Sub(scheduleOrigin.Load().Add(time.Duration(u.Tick) * time.Second / arena.SimHz))
				r.lateness = append(r.lateness, ms(late))
				timely := age <= grace && late <= grace
				if timely {
					r.timely++
				}
				for _, want := range o.players[1:] {
					if want.ID == 0 || !closePlayers(want.Pos, o.players[seat].Pos) {
						continue
					}
					r.required++
					if want.ID != uint64(seat) {
						r.other++
					}
					v, ok := u.Objects[want.ID]
					if !ok || v.SourceTick != u.Tick || v.Kind != arena.Player || v.HP != want.HP || v.Flags != want.Flags || !samePosition(v.Pos, want.Pos) || !samePosition(v.Vel, want.Vel) {
						r.err = fmt.Errorf("seat %d tick %d missing/misapplied near player %d (got tick %d)", seat, u.Tick, want.ID, v.SourceTick)
						return
					}
					r.covered++
					if timely {
						r.onTime++
					}
				}
				if u.Tick == uint64(last) {
					return
				}
			}
		})
		if err := pool.TryGo(reader, benchJob.run); err != nil {
			return out, err
		}
	}
	origin := time.Now()
	scheduleOrigin.Store(&origin)
	close(start)
	var gaps, ages, lateness []float64
	var observed, fresh int
	var firstErr error
	for range clients {
		r := <-res
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
				cancel()
				for _, c := range clients {
					c.Close()
				}
			}
			continue
		}
		if r.seat == 1 {
			out.SeatOneTimelySamples = r.timely
		} else {
			out.OtherSeatsMinTimely = min(out.OtherSeatsMinTimely, r.timely)
		}
		out.SamplesPerSeat = r.count
		out.MinTimelySamplesPerSeat = min(out.MinTimelySamplesPerSeat, r.timely)
		out.MinSeatAppliedHz = min(out.MinSeatAppliedHz, float64(r.count-1)/r.last.Sub(r.first).Seconds())
		out.ActualAppBytes += r.bytes
		out.HotOpportunities += r.required
		out.HotFresh += r.covered
		out.HotTimely += r.onTime
		out.NonSelfHotOpportunities += r.other
		out.WorstSeatHotTimelyPercent = min(out.WorstSeatHotTimelyPercent, 100*float64(r.onTime)/float64(r.required))
		for i := range 3 {
			out.TierVisibleSlots[i] += r.tierSlots[i]
			out.TierFreshSamples[i] += r.tierSamples[i]
		}
		observed += r.objects
		fresh += r.fresh
		for _, gap := range r.gaps {
			out.MaxSeatGapMs = max(out.MaxSeatGapMs, gap)
		}
		gaps = append(gaps, r.gaps...)
		ages = append(ages, r.ages...)
		lateness = append(lateness, r.lateness...)
	}
	stop()
	if listenErr != nil && listenErr != context.Canceled {
		return out, listenErr
	}
	if firstErr != nil {
		return out, firstErr
	}
	if submitErr != nil {
		return out, submitErr
	}
	if out.NonSelfHotOpportunities == 0 {
		return out, fmt.Errorf("scenario has no independently checked near remote targets")
	}
	out.WorldSHA256 = fmt.Sprintf("%x", sum.Sum(nil))
	out.SimHz = float64(last-60) / ticks[last].Sub(ticks[60]).Seconds()
	var intervals []float64
	for k := 61; k <= last; k++ {
		if ticks[k].IsZero() || ticks[k-1].IsZero() {
			return out, fmt.Errorf("missing authoritative tick %d", k)
		}
		intervals = append(intervals, ms(ticks[k].Sub(ticks[k-1])))
	}
	out.SimStepIntervalMs = dist(intervals)
	out.ApplyGapMs = dist(gaps)
	out.SourceAgeMs = dist(ages)
	out.SlotLatenessMs = dist(lateness)
	out.MeanKBytesPerSeatSec = float64(out.ActualAppBytes) / 1000 / float64(players) / ticks[last].Sub(ticks[60]).Seconds()
	out.MeanObjectsPerSeatSample = float64(observed) / float64(players*out.SamplesPerSeat)
	out.MeanFreshObjectsPerSeatSample = float64(fresh) / float64(players*out.SamplesPerSeat)
	for i, n := range out.TierVisibleSlots {
		if n > 0 {
			out.TierEffectiveHz[i] = float64(out.TierFreshSamples[i]) / float64(n) * out.SimHz / 2
		}
	}
	return out, nil
}
