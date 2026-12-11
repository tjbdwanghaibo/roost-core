package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"hash"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute/gateclient"
	arena "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"
	"github.com/tjbdwanghaibo/roost-core/gameplay/fpsrep"
)

// Layers are inclusive sizes of the same packets, NOT additive traffic.
type playerBytes struct {
	Body uint64 `json:"body"`
	PB   uint64 `json:"routedPB"`
	RS   uint64 `json:"rs"`
}

func (b *playerBytes) add(body, pb, rs uint64) { b.Body += body; b.PB += pb; b.RS += rs }

type playerLatency struct {
	N   int     `json:"n"`
	P50 float64 `json:"p50"`
	P95 float64 `json:"p95"`
	P99 float64 `json:"p99"`
	Max float64 `json:"max"`
}

func playerPercentiles(ns []int64) playerLatency {
	n := len(ns)
	if n == 0 {
		return playerLatency{}
	}
	slices.Sort(ns)
	q := func(p int) float64 { return float64(ns[(p*n+99)/100-1]) / 1e6 }
	return playerLatency{n, q(50), q(95), q(99), q(100)}
}

type playerRow struct {
	RoomID               int64  `json:"roomID"`
	PlayerID             int    `json:"playerID"`
	CapacityRejected     bool   `json:"capacityRejected,omitempty"`
	SourceDigest         string `json:"sourceSHA256,omitempty"`
	LatencyOverflow      uint32 `json:"latencyOver1024MS,omitempty"`
	observeWall          bool   // diagnostics only; no change to SDK decoding or sequence enforcement
	WallRegressions      uint64 `json:"sourceWallRegressionsAll,omitempty"`
	LargestRollbackNS    int64  `json:"largestSourceWallRollbackNS,omitempty"`
	NegativeDelays       uint64 `json:"negativeWallDelaysInWindow,omitempty"`
	MostNegativeDelayNS  int64  `json:"mostNegativeWallDelayNS,omitempty"`
	hist                 *delayHistogram
	sourceHash           hash.Hash
	trace                [][2]int64
	traceOmitted         int
	Seat                 int           `json:"seat"`
	Attempted            bool          `json:"attempted"`
	LocalTCP             string        `json:"localTCP,omitempty"`
	LoggedIn             bool          `json:"loggedIn"`
	ControlACK           bool          `json:"controlACK"`
	AccessSeq            uint32        `json:"accessSeq"`
	RouteTag             uint16        `json:"routeTag"`
	WorldEpoch           uint64        `json:"worldEpoch"`
	AdmissionAcceptedSeq uint32        `json:"admissionLastAcceptedSeq"`
	Baseline             bool          `json:"baseline"`
	BaselineTick         uint64        `json:"baselineTick"`
	BaselineNS           int64         `json:"baselineSourceNS"`
	Tail                 bool          `json:"postWindowFrame"`
	LastReadTick         uint64        `json:"lastReadTick"`
	ReadFrames           uint64        `json:"readFramesAll"`
	Frames               uint64        `json:"frames"`
	FirstTick            uint64        `json:"firstTick"`
	LastTick             uint64        `json:"lastTick"`
	FirstOrdinal         uint64        `json:"firstStreamOrdinal"`
	LastOrdinal          uint64        `json:"lastStreamOrdinal"`
	FirstSourceNS        int64         `json:"firstSourceNS"`
	LastSourceNS         int64         `json:"lastSourceNS"`
	DistanceM            float64       `json:"distanceM"`
	OwnFire              uint64        `json:"ownFireShots"`
	OwnBolt              uint64        `json:"ownBoltShots"`
	FirstShotSeq         uint32        `json:"firstExecutedShotSeq"`
	LastShotSeq          uint32        `json:"lastExecutedShotSeq"`
	Inputs               uint64        `json:"inputs"`
	FireInputs           uint64        `json:"fireInputs"`
	BoltInputs           uint64        `json:"boltInputs"`
	FirstInputSeq        uint32        `json:"firstInputSeq"`
	LastInputSeq         uint32        `json:"lastInputSeq"`
	InputsAll            uint64        `json:"inputsAll"`
	LateIntents          uint64        `json:"unsentBusyIntentsAll"`
	LastSocketReadNS     int64         `json:"lastSocketReadNS"`
	Down                 playerBytes   `json:"frameBytesSourceWindow"`
	Up                   playerBytes   `json:"inputBytesWriteWindow"`
	RxWindow             uint64        `json:"tcpReadBytesWallWindow"`
	TxWindow             uint64        `json:"tcpWriteBytesWallWindow"`
	RxAll                uint64        `json:"tcpReadBytesAll"`
	TxAll                uint64        `json:"tcpWriteBytesAll"`
	Latency              playerLatency `json:"sourceToReadMS"`
	Stage                string        `json:"stage"`
	Error                string        `json:"error,omitempty"`
	delays               []int64
}

