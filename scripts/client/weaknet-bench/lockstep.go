package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/fnv"
	"math/rand"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/lockstep"
	"github.com/tjbdwanghaibo/roost-core/framework/sync/nettransport"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
)

const lockstepSnapshotHeader = 12

type lockstepBinding struct {
	player  int
	session string
}

type lockstepSnapshotWrite struct {
	transfer uint64
	total    int
	frame    lockstep.FrameID
	complete bool
}

// Match 的 owner 操作由 mu 串行化。可靠发送和取快照仍由 Match 自己的后台
// goroutine 驱动；resolver 使用独立并发映射，不能反过来获取 owner 锁。
type lockstepScenario struct {
	mu                                                                   sync.Mutex
	cfg                                                                  scenarioConfig
	match                                                                *lockstep.Match
	joined                                                               []nettransport.SessionID
	bindings                                                             sync.Map // nettransport.SessionID -> lockstepBinding
	owners                                                               sync.Map // string SessionID -> int player
	pending, applied                                                     []uint64
	checkpoints                                                          map[lockstep.FrameID][]uint64
	bulk                                                                 []byte
	closed                                                               bool
	received, submitted, discarded, appliedCount, snapshotRequests       uint64
	sendMu                                                               sync.Mutex
	snapshotWrites                                                       map[string]lockstepSnapshotWrite
	queued, sendErrors, snapshotChunks, snapshotSentBytes, snapshotsSent atomic.Uint64
}

func newLockstepScenario(cfg scenarioConfig) (scenario, error) {
	if cfg.Players < 1 || cfg.Players > lockstep.MaxFrameInputs || cfg.Period <= 0 || cfg.Runtime == nil {
		return nil, errors.New("lockstep benchmark requires valid players, period and TCP runtime")
	}
	header := lockstepSnapshotHeader + cfg.Players*8
	if cfg.SnapshotBytes < 0 || cfg.SnapshotBytes > lockstep.DefaultMaxSnapshotBytes ||
		(cfg.SnapshotBytes != 0 && cfg.SnapshotBytes < header) {
		return nil, fmt.Errorf("lockstep snapshot size must be 0 or %d..%d", header, lockstep.DefaultMaxSnapshotBytes)
	}
	s := &lockstepScenario{
		cfg: cfg, joined: make([]nettransport.SessionID, cfg.Players+1),
		pending: make([]uint64, cfg.Players+1), applied: make([]uint64, cfg.Players+1),
		checkpoints:    make(map[lockstep.FrameID][]uint64),
		snapshotWrites: make(map[string]lockstepSnapshotWrite),
	}
	s.checkpoints[0] = append([]uint64(nil), s.applied...)
	resolve := func(id nettransport.SessionID) (string, bool) {
		value, ok := s.bindings.Load(id)
		if !ok {
			return "", false
		}
		return value.(lockstepBinding).session, true
	}
	// 实时帧只准入；可靠帧/快照必须用正式 Written 路径等待链路写出。
	live, err := lockstep.NewTCPSenderWithFlush(stateMessage, 0, resolve, s.push, s.pushWritten, s.cfg.Runtime.FlushLockstepSessionWritten)
	if err != nil {
		return nil, err
	}
	reliable, err := lockstep.NewTCPSenderWithFlush(snapshotDataMessage, 0, resolve, s.push, s.pushWritten, s.cfg.Runtime.FlushLockstepSessionWritten)
	if err != nil {
		return nil, err
	}
	players := make([]lockstep.PlayerID, cfg.Players)
	for i := range players {
		players[i] = lockstep.PlayerID(i + 1)
	}
	config := lockstep.MatchConfig{
		Sequencer: lockstep.SequencerConfig{Players: players, MaxInputBytes: 8},
		Datagrams: live, Reliable: reliable,
	}
	if cfg.SnapshotBytes != 0 {
		s.bulk = make([]byte, cfg.SnapshotBytes)
		// 固定种子的非零 bulk 状态；不在每个 tick 复制 1/4MiB，也不压缩填充。
		_, _ = rand.New(rand.NewSource(571930)).Read(s.bulk)
		config.Snapshots.Provider = lockstep.SnapshotProviderFunc(s.snapshot)
		if cfg.SnapshotDownload {
			config.Snapshots.DownloadSender, err = lockstep.NewTCPSenderWithFlush(snapshotDownloadMessage, 0, resolve, s.push, s.pushWritten, s.cfg.Runtime.FlushLockstepSessionWritten)
			if err != nil {
				return nil, err
			}
		}
	}
	s.match, err = lockstep.NewMatch(config)
	if err != nil {
		return nil, err
	}
	if ls5LedgerEnabled && cfg.ls5 != nil {
		cfg.ls5.created(config)
	}
	return s, nil
}

