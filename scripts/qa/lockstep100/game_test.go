package lockstep100

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
)

// These are data constraints, not workload flags. No study entry point, PID,
// filesystem/endpoint selection, old build tag or frozen executable is used.
const (
	roomSeatCount   = 100
	traceFrameCount = 320
	gameDepth       = 3
	roomTraceSHA    = "e3403f29c50bc4ffa69376039d84d5a4767d2e952958ec9169a6a431c8edba0a"
	traceSHA        = roomTraceSHA // shared report schema value, no duplicate independently mutable anchor
)

//go:embed testdata/trace.bin
var embeddedTrace []byte

type gameOp struct{ player, seq byte }
type recordedTrace [traceFrameCount][]gameOp

func decodeGameTrace(b []byte) (*recordedTrace, error) {
	if len(b) != 17272 || fmt.Sprintf("%x", sha256.Sum256(b)) != roomTraceSHA || string(b[:4]) != "LSR1" || binary.BigEndian.Uint16(b[4:6]) != traceFrameCount {
		return nil, errors.New("not the pinned 320-frame LSR1 recording")
	}
	var t recordedTrace
	var lastSeq [roomSeatCount + 1]byte
	b = b[6:]
	for i := range t {
		if len(b) == 0 {
			return nil, fmt.Errorf("trace ends before frame %d", i+1)
		}
		n := int(b[0])
		b = b[1:]
		if n > roomSeatCount || len(b) < 2*n {
			return nil, fmt.Errorf("invalid count at frame %d", i+1)
		}
		var prior byte
		for j := 0; j < n; j++ {
			p, s := b[0], b[1]
			b = b[2:]
			if p <= prior || p > roomSeatCount || s <= lastSeq[p] || s > 200 {
				return nil, fmt.Errorf("invalid operation at frame %d", i+1)
			}
			t[i] = append(t[i], gameOp{p, s})
			prior, lastSeq[p] = p, s
		}
	}
	if len(b) != 0 {
		return nil, errors.New("trailing trace bytes")
	}
	return &t, nil
}

type frameSample struct {
	Frame int    `json:"frame"`
	Hash  string `json:"hash"`
	NS    int64  `json:"ns"`
	Ops   int    `json:"ops"`
	// Route of the packet whose processing released this application. It is
	// NOT necessarily the first route on which every buffered frame arrived.
	ReleaseLane string `json:"release_lane,omitempty"`
	// Authority only: lower bound just before real Tick, and how NS (upper
	// bound on history.Append) was obtained. Never a target/planned time.
	TargetNS     int64  `json:"target_ns,omitempty"`
	BeforeTickNS int64  `json:"before_tick_ns,omitempty"`
	ObservedAt   string `json:"observed_at,omitempty"`
	LiveOffers   *int   `json:"live_offers,omitempty"`
	LiveSHA256   string `json:"live_sha256,omitempty"`
	LiveBytes    int    `json:"live_bytes,omitempty"`
	LiveConflict bool   `json:"live_conflict,omitempty"`
}
type snapshotSample struct {
	Frame int   `json:"frame"`
	NS    int64 `json:"ns"`
}

func digestFrame(f lockstep.Frame) string {
	sum := sha256.Sum256(lockstep.EncodeBroadcast([]lockstep.Frame{f}))
	return hex.EncodeToString(sum[:])
}

// Append precedes both send callbacks in the production Tick. This marker
// travels in that Tick's context, including its asynchronous reliable page;
// a page from a previous Tick cannot stamp a later frame. We never read the
// non-thread-safe Match/History from a send goroutine, wait for a client, or
// infer commit from admission. If neither sender has run when Tick returns,
// return itself is a conservative upper bound, identified as such.
type cutKey struct{}
type cutObservation struct {
	once  sync.Once
	now   func() int64
	ns    int64
	point string
	// The following fields are owned exclusively by Match's *synchronous*
	// live fanout and the caller after Tick. Reliable pages aren't live offers.
	offers      int
	firstPacket []byte
	conflict    bool
}