func playerInWindow(t int64, c benchConfig) bool {
	start, end := c.Window()
	return start > 0 && start <= t && t < end
}

// Open and wire.Read read exactly one RS header and its advertised payload;
// lastReadNS is set immediately after the final TCP Read, before SDK decode.
// Close can run concurrently, but neither reads nor modifies these fields.
type playerConn struct {
	net.Conn
	cfg                          benchConfig
	row                          *playerRow
	inputID                      uint32
	lastReadNS, lastInputWriteNS int64
	inputWrites                  uint64
}

func (m *playerConn) Read(b []byte) (int, error) {
	n, e := m.Conn.Read(b)
	if n > 0 {
		m.lastReadNS = time.Now().UnixNano()
		m.row.RxAll += uint64(n)
		if playerInWindow(m.lastReadNS, m.cfg) {
			m.row.RxWindow += uint64(n)
		}
	}
	return n, e
}
func (m *playerConn) Write(b []byte) (int, error) {
	n, e := m.Conn.Write(b)
	if n > 0 {
		stamp := time.Now().UnixNano()
		m.row.TxAll += uint64(n)
		formal := playerInWindow(stamp, m.cfg)
		if formal {
			m.row.TxWindow += uint64(n)
		}
		if n == len(b) && n >= wire.HeaderSize {
			h, err := wire.ParseHeader(b[:wire.HeaderSize], wire.DefaultMaxPayload)
			if err == nil && h.MsgID == m.inputID && uint64(h.PayloadSize) == uint64(n-wire.HeaderSize) {
				_, body, err := sessroute.Decode(b[wire.HeaderSize:])
				if err == nil && len(body) == sessroute.InputSize {
					m.inputWrites++
					m.lastInputWriteNS = stamp
					if formal {
						m.row.Up.add(uint64(len(body)), uint64(h.PayloadSize), uint64(n))
					}
				}
			}
		}
	}
	return n, e
}

func (r *playerRow) observe(f *gateclient.Frame, me, prev fpsrep.Sample, readNS int64, actual uint64) error {
	if f.SourceUnixNano > readNS && !r.observeWall {
		return fmt.Errorf("source timestamp later than local TCP completion by %d ns", f.SourceUnixNano-readNS)
	}
	if r.Frames == 0 {
		r.FirstTick, r.FirstOrdinal, r.FirstSourceNS = f.Tick, r.ReadFrames, f.SourceUnixNano
	}
	r.LastTick, r.LastOrdinal, r.LastSourceNS = f.Tick, r.ReadFrames, f.SourceUnixNano
	r.Frames++
	if readNS < f.SourceUnixNano { // count the real decoded frame; a negative wall delta is not a latency sample
		r.NegativeDelays++
		r.MostNegativeDelayNS = min(r.MostNegativeDelayNS, readNS-f.SourceUnixNano)
	} else if r.hist != nil {
		r.hist.add(readNS - f.SourceUnixNano)
	} else {
		r.delays = append(r.delays, readNS-f.SourceUnixNano)
	}
	r.recordSource(f.Tick, f.SourceUnixNano)
	r.Down.add(uint64(f.BodyBytes), uint64(f.PayloadBytes), actual)
	// 水平脚程，死亡/重生不算位移；前一连续活体帧可为预热帧。
	if prev.HP > 0 && me.HP > 0 && me.HP <= prev.HP {
		r.DistanceM += math.Hypot(me.Pos.X-prev.Pos.X, me.Pos.Z-prev.Pos.Z)
	}
	for _, s := range f.Shots {
		if s.Actor != uint64(r.Seat) {
			continue
		}
		if s.Seq <= r.LastShotSeq {
			return fmt.Errorf("duplicate/regressed executed shot sequence %d", s.Seq)
		}
		if r.FirstShotSeq == 0 {
			r.FirstShotSeq = s.Seq
		}
		r.LastShotSeq = s.Seq
		switch s.Kind {
		case arena.ShotFire:
			r.OwnFire++
		case arena.ShotBolt:
			r.OwnBolt++
		}
	}
	return nil
}