func (s *lockstepScenario) record(event string, player int, sequence uint64) {
	if s.cfg.Record != nil {
		s.cfg.Record(event, player, sequence, time.Now())
	}
}

func (s *lockstepScenario) validPlayer(player int) bool {
	return player > 0 && player <= s.cfg.Players
}

func (s *lockstepScenario) Join(ctx context.Context, player int, session gateway.ConnectionSession) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return lockstep.ErrMatchClosed
	}
	if !s.validPlayer(player) || session == nil || session.Admission() == 0 || session.Principal().SessionID == "" {
		return errors.New("invalid lockstep benchmark join")
	}
	id := nettransport.SessionID(session.Admission())
	if old := s.joined[player]; old != 0 {
		if old == id {
			return nil
		}
		return errors.New("benchmark seat already joined; reconnect is not part of the transport run")
	}
	if err := s.match.Attach(lockstep.PlayerID(player), id); err != nil {
		return err
	}
	binding := lockstepBinding{player: player, session: session.Principal().SessionID}
	s.bindings.Store(id, binding)
	s.owners.Store(binding.session, player)
	s.joined[player] = id
	// 连接建成前已经切出的少量帧走正式追帧，assembler 始终从帧 1 开始。
	return s.match.StartCatchup(lockstep.PlayerID(player), 1)
}

func (s *lockstepScenario) Input(ctx context.Context, player int, sequence uint64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return lockstep.ErrMatchClosed
	}
	if !s.validPlayer(player) || s.joined[player] == 0 || sequence == 0 {
		return errors.New("invalid lockstep benchmark input")
	}
	s.received++
	var payload [8]byte
	binary.BigEndian.PutUint64(payload[:], sequence)
	// 网络送达后才指定下一帧，测传输延迟，不把客户端 lead 策略混进结果。
	if _, err := s.match.SubmitInput(lockstep.PlayerID(player), s.match.NextFrame(), payload[:]); err != nil {
		return err
	}
	s.submitted++
	if s.pending[player] != 0 {
		// 正式 Sequencer 对同席同帧保留第一份。后到输入虽然 ACK 成功，
		// 不会进入该帧，必须单独计数，不能按最高序号补算“全部处理”。
		s.discarded++
		s.record("input_not_selected", player, sequence)
	} else {
		s.pending[player] = sequence
	}
	s.record("input_accepted", player, sequence)
	return nil
}

func (s *lockstepScenario) Tick(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return lockstep.ErrMatchClosed
	}
	var cutNS int64
	if ls5LedgerEnabled && s.cfg.ls5 != nil {
		cutNS = s.cfg.ls5.beforeTick()
	}
	frame, err := s.match.Tick(ctx)
	if frame.ID == 0 {
		return err
	}
	if ls5LedgerEnabled && s.cfg.ls5 != nil {
		s.cfg.ls5.commit(frame, cutNS)
	}
	// Tick 可能已经切帧但广播失败；以真实返回帧记录提交事实，保留发送错误。
	for _, input := range frame.Inputs {
		if len(input.Payload) != 8 {
			return errors.Join(err, errors.New("lockstep benchmark input payload is not uint64"))
		}
		player := int(input.Player)
		sequence := binary.BigEndian.Uint64(input.Payload)
		s.applied[player] = sequence
		s.appliedCount++
		s.record("input_applied", player, sequence)
	}
	clear(s.pending)
	s.checkpoints[frame.ID] = append([]uint64(nil), s.applied...)
	if frame.ID >= lockstep.FrameID(lockstep.DefaultHistoryRetainFrames) {
		delete(s.checkpoints, frame.ID-lockstep.FrameID(lockstep.DefaultHistoryRetainFrames))
	}
	s.record("commit", 0, uint64(frame.ID))
	return err
}

func (s *lockstepScenario) Snapshot(ctx context.Context, player int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return lockstep.ErrMatchClosed
	}
	if !s.validPlayer(player) {
		return errors.New("invalid lockstep snapshot player")
	}
	var err error
	if s.cfg.SnapshotDownload {
		err = s.match.StartSnapshotDownload(lockstep.PlayerID(player))
	} else {
		err = s.match.StartSnapshot(lockstep.PlayerID(player))
	}
	if err != nil {
		return err
	}
	s.snapshotRequests++
	s.record("snapshot_started", player, uint64(s.match.NextFrame()-1))
	return nil
}

