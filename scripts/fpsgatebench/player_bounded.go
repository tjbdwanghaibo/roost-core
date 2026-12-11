package main

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
)

// Fixed memory for long runs; keep every measurement in the denominator, including
// values outside the histogram range. No down-sampling or cross-seat percentile averaging.
const delayBinNS = 250_000
const delayBins = 4097 // 0..1024ms at 1/4 ms resolution, plus one overflow bin

type delayHistogram struct {
	bins  [delayBins + 1]uint32
	n     int
	maxNS int64
}

func (h *delayHistogram) add(ns int64) {
	i := min(int64(delayBins), (ns+delayBinNS-1)/delayBinNS)
	h.bins[i]++
	h.n++
	h.maxNS = max(h.maxNS, ns)
}
func (h *delayHistogram) merge(other *delayHistogram) {
	for i, v := range other.bins {
		h.bins[i] += v
	}
	h.n += other.n
	h.maxNS = max(h.maxNS, other.maxNS)
}
func (h *delayHistogram) dist() playerLatency {
	if h.n == 0 {
		return playerLatency{}
	}
	q := func(p int) float64 {
		need := (h.n*p + 99) / 100
		for i, v := range h.bins {
			need -= int(v)
			if need <= 0 {
				if i == delayBins {
					return float64(h.maxNS) / 1e6
				}
				return float64(min(h.maxNS, int64(i)*delayBinNS)) / 1e6
			}
		}
		panic("latency count mismatch")
	}
	return playerLatency{h.n, q(50), q(95), q(99), float64(h.maxNS) / 1e6}
}

func (r *playerRow) initSourceTrace() { r.sourceHash = sha256.New() }
func (r *playerRow) recordSource(tick uint64, ns int64) {
	if r.sourceHash == nil {
		return
	}
	var b [16]byte
	binary.BigEndian.PutUint64(b[:], tick)
	binary.BigEndian.PutUint64(b[8:], uint64(ns))
	_, _ = r.sourceHash.Write(b[:])
	if r.Seat == 1 {
		if len(r.trace) < 1800*60+256 {
			r.trace = append(r.trace, [2]int64{int64(tick), ns})
		} else {
			r.traceOmitted++
		}
	}
}
func (r *playerRow) finishTrace() {
	if r.sourceHash != nil {
		r.SourceDigest = hex.EncodeToString(r.sourceHash.Sum(nil))
		r.sourceHash = nil
	}
}
func saveAllPlayerResults(cfg benchConfig, rows []playerRow, runErr error) error {
	var out error
	for i := range cfg.roomCount() {
		sc := cfg.scoped(i)
		seats := rows[i*cfg.Players : (i+1)*cfg.Players]
		if cfg.roomCount() > 1 {
			r := &seats[0]
			out = errors.Join(out, sc.Publish("client-source-trace.json", map[string]any{"roomID": sc.roomID(), "seat": 1, "tickAndSourceNS": r.trace, "omitted": r.traceOmitted, "limit": 1800*60 + 256, "method": "Decoded seat 1 source-window [tick,SourceUnixNano] tuples. Every seat hashes its entire ordered stream as pairs of big-endian uint64s (SHA-256). A missing anchor is not replaced by another seat."}))
		}
		out = errors.Join(out, savePlayerResults(sc, seats, runErr))
	}
	return out
}