type playerResults struct {
	RoomID                  int64         `json:"roomID"`
	CapacityRejected        int           `json:"capacityRejected"`
	ExpectedRefusalVerified bool          `json:"expectedRefusalVerified"`
	LatencyOverflow         uint32        `json:"latencyOver1024MS,omitempty"`
	Requested               int           `json:"requested"`
	Attempted               int           `json:"attempted"`
	LoggedIn                int           `json:"loggedIn"`
	Baselines               int           `json:"baselines"`
	Active                  int           `json:"activeSeats"`
	Passed                  int           `json:"passedSeats"`
	Complete                bool          `json:"complete"`
	StartNS                 int64         `json:"startNS"`
	EndNS                   int64         `json:"endNS"`
	Frames                  uint64        `json:"frames"`
	OwnFire                 uint64        `json:"ownFireShots"`
	OwnBolt                 uint64        `json:"ownBoltShots"`
	Down                    playerBytes   `json:"frameBytesSourceWindow"`
	Up                      playerBytes   `json:"inputBytesWriteWindow"`
	RxWindow                uint64        `json:"tcpReadBytesWallWindow"`
	TxWindow                uint64        `json:"tcpWriteBytesWallWindow"`
	Latency                 playerLatency `json:"sourceToReadMS"`
	Method                  string        `json:"method"`
	Seats                   []playerRow   `json:"seats"`
	Error                   string        `json:"error,omitempty"`
}