func (s *lockstepScenario) snapshot(ctx context.Context, request lockstep.SnapshotRequest) (lockstep.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return lockstep.Snapshot{}, err
	}
	s.mu.Lock()
	state, ok := s.checkpoints[request.MaxFrame]
	if ok {
		state = append([]uint64(nil), state...)
	}
	s.mu.Unlock()
	if !ok || request.MinFrame > request.MaxFrame {
		return lockstep.Snapshot{}, lockstep.ErrSnapshotUnavailable
	}
	data := append([]byte(nil), s.bulk...)
	copy(data, "WLS1")
	binary.BigEndian.PutUint32(data[4:8], uint32(request.MaxFrame))
	binary.BigEndian.PutUint32(data[8:12], uint32(s.cfg.Players))
	for player := 1; player <= s.cfg.Players; player++ {
		binary.BigEndian.PutUint64(data[lockstepSnapshotHeader+(player-1)*8:], state[player])
	}
	if err := ctx.Err(); err != nil {
		return lockstep.Snapshot{}, err
	}
	return lockstep.Snapshot{Frame: request.MaxFrame, Data: data,
		HasStateHash: true, StateHash: lockstepStateHash(data[:lockstepSnapshotHeader+s.cfg.Players*8])}, nil
}

func lockstepStateHash(data []byte) uint64 {
	hash := fnv.New64a()
	_, _ = hash.Write(data)
	return hash.Sum64()
}

func (s *lockstepScenario) owner(session string) int {
	value, ok := s.owners.Load(session)
	if !ok {
		return 0
	}
	return value.(int)
}

func (s *lockstepScenario) push(ctx context.Context, session string, message uint32, payload []byte) error {
	err := s.cfg.Runtime.PushLockstepSession(ctx, session, message, payload)
	if err != nil {
		s.sendErrors.Add(1)
		return err
	}
	s.recordFrames(session, payload)
	return nil
}

func (s *lockstepScenario) recordFrames(session string, payload []byte) {
	frames, err := lockstep.DecodeBroadcast(payload)
	if err == nil && len(frames) != 0 {
		s.queued.Add(1)
		s.record("frame_queued", s.owner(session), uint64(frames[len(frames)-1].ID))
	}
}

func (s *lockstepScenario) pushWritten(ctx context.Context, session string, message uint32, payload []byte) error {
	err := s.cfg.Runtime.PushLockstepSessionWritten(ctx, session, message, payload)
	if err != nil {
		s.sendErrors.Add(1)
		return err
	}
	if !lockstep.IsSnapshotChunk(payload) {
		s.recordFrames(session, payload)
		return nil
	}
	chunk, err := lockstep.DecodeSnapshotChunk(payload, lockstep.DefaultMaxSnapshotBytes)
	if err != nil {
		return err
	}
	s.snapshotChunks.Add(1)
	s.snapshotSentBytes.Add(uint64(len(chunk.Data)))
	s.sendMu.Lock()
	progress := s.snapshotWrites[session]
	if chunk.First && progress.transfer != chunk.Transfer {
		progress = lockstepSnapshotWrite{transfer: chunk.Transfer, total: chunk.Total, frame: chunk.Frame}
	}
	completed := !progress.complete && progress.transfer == chunk.Transfer && chunk.Offset+len(chunk.Data) == progress.total
	if completed {
		progress.complete = true
	}
	s.snapshotWrites[session] = progress
	s.sendMu.Unlock()
	if completed {
		s.snapshotsSent.Add(1)
		s.record("snapshot_sent", s.owner(session), uint64(progress.frame))
	}
	return nil
}

func (s *lockstepScenario) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.match.Close()
	}
	return nil
}

func (s *lockstepScenario) Details() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending := 0
	for _, sequence := range s.pending {
		if sequence != 0 {
			pending++
		}
	}
	return map[string]any{
		"implementation": "lockstep.Match/TCPSender/FrameAssembler/SnapshotReceiver",
		"input_policy":   "server_next_frame_first_input_per_player", "players": s.cfg.Players,
		"period_ms": float64(s.cfg.Period) / float64(time.Millisecond), "snapshot_bytes": s.cfg.SnapshotBytes,
		"snapshot_chunk_bytes":          lockstep.DefaultSnapshotChunkBytes,
		"snapshot_paced_bytes_per_tick": lockstep.DefaultSnapshotBytesPerTick,
		"catchup_send_timeout_ms":       lockstep.DefaultCatchupSendTimeout.Milliseconds(),
		"catchup_send_wait_ms":          lockstep.DefaultCatchupSendWait.Milliseconds(),
		"history_retain_frames":         lockstep.DefaultHistoryRetainFrames,
		"inputs_received":               s.received, "inputs_submitted": s.submitted,
		"inputs_applied": s.appliedCount, "inputs_not_selected": s.discarded, "inputs_pending": pending,
		"frame_packets_queued": s.queued.Load(), "send_errors": s.sendErrors.Load(),
		"snapshot_requests": s.snapshotRequests, "snapshot_chunks_written": s.snapshotChunks.Load(),
		"snapshot_bytes_written": s.snapshotSentBytes.Load(), "snapshots_sent": s.snapshotsSent.Load(),
	}
}