func (o *cutObservation) mark(point string) { o.once.Do(func() { o.ns = o.now(); o.point = point }) }

// committedTickError means the caller MUST retain this real failure, but
// may advance the same Match. It is created only after all frame checks and
// the authoritative business checkpoint succeed. Unwrap preserves Match's
// original (possibly joined, multi-receiver) Tick error.
type committedTickError struct {
	Frame lockstep.FrameID
	err   error
}

func (e *committedTickError) Error() string {
	return fmt.Sprintf("committed frame %d: %v", e.Frame, e.err)
}
func (e *committedTickError) Unwrap() error { return e.err }

// Mark only errors actually returned by an underlying outbound callback;
// preserve their text and identity. This does not change a sender's policy.
// A page error may be collected by Tick after the Tick that launched it.
type laneDeliveryError struct{ cause error }

func (e *laneDeliveryError) Error() string { return e.cause.Error() }
func (e *laneDeliveryError) Unwrap() error { return e.cause }
func markDeliveryError(err error) error {
	if err == nil {
		return nil
	}
	return &laneDeliveryError{err}
}
func onlyDeliveryErrors(err error) bool {
	switch cause := err.(type) {
	case *laneDeliveryError:
		return true
	case interface{ Unwrap() []error }:
		children := cause.Unwrap()
		if len(children) == 0 {
			return false
		}
		for _, child := range children {
			if !onlyDeliveryErrors(child) {
				return false
			}
		}
		return true
	case interface{ Unwrap() error }:
		return onlyDeliveryErrors(cause.Unwrap())
	default:
		return false
	}
}

type observedLanes struct {
	nettransport.CompositeTransport
}

func (l observedLanes) SendDatagram(ctx context.Context, id nettransport.SessionID, b []byte) error {
	o := ctx.Value(cutKey{}).(*cutObservation)
	o.mark("before_live_offer")
	if o.offers == 0 {
		o.firstPacket = bytes.Clone(b)
	} else if !bytes.Equal(b, o.firstPacket) {
		o.conflict = true
	}
	o.offers++
	return markDeliveryError(l.Datagrams.SendDatagram(ctx, id, b))
}
func (l observedLanes) SendReliable(ctx context.Context, id nettransport.SessionID, b []byte) error {
	ctx.Value(cutKey{}).(*cutObservation).mark("before_reliable_offer")
	return markDeliveryError(l.Reliable.SendReliable(ctx, id, b))
}

// CompositeTransport forwards limits/pacing but does not forward the barrier.
func (l observedLanes) FlushReliable(ctx context.Context, id nettransport.SessionID) error {
	if f, ok := l.Reliable.(nettransport.ReliableFlusher); ok {
		return markDeliveryError(f.FlushReliable(ctx, id))
	}
	return nil
}

type gameRoom struct {
	mu          sync.Mutex // Match/History's one owner; Gate callbacks enter the same domain
	match       *lockstep.Match
	trace       *recordedTrace
	now         func() int64
	joined      [roomSeatCount + 1]uint64 // immutable seat generation, no rejoin
	active      [roomSeatCount + 1]bool
	ever        map[uint64]int
	closed      bool
	samples     []frameSample
	state       gameState
	checkpoints [traceFrameCount + 1]gameState
	bulk        []byte
}

