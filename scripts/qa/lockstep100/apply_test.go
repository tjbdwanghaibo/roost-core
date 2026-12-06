package lockstep100

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"sync"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/robot"
)

const (
	gameSnapshotSize = 1 << 20
	gameHeaderSize   = 12 + 8*roomSeatCount
)

// WLS1's actual game state is the last applied operation of every player
// (BE uint64) at this frame. Nobody's own receipt/echo advances it. Empty
// frames advance time but mutate no sequence. Each player process seat has
// its OWN state; neither expected inputs nor server rows are accessible here.
type gameState struct {
	frame lockstep.FrameID
	seq   [roomSeatCount]uint64
}

func (s *gameState) consume(f lockstep.Frame) error {
	if f.ID != s.frame+1 || f.ID > traceFrameCount {
		return fmt.Errorf("game: frame %d does not follow %d", f.ID, s.frame)
	}
	// Validate completely before changing business state. Never rearrange,
	// strip duplicates or normalize a frame to make its fingerprint fit.
	var prev lockstep.PlayerID
	for _, in := range f.Inputs {
		if in.Player <= prev || in.Player > roomSeatCount || len(in.Payload) != 8 {
			return fmt.Errorf("game: malformed operation at frame %d", f.ID)
		}
		n := binary.BigEndian.Uint64(in.Payload)
		if n <= s.seq[in.Player-1] || n > 200 {
			return fmt.Errorf("game: invalid player %d sequence %d at %d", in.Player, n, f.ID)
		}
		prev = in.Player
	}
	for _, in := range f.Inputs {
		s.seq[in.Player-1] = binary.BigEndian.Uint64(in.Payload)
	}
	s.frame = f.ID
	return nil
}
func (s *gameState) writeHeader(b []byte) {
	copy(b, "WLS1")
	binary.BigEndian.PutUint32(b[4:], uint32(s.frame))
	binary.BigEndian.PutUint32(b[8:], roomSeatCount)
	for i, n := range s.seq {
		binary.BigEndian.PutUint64(b[12+8*i:], n)
	}
}
func gameHeaderHash(b []byte) uint64 {
	h := fnv.New64a()
	_, _ = h.Write(b[:gameHeaderSize])
	return h.Sum64()
}
func (s *gameState) restore(img lockstep.ReceivedSnapshot) (uint64, error) {
	if len(img.Data) != gameSnapshotSize || string(img.Data[:4]) != "WLS1" || img.Frame > traceFrameCount || binary.BigEndian.Uint32(img.Data[4:]) != uint32(img.Frame) || binary.BigEndian.Uint32(img.Data[8:]) != roomSeatCount || !img.HasStateHash {
		return 0, errors.New("invalid room WLS1 snapshot header")
	}
	h := gameHeaderHash(img.Data)
	if h != img.StateHash {
		return 0, &lockstep.SnapshotMismatchError{Frame: img.Frame, Want: img.StateHash, Got: h}
	}
	tmp := gameState{frame: img.Frame}
	for i := range tmp.seq {
		v := binary.BigEndian.Uint64(img.Data[12+8*i:])
		if v > 200 {
			return 0, errors.New("out-of-range WLS1 sequence")
		}
		tmp.seq[i] = v
	}
	*s = tmp
	return h, nil
}

type gameSeat struct {
	mu          sync.Mutex // one dispatch owner at a time; copies taken for evidence
	seat        int
	now         func() int64
	sendCommand func([]byte) error
	bot         *robot.LockstepBot
	state       gameState
	// Owned by a SINGLE synchronous LockstepBot.apply invocation, not by
	// any second assembler or mirror decoder. Never persisted as a row in
	// Simulate: a failed consumer must not be counted as applied.
	inApply        lockstep.Frame
	releaseLane    string
	productApplies uint64
	lastNS         int64
	captureErr     error
	applied        []frameSample
	installed      []snapshotSample
}