type lockstepObserver struct {
	ls5         *ls5Consumer
	waitingLive bool
	player      int
	assembler   *lockstep.FrameAssembler
	lastInput   uint64
	download    *lockstep.SnapshotReceiver
}

func newLockstepObserver(player int) (observer, error) {
	if player < 1 || player > lockstep.MaxFrameInputs {
		return nil, errors.New("invalid lockstep observer player")
	}
	// Receive 内部使用真正的 SnapshotReceiver；保留其默认 4MiB 接收上限。
	return &lockstepObserver{player: player, assembler: lockstep.NewFrameAssembler(0), download: lockstep.NewSnapshotReceiver(0)}, nil
}

func (o *lockstepObserver) Observe(packet *wire.Packet) (observed, error) {
	if packet == nil || (packet.MsgID != stateMessage && packet.MsgID != snapshotDataMessage && packet.MsgID != snapshotDownloadMessage) {
		return observed{}, nil
	}
	if (wire.Header{Flags: packet.Flags}).Kind() != wire.PayloadLockstep {
		return observed{}, errors.New("lockstep state has wrong payload kind")
	}
	if packet.MsgID == snapshotDownloadMessage {
		if lockstep.IsCatchupNotice(packet.Payload) {
			notice, err := lockstep.DecodeCatchupUnservable(packet.Payload)
			if err != nil {
				return observed{}, err
			}
			return observed{}, notice
		}
		image, err := o.download.Accept(packet.Payload)
		if err != nil || image == nil {
			return observed{}, err
		}
		if err := o.validateSnapshot(image); err != nil {
			return observed{}, err
		}
		// 下载只核对完整检查点，不回退正在应用的帧号/输入，也不伪造一次收帧。
		return observed{SnapshotComplete: true, SnapshotBytes: len(image.Data)}, nil
	}
	delivery, err := o.assembler.Receive(packet.Payload)
	if err != nil {
		return observed{}, err
	}
	var result observed
	if image := delivery.Snapshot; image != nil {
		data := image.Data
		if err := o.validateSnapshot(image); err != nil {
			return observed{}, err
		}
		sequence := binary.BigEndian.Uint64(data[lockstepSnapshotHeader+(o.player-1)*8:])
		o.appendInput(&result, sequence)
		o.assembler.ResumeAfterSnapshot(image.Frame)
		o.waitingLive = true
		result.Frame, result.SnapshotComplete, result.SnapshotBytes = uint64(image.Frame), true, len(data)
	}
	for _, frame := range delivery.Frames {
		result.Frame = uint64(frame.ID)
		for _, input := range frame.Inputs {
			if int(input.Player) != o.player {
				continue
			}
			if len(input.Payload) != 8 {
				return observed{}, errors.New("invalid lockstep observed input")
			}
			o.appendInput(&result, binary.BigEndian.Uint64(input.Payload))
		}
	}
	if o.waitingLive && packet.MsgID == stateMessage && len(delivery.Frames) > 0 {
		result.RecoveryResumed = true
		o.waitingLive = false
	}
	if ls5LedgerEnabled && o.ls5 != nil {
		o.ls5.consumed(delivery, o.assembler)
	}
	return result, nil
}

func (o *lockstepObserver) validateSnapshot(image *lockstep.ReceivedSnapshot) error {
	data := image.Data
	if len(data) < lockstepSnapshotHeader || string(data[:4]) != "WLS1" || binary.BigEndian.Uint32(data[4:8]) != uint32(image.Frame) {
		return errors.New("invalid lockstep benchmark snapshot state")
	}
	players := int(binary.BigEndian.Uint32(data[8:12]))
	if players < o.player || players > lockstep.MaxFrameInputs || len(data) < lockstepSnapshotHeader+players*8 {
		return errors.New("invalid lockstep snapshot roster")
	}
	if !image.HasStateHash || image.StateHash != lockstepStateHash(data[:lockstepSnapshotHeader+players*8]) {
		return errors.New("lockstep snapshot state hash mismatch")
	}
	return nil
}

func (o *lockstepObserver) appendInput(result *observed, sequence uint64) {
	if sequence > o.lastInput {
		result.InputSequences = append(result.InputSequences, sequence)
		o.lastInput = sequence
	}
}