func newGameRoom(live nettransport.DatagramSender, reliable nettransport.ReliableSender, trace []byte, now func() int64) (*gameRoom, error) {
	if live == nil || reliable == nil || now == nil {
		return nil, errors.New("room needs both real send lanes and a shared monotonic clock")
	}
	pacer, paced := reliable.(nettransport.ReliablePacer)
	_, flushes := reliable.(nettransport.ReliableFlusher)
	if !paced || !pacer.PacesReliableToLink() || !flushes {
		return nil, errors.New("room requires a link-paced reliable sender with the real write barrier")
	}
	t, err := decodeGameTrace(trace)
	if err != nil {
		return nil, err
	}
	r := &gameRoom{trace: t, now: now, ever: make(map[uint64]int, roomSeatCount), samples: make([]frameSample, 0, traceFrameCount), bulk: make([]byte, gameSnapshotSize)}
	// Keep the old WLS1 provider's incompressible payload, not an artificial
	// zero-filled rescue. Data is immutable except in per-request copies.
	_, _ = rand.New(rand.NewSource(571930)).Read(r.bulk)
	players := make([]lockstep.PlayerID, roomSeatCount)
	for i := range players {
		players[i] = lockstep.PlayerID(i + 1)
	}
	lanes := observedLanes{nettransport.CompositeTransport{Datagrams: live, Reliable: reliable}}
	r.match, err = lockstep.NewMatch(lockstep.MatchConfig{
		Sequencer: lockstep.SequencerConfig{Players: players, MaxInputBytes: 8}, RedundancyDepth: gameDepth,
		Datagrams: lanes, Reliable: lanes, Snapshots: lockstep.SnapshotConfig{Provider: lockstep.SnapshotProviderFunc(r.snapshot)},
	})
	if err != nil {
		return nil, err
	}
	return r, nil
}
func validGameSeat(seat int) bool { return seat >= 1 && seat <= roomSeatCount }
func (r *gameRoom) attach(seat int, admission uint64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !validGameSeat(seat) || admission == 0 || r.joined[seat] != 0 || r.ever[admission] != 0 {
		return errors.New("closed room, invalid or repeated seat/admission")
	}
	id := nettransport.SessionID(admission)
	p := lockstep.PlayerID(seat)
	if err := r.match.Attach(p, id); err != nil {
		return err
	}
	// Same normal initial catch-up as the old fixture, even though all seats
	// now join before the first Tick. Usually frame 1 is a real reliable page.
	if err := r.match.StartCatchup(p, 1); err != nil {
		r.match.DetachSession(p, id)
		return err
	}
	r.joined[seat], r.ever[admission], r.active[seat] = admission, seat, true
	return nil
}
func (r *gameRoom) detach(seat int, admission uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !validGameSeat(seat) || !r.active[seat] || r.joined[seat] != admission {
		return false
	}
	if !r.match.DetachSession(lockstep.PlayerID(seat), nettransport.SessionID(admission)) {
		return false
	}
	r.active[seat] = false
	return true
}
func (r *gameRoom) command(seat int, admission uint64, payload []byte) error {
	c, err := lockstep.DecodeCommand(payload)
	if err != nil {
		return err
	}
	if c.Operation != lockstep.OpCatchup || c.Frame > traceFrameCount {
		return errors.New("only ordinary C8 catch-up requests within this trace are admitted")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !validGameSeat(seat) || !r.active[seat] || r.joined[seat] != admission {
		return lockstep.ErrPlayerDetached
	}
	return r.match.HandleCommand(nettransport.SessionID(admission), c)
}

// tick without a wall schedule is used by in-memory owner tests only. The
// real-time parent uses tickAt with the fixed ready+25ms+(n-1)*50ms target.
func (r *gameRoom) tick(ctx context.Context) error { return r.tickAt(ctx, 0) }
func (r *gameRoom) tickAt(ctx context.Context, targetNS int64) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if r.closed || len(r.ever) != roomSeatCount {
		return errors.New("one fixed match requires 100 distinct attached admissions before opening")
	}
	id := r.match.NextFrame()
	if id == 0 || id > traceFrameCount || int(id) != len(r.samples)+1 {
		return errors.New("trace exhausted or capture not contiguous")
	}
	if id == 1 {
		for i := 1; i <= roomSeatCount; i++ {
			if !r.active[i] {
				return fmt.Errorf("seat %d left before opening", i)
			}
		}
	}
	ops := r.trace[id-1]
	for _, op := range ops {
		var b [8]byte
		binary.BigEndian.PutUint64(b[:], uint64(op.seq))
		f, err := r.match.SubmitInput(lockstep.PlayerID(op.player), id, b[:])
		if err != nil {
			return err
		}
		if f != id {
			return fmt.Errorf("Match folded input to frame %d, expected %d", f, id)
		}
	}
	o := &cutObservation{now: r.now}
	ctx = context.WithValue(ctx, cutKey{}, o)
	before := r.now()
	// Reject already missed slots BEFORE the real commit, after all submits,
	// not by turning late commits into nominally on-time observations.
	if targetNS != 0 && (targetNS < 0 || before < targetNS || before-targetNS >= int64(50*time.Millisecond)) {
		return fmt.Errorf("frame %d outside 50ms slot: target_ns=%d before_tick_ns=%d; not committed", id, targetNS, before)
	}
	f, tickErr := r.match.Tick(ctx)
	o.mark("tick_return_no_offer_yet")
	// A send failure does not roll back the commit. Preserve the actual row
	// when history proves it and propagate the send error independently.
	history := r.match.History()
	page := history.ReadRange(id, 1)
	if history.Latest() != id || len(page) != 1 || page[0].ID != id || f.ID != id {
		return errors.Join(tickErr, fmt.Errorf("no matching Match return/history for %d", id))
	}
	actual := page[0]
	hash := digestFrame(actual)
	offers := o.offers
	row := frameSample{Frame: int(id), Ops: len(actual.Inputs), Hash: hash, NS: o.ns, TargetNS: targetNS, BeforeTickNS: before, ObservedAt: o.point, LiveOffers: &offers, LiveConflict: o.conflict}
	var frameErr error
	if offers != 0 {
		sum := sha256.Sum256(o.firstPacket)
		row.LiveSHA256 = hex.EncodeToString(sum[:])
		row.LiveBytes = len(o.firstPacket)
		start := max(1, int(id)-gameDepth+1)
		model := lockstep.EncodeBroadcast(history.ReadRange(lockstep.FrameID(start), gameDepth))
		if o.conflict || !bytes.Equal(o.firstPacket, model) {
			frameErr = fmt.Errorf("live offers do not agree with real depth-%d history at frame %d", gameDepth, id)
		}
	}
	r.samples = append(r.samples, row)
	if frameErr != nil {
		return errors.Join(tickErr, frameErr)
	}
	if before <= 0 || o.ns < before || (len(r.samples) > 1 && before < r.samples[len(r.samples)-2].NS) {
		return errors.Join(tickErr, errors.New("nonmonotonic authority observation"))
	}
	if digestFrame(f) != hash || len(ops) != len(actual.Inputs) {
		return errors.Join(tickErr, fmt.Errorf("Match returned different frame/content count at %d", id))
	}
	for i, op := range ops {
		input := actual.Inputs[i]
		if input.Player != lockstep.PlayerID(op.player) || len(input.Payload) != 8 || binary.BigEndian.Uint64(input.Payload) != uint64(op.seq) {
			return errors.Join(tickErr, fmt.Errorf("committed content differs from trace at %d op %d", id, i))
		}
	}
	if err := r.state.consume(actual); err != nil {
		return errors.Join(tickErr, err)
	}
	r.checkpoints[id] = r.state
	if onlyDeliveryErrors(tickErr) {
		return &committedTickError{Frame: id, err: tickErr}
	}
	return tickErr
}
func (r *gameRoom) authority() []frameSample {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.samples)
}
func (r *gameRoom) close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.closed = true
		r.match.Close()
	}
}
func (r *gameRoom) snapshot(ctx context.Context, req lockstep.SnapshotRequest) (lockstep.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return lockstep.Snapshot{}, err
	}
	r.mu.Lock()
	if r.closed || req.MinFrame > req.MaxFrame || req.MaxFrame > r.state.frame {
		r.mu.Unlock()
		return lockstep.Snapshot{}, lockstep.ErrSnapshotUnavailable
	}
	s := r.checkpoints[req.MaxFrame]
	r.mu.Unlock()
	data := bytes.Clone(r.bulk)
	s.writeHeader(data)
	if err := ctx.Err(); err != nil {
		return lockstep.Snapshot{}, err
	}
	return lockstep.Snapshot{Frame: s.frame, Data: data, HasStateHash: true, StateHash: gameHeaderHash(data)}, nil
}