func newGameSeat(seat int, sendCommand func([]byte) error, now func() int64) (*gameSeat, error) {
	if !validGameSeat(seat) || sendCommand == nil || now == nil {
		return nil, errors.New("invalid game seat, uplink or monotonic clock")
	}
	s := &gameSeat{seat: seat, now: now, sendCommand: sendCommand, applied: make([]frameSample, 0, traceFrameCount), installed: make([]snapshotSample, 0)}
	b, err := robot.NewLockstepBot(robot.LockstepBotConfig{Player: lockstep.PlayerID(seat), Sink: s,
		// Historically there were no periodic hash-report messages in this
		// workload. Fixed trace is 320 frames; receipt workload is separate.
		KeyframeInterval: traceFrameCount + 1, Simulate: s.simulate, Input: s.afterApply, Restore: s.state.restore,
	})
	if err != nil {
		return nil, err
	}
	s.bot = b
	return s, nil
}
func (s *gameSeat) simulate(f lockstep.Frame) error {
	if s.captureErr != nil {
		return s.captureErr
	}
	if s.inApply.ID != 0 {
		return errors.New("previous product Apply has no completion")
	}
	if err := s.state.consume(f); err != nil {
		return err
	}
	s.inApply = f
	return nil
}
func (s *gameSeat) stamp() int64 {
	ns := s.now()
	if (ns <= 0 || ns < s.lastNS) && s.captureErr == nil {
		s.captureErr = errors.New("nonmonotonic player observation")
	}
	s.lastNS = ns
	return ns
}

// Product ordering (robot/lockstep.go): assembler releases -> hasher.Fold ->
// Simulate succeeds -> Stats().FramesApplied++ -> Input(frame+1). This is
// the first public POST-success callback on every applied frame, even in a
// multi-frame page. It has the exact frame that the product fed Simulate.
// Returning nil is the supported no-input action. No client ACK, fabricated
// HandleFrames call, shadow assembly or reference to the frozen trace.
func (s *gameSeat) afterApply(next lockstep.FrameID) []byte {
	f := s.inApply
	s.inApply = lockstep.Frame{}
	if f.ID == 0 || f.ID+1 != next || s.state.frame != f.ID || s.bot.Stats().FramesApplied != s.productApplies+1 {
		s.captureErr = errors.New("room post-apply did not match product FramesApplied")
		return nil
	}
	s.productApplies++
	ns := s.stamp()
	s.applied = append(s.applied, frameSample{Frame: int(f.ID), NS: ns, Hash: digestFrame(f), Ops: len(f.Inputs), ReleaseLane: s.releaseLane})
	return nil
}

// receivePush gets the actual validated push route from this seat's own
// network reader. C7 bytes alone do not tell a live broadcast from a page.
func (s *gameSeat) receivePush(payload []byte, reliable bool) error {
	if reliable {
		return s.receiveLane(payload, "reliable")
	}
	return s.receiveLane(payload, "live")
}
func (s *gameSeat) receive(payload []byte) error { return s.receiveLane(payload, "") }
func (s *gameSeat) receiveLane(payload []byte, lane string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseLane = lane
	if s.captureErr != nil {
		return s.captureErr
	}
	before := s.bot.Stats()
	err := s.bot.HandleBroadcast(payload)
	after := s.bot.Stats()
	if after.SnapshotsRestored != before.SnapshotsRestored {
		// Only after product Restore, state-hash validation AND ResumeAfterSnapshot.
		// No applied row for skipped frames, even when state.frame jumps ahead.
		if err != nil || after.SnapshotsRestored != before.SnapshotsRestored+1 || s.bot.Next() != s.state.frame+1 {
			s.captureErr = errors.New("inconsistent product snapshot installation")
		} else {
			s.installed = append(s.installed, snapshotSample{Frame: int(s.state.frame), NS: s.stamp()})
		}
	}
	if after.FramesApplied != s.productApplies || s.inApply.ID != 0 {
		s.captureErr = errors.New("incomplete post-apply capture")
	}
	return errors.Join(err, s.captureErr)
}
func (s *gameSeat) samples() ([]frameSample, []snapshotSample) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.applied), slices.Clone(s.installed)
}
func (s *gameSeat) stats() robot.LockstepBotStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bot.Stats()
}
func (s *gameSeat) RequestCatchup(from lockstep.FrameID) error {
	b, err := lockstep.EncodeCommand(lockstep.Command{Operation: lockstep.OpCatchup, Frame: from})
	if err != nil {
		return err
	}
	return s.sendCommand(b)
}
func (s *gameSeat) SubmitInput(lockstep.FrameID, []byte) error {
	return errors.New("post-apply observer cannot emit an input or delivery ACK")
}
func (s *gameSeat) ReportHash(lockstep.FrameID, uint64) error {
	return errors.New("unexpected keyframe report outside fixed measurement")
}