func savePlayerResults(cfg benchConfig, rows []playerRow, runErr error) error {
	start, end := cfg.Window()
	res := playerResults{StartNS: start, EndNS: end, Requested: len(rows), Seats: rows, Method: "Frame layers use source timestamp in [start,end); input layers use completion of input TCP Write. Wall totals count actual net.Conn Read/Write bytes including controls and partial reads; TCP/IP headers excluded. Layers are inclusive, not additive. Latency ms = final socket Read completion minus source timestamp, before decode; nearest rank over individual formal frames, undefined when n=0. readFramesAll includes baseline and drain; ordinal starts at decoded baseline. Inputs are writes, not acknowledgements. Only returned own shots directly prove execution of those sequences. Distance is horizontal metres between consecutive live, non-respawn samples."}
	res.RoomID = cfg.roomID()
	var combined delayHistogram
	if cfg.Seconds > 60 {
		res.Method += " Long window: all delays enter fixed 0.25 ms bins through 1024 ms (quantiles are upper bounds, maximum exact). Overflow quantile uses observed max; counts reported per seat and aggregate; no raw latency list retained."
	}
	if cfg.ObserveOwnerRuntime {
		res.Method += " Clock diagnostics: signed negative wall deltas are counted separately (not clamped into the latency distribution); a backward source timestamp remains a strict timing failure, never a reason by itself to disconnect an observed socket."
	}
	var all []int64
	for i := range rows {
		r := &rows[i]
		if r.Attempted {
			res.Attempted++
		}
		if r.LoggedIn {
			res.LoggedIn++
		}
		if r.Baseline {
			res.Baselines++
		}
		active := r.DistanceM > 0 && r.Inputs > 0 && r.OwnFire+r.OwnBolt > 0
		if active {
			res.Active++
		}
		if r.Error == "" {
			switch {
			case r.Stage == "capacity-rejected" && r.CapacityRejected && r.Attempted && r.LoggedIn && r.ControlACK && r.AccessSeq > 0 && !r.Baseline && r.RouteTag == 0 && r.ReadFrames == 0 && r.InputsAll == 0:
				res.CapacityRejected++ // separate evidence, not an active or passed seat
			case !r.Baseline || start == 0 || r.BaselineNS > start || !r.Tail || r.Frames == 0:
				r.Error = "missing baseline, complete measurement interval, or drain frame"
			case !active || r.OwnFire == 0 || r.OwnBolt == 0:
				r.Error = "insufficient formal movement and executed fire/bolt evidence"
			default:
				res.Passed++
			}
		}
		if r.Error != "" && r.Stage == "complete" {
			r.Stage = "insufficient-evidence"
		}
		r.finishTrace()
		if r.hist != nil {
			combined.merge(r.hist)
			r.Latency = r.hist.dist()
			r.LatencyOverflow = r.hist.bins[delayBins]
			r.hist = nil
		} else {
			all = append(all, r.delays...)
			r.Latency = playerPercentiles(r.delays)
		}
		r.delays = nil
		res.Frames += r.Frames
		res.OwnFire += r.OwnFire
		res.OwnBolt += r.OwnBolt
		res.Down.add(r.Down.Body, r.Down.PB, r.Down.RS)
		res.Up.add(r.Up.Body, r.Up.PB, r.Up.RS)
		res.RxWindow += r.RxWindow
		res.TxWindow += r.TxWindow
	}
	if cfg.Seconds > 60 {
		res.Latency = combined.dist()
		res.LatencyOverflow = combined.bins[delayBins]
	} else {
		res.Latency = playerPercentiles(all)
	}
	res.ExpectedRefusalVerified = runErr == nil && cfg.expectRejection(cfg.roomIndex) && res.CapacityRejected == len(rows) && res.Passed == 0 && start > 0 && end > start
	if cfg.expectRejection(cfg.roomIndex) && !res.ExpectedRefusalVerified {
		runErr = errors.Join(runErr, errors.New("expected capacity refusal missing or inconsistent"))
	}
	if !res.ExpectedRefusalVerified && res.Passed != len(rows) {
		runErr = errors.Join(runErr, fmt.Errorf("players: %d/%d seats have complete evidence; see per-seat errors", res.Passed, len(rows)))
	}
	res.Complete = runErr == nil && res.Passed == len(rows)
	if runErr != nil {
		res.Error = runErr.Error()
	}
	return errors.Join(runErr, playerCSV(cfg.Dir, rows), cfg.Publish("players-result.json", res))
}
func playerCSV(dir string, rows []playerRow) error {
	f, err := os.CreateTemp(dir, ".players-csv-*")
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"seat", "attempted", "localTCP", "loggedIn", "controlACK", "accessSeq", "routeTag", "worldEpoch", "admissionLastAcceptedSeq", "baseline", "baselineTick", "postWindowFrame", "lastReadTick", "readFramesAll", "frames", "firstTick", "lastTick", "firstStreamOrdinal", "lastStreamOrdinal", "firstSourceNS", "lastSourceNS", "distanceM", "inputs", "fireInputs", "boltInputs", "firstInputSeq", "lastInputSeq", "ownFireShots", "ownBoltShots", "firstExecutedShotSeq", "lastExecutedShotSeq", "frameBody", "frameRoutedPB", "frameRS", "inputBody", "inputRoutedPB", "inputRS", "tcpReadBytesWallWindow", "tcpWriteBytesWallWindow", "tcpReadBytesAll", "tcpWriteBytesAll", "latencyN", "p50MS", "p95MS", "p99MS", "maxMS", "unsentBusyIntentsAll", "lastSocketReadNS", "stage", "error"})
	for _, r := range rows {
		vals := []any{r.Seat, r.Attempted, r.LocalTCP, r.LoggedIn, r.ControlACK, r.AccessSeq, r.RouteTag, r.WorldEpoch, r.AdmissionAcceptedSeq, r.Baseline, r.BaselineTick, r.Tail, r.LastReadTick, r.ReadFrames, r.Frames, r.FirstTick, r.LastTick, r.FirstOrdinal, r.LastOrdinal, r.FirstSourceNS, r.LastSourceNS, strconv.FormatFloat(r.DistanceM, 'f', 6, 64), r.Inputs, r.FireInputs, r.BoltInputs, r.FirstInputSeq, r.LastInputSeq, r.OwnFire, r.OwnBolt, r.FirstShotSeq, r.LastShotSeq, r.Down.Body, r.Down.PB, r.Down.RS, r.Up.Body, r.Up.PB, r.Up.RS, r.RxWindow, r.TxWindow, r.RxAll, r.TxAll, r.Latency.N, r.Latency.P50, r.Latency.P95, r.Latency.P99, r.Latency.Max, r.LateIntents, r.LastSocketReadNS, r.Stage, r.Error}
		rec := make([]string, len(vals))
		for j, v := range vals {
			rec[j] = fmt.Sprint(v)
		}
		_ = w.Write(rec)
	}
	w.Flush()
	if err = errors.Join(w.Error(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, "players.csv"))
}
