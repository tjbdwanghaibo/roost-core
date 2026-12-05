package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/dualconn"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"google.golang.org/protobuf/encoding/protowire"
)

type event struct {
	Kind     string `json:"kind"`
	Player   int    `json:"player"`
	Sequence uint64 `json:"sequence"`
	NS       int64  `json:"ns"`
}
type serverRecorder struct {
	mode          string
	mu            sync.Mutex
	start         time.Time
	events        []event
	errors        []string
	joins, closes atomic.Int64
	trace         *gateway.TCPWriteTrace
	diagnostic    *serverDiagnostic
}

type serverRequestDiagnostic struct {
	NS                      int64
	Player                  int
	Connection              string
	MessageID, WireSequence uint32
	BusinessSequence        uint64
	PayloadBytes            int
}
type serverWriteDiagnostic struct {
	NS, AttemptStartedNS int64
	gateway.TCPWriteEvent
}
type serverDiagnostic struct {
	Clock, ByteSemantics                             string
	StartedUnixNS                                    int64
	CaptureEndNS                                     int64
	Requests                                         []serverRequestDiagnostic
	Writes                                           []serverWriteDiagnostic
	TraceOverwritten, DroppedRequests, DroppedWrites uint64
	Connections                                      []serverConnectionSample
	Closed                                           []serverConnectionSample
	DroppedConnectionSamples                         uint64
}
type serverConnectionSample struct {
	NS          int64
	Connections []gateway.TCPConnectionDiagnostic
}

func (r *serverRecorder) sampleConnections(server *gateway.TCPServer) bool {
	state := server.ConnectionDiagnostics()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.diagnostic == nil || r.diagnostic.CaptureEndNS != 0 {
		return false
	}
	if len(r.diagnostic.Connections) < 4096 {
		r.diagnostic.Connections = append(r.diagnostic.Connections, serverConnectionSample{NS: time.Since(r.start).Nanoseconds(), Connections: state})
	} else {
		r.diagnostic.DroppedConnectionSamples++
	}
	return true
}

func (r *serverRecorder) requestDiagnostic(session gateway.Session, id, sequence uint32, payload []byte) {
	if r.diagnostic == nil {
		return
	}
	e := serverRequestDiagnostic{NS: time.Since(r.start).Nanoseconds(), Player: int(session.Principal().PlayerID), MessageID: id, WireSequence: sequence, PayloadBytes: len(payload)}
	if connection, ok := session.(gateway.ConnectionSession); ok {
		e.Connection = connection.ConnectionID()
	}
	if id == inputMessage {
		e.BusinessSequence, _ = parseInput(payload)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.diagnostic.Requests) < 65536 {
		r.diagnostic.Requests = append(r.diagnostic.Requests, e)
	} else {
		r.diagnostic.DroppedRequests++
	}
}

// snapshot 调用时已持有 r.mu。Drain 留存已完成尝试；进行中的写由连接采样显示。
func (r *serverRecorder) diagnosticSnapshot() *serverDiagnostic {
	if r.diagnostic == nil {
		return nil
	}
	events, overwritten := r.trace.Drain()
	r.diagnostic.TraceOverwritten = overwritten
	for _, event := range events {
		ns := event.CompletedAt.Sub(r.start).Nanoseconds()
		if len(r.diagnostic.Writes) < 131072 {
			r.diagnostic.Writes = append(r.diagnostic.Writes, serverWriteDiagnostic{NS: ns, AttemptStartedNS: ns - int64(event.Duration), TCPWriteEvent: event})
		} else {
			r.diagnostic.DroppedWrites++
		}
	}
	copy := *r.diagnostic
	copy.Requests = append([]serverRequestDiagnostic(nil), copy.Requests...)
	copy.Writes = append([]serverWriteDiagnostic(nil), copy.Writes...)
	copy.Connections = append([]serverConnectionSample(nil), copy.Connections...)
	copy.Closed = append([]serverConnectionSample(nil), copy.Closed...)
	return &copy
}

func (r *serverRecorder) record(kind string, p int, seq uint64, at time.Time) {
	r.mu.Lock()
	r.events = append(r.events, event{kind, p, seq, at.Sub(r.start).Nanoseconds()})
	r.mu.Unlock()
}
func (r *serverRecorder) failure(err error) {
	if err != nil {
		r.mu.Lock()
		if len(r.errors) < 100 {
			r.errors = append(r.errors, err.Error())
		}
		r.mu.Unlock()
	}
}
func (r *serverRecorder) snapshot(details map[string]any) any {
	return r.snapshotWithClock(details, nil)
}

func (r *serverRecorder) snapshotWithClock(details map[string]any, clock *rollingFrameClock) any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return struct {
		BenchmarkSchema   string `json:"benchmark_schema"`
		TransportContract string `json:"transport_contract"`
		Joins, Closes     int64
		Events            []event
		Errors            []string
		Details           map[string]any
		Diagnostic        *serverDiagnostic  `json:",omitempty"`
		FrameClock        *rollingFrameClock `json:"frame_clock,omitempty"`
	}{benchmarkSchema, transportContract(r.mode), r.joins.Load(), r.closes.Load(), append([]event(nil), r.events...), append([]string(nil), r.errors...), details, r.diagnosticSnapshot(), clock}
}

type benchHandshake struct {
	s scenario
	r *serverRecorder
}

func (h benchHandshake) BeforeACK(_ context.Context, session gateway.ConnectionSession, _ string) error {
	// TCP takeover of an authenticated Hybrid session does not change its negotiated mode.
	s, ok := session.(interface {
		Diagnostic() gateway.TCPConnectionDiagnostic
	})
	if !ok {
		return errors.New("missing benchmark transport observation")
	}
	stats := s.Diagnostic().Dual
	switch h.r.mode {
	case "hybrid":
		if !negotiatedRD05(stats) {
			return errors.New("current KCP bench requires negotiated RD05")
		}
	case "tcp":
		if stats != nil {
			return errors.New("expected plain TCP")
		}
	default:
		return errors.New("unknown benchmark transport")
	}
	return nil
}
func (h benchHandshake) AfterACK(ctx context.Context, s gateway.ConnectionSession) error {
	if err := h.s.Join(ctx, int(s.Principal().PlayerID), s); err != nil {
		h.r.failure(err)
		return err
	}
	h.r.joins.Add(1)
	h.r.record("joined", int(s.Principal().PlayerID), s.Generation(), time.Now())
	return nil
}
func (h benchHandshake) Closed(s gateway.ConnectionSession) {
	h.r.closes.Add(1)
	h.r.record("closed", int(s.Principal().PlayerID), s.Generation(), time.Now())
	if h.r.diagnostic != nil {
		if source, ok := s.(interface {
			Diagnostic() gateway.TCPConnectionDiagnostic
		}); ok {
			state := source.Diagnostic()
			h.r.mu.Lock()
			if len(h.r.diagnostic.Closed) < 4096 {
				h.r.diagnostic.Closed = append(h.r.diagnostic.Closed, serverConnectionSample{NS: time.Since(h.r.start).Nanoseconds(), Connections: []gateway.TCPConnectionDiagnostic{state}})
			} else {
				h.r.diagnostic.DroppedConnectionSamples++
			}
			h.r.mu.Unlock()
		}
	}
}
func inputPayload(seq uint64) []byte {
	b := protowire.AppendTag(nil, 1, protowire.Fixed64Type)
	return protowire.AppendFixed64(b, seq)
}
func parseInput(b []byte) (uint64, error) {
	n, t, k := protowire.ConsumeTag(b)
	if k < 0 || n != 1 || t != protowire.Fixed64Type {
		return 0, errors.New("invalid input PB")
	}
	v, j := protowire.ConsumeFixed64(b[k:])
	if j < 0 || k+j != len(b) || v == 0 {
		return 0, errors.New("invalid input sequence")
	}
	return v, nil
}
func runServer(ctx context.Context, o options) (returnErr error) {
	if err := currentWorkload(o); err != nil {
		return err
	}
	private, public, err := dualconn.GenerateKey()
	if err != nil {
		return err
	}
	if o.Ticket == "" {
		var b [16]byte
		if _, err = rand.Read(b[:]); err != nil {
			return err
		}
		o.Ticket = hex.EncodeToString(b[:])
	}
	cfg := gateway.DefaultTCPConfig()
	cfg.Addr = net.JoinHostPort(o.Host, "0")
	cfg.Enabled = true
	cfg.Dual = gateway.DualConfig{Addr: net.JoinHostPort(o.Host, "0"), PrivateKey: private, Diagnostics: o.Diagnostic}
	rt := gateway.NewTCPRuntime(func(_ uint32, value any) ([]byte, error) {
		data, ok := value.([]byte)
		if !ok {
			return nil, errors.New("benchmark encoder expects encoded PB bytes")
		}
		return data, nil
	}, cfg.LoginTimeout)
	records := &serverRecorder{start: time.Now(), mode: o.Mode}
	if o.Diagnostic {
		cfg.WriteTrace, err = gateway.NewTCPWriteTrace(131072)
		if err != nil {
			return err
		}
		records.trace = cfg.WriteTrace
		records.diagnostic = &serverDiagnostic{StartedUnixNS: records.start.UnixNano(),
			Clock:         "server local monotonic elapsed NS; TCPWriteEvent.At is server wall-clock UnixNS for log correlation only, do not subtract wall or client clocks",
			ByteSemantics: "TCPWriteTrace counts logical net.Conn write completion: plain TCP socket bytes; Dual reliable-session admission, not physical transport ACK"}
	}
	scfg := scenarioConfig{SingleRoomStudy: o.SingleRoomStudy, Players: o.Players, SnapshotBytes: o.SnapshotBytes, SnapshotDownload: o.SnapshotDownload, Period: 50 * time.Millisecond, Runtime: rt, Record: records.record}
	var frameClock *rollingFrameClock
	if ls5LedgerEnabled && scfg.SingleRoomStudy && o.Scenario == "lockstep" {
		frameClock, err = readRollingFrameClock(monotonicOrigin(records.start))
		if err != nil {
			return err
		}
		scfg.ls5 = newLS5Authority(records.start)
	}
	var scene scenario
	var sceneMu sync.Mutex
	sceneStopped := false
	finishScene := func() {
		sceneMu.Lock()
		defer sceneMu.Unlock()
		if scene != nil && !sceneStopped {
			sceneStopped = true
			records.record("measurement_finished", 0, 0, time.Now())
			records.mu.Lock()
			if records.diagnostic != nil {
				records.diagnostic.CaptureEndNS = time.Since(records.start).Nanoseconds()
			}
			records.mu.Unlock()
			records.failure(scene.Close())
		}
	}
	// 这个 defer 先登记、最后执行：Gate Stop 后再关场景，最终报告包含关闭与异步错误。
	defer func() {
		finishScene()
		var details map[string]any
		if scene != nil {
			details = scene.Details()
		}
		if ls5LedgerEnabled && scfg.ls5 != nil {
			details = scfg.ls5.terminalDetails(details)
		}
		if o.Out != "" {
			returnErr = errors.Join(returnErr, writeJSON(o.Out, records.snapshotWithClock(details, frameClock)))
		}
		records.mu.Lock()
		failed := len(records.errors) != 0
		records.mu.Unlock()
		if failed {
			returnErr = errors.Join(returnErr, errors.New("server failures recorded; inspect output"))
		}
	}()
	switch o.Scenario {
	case "lockstep":
		scene, err = newLockstepScenario(scfg)
	case "room":
		scene, err = newRoomScenario(scfg)
	default:
		return errors.New("unknown scenario")
	}
	if err != nil {
		return err
	}
	server, err := gateway.NewTCPServer(cfg, func(ctx context.Context, s gateway.Session, id, seq uint32, kind wire.PayloadKind, payload []byte) (result any, handlerErr error) {
		defer func() { records.failure(handlerErr) }()
		p := int(s.Principal().PlayerID)
		records.requestDiagnostic(s, id, seq, payload)
		if kind != wire.PayloadProtobuf {
			return nil, errors.New("benchmark expects PB commands")
		}
		if id == inputMessage {
			v, e := parseInput(payload)
			if e != nil {
				return nil, e
			}
			records.record("input_received", p, v, time.Now())
			if e = scene.Input(ctx, p, v); e != nil {
				return nil, e
			}
			records.record("handler_accepted", p, v, time.Now())
			return &gateway.TCPResponse{MessageID: inputReply, Sequence: seq, Payload: payload}, nil
		}
		if id == snapshotMessage {
			records.record("snapshot_requested", p, 0, time.Now())
			e := scene.Snapshot(ctx, p)
			if e != nil {
				return nil, e
			}
			return &gateway.TCPResponse{MessageID: snapshotReply, Sequence: seq}, nil
		}
		return nil, errors.New("unknown benchmark message")
	}, gateway.AuthenticatorFunc(func(_ context.Context, ticket string, _ net.Addr) (gateway.Principal, error) {
		prefix := o.Ticket + ":"
		if !strings.HasPrefix(ticket, prefix) {
			return gateway.Principal{}, errors.New("invalid benchmark ticket")
		}
		id, e := strconv.Atoi(strings.TrimPrefix(ticket, prefix))
		if e != nil || id < 1 || id > o.Players {
			return gateway.Principal{}, errors.New("invalid player")
		}
		return gateway.Principal{PlayerID: int64(id), SessionID: fmt.Sprintf("weaknet-%d", id), ServerID: 1}, nil
	}))
	if err != nil {
		return err
	}
	if err = server.ConnectRuntime(rt); err != nil {
		return err
	}
	if err = server.ConnectHandshake(benchHandshake{scene, records}); err != nil {
		return err
	}
	if err = server.Start(); err != nil {
		return err
	}
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		records.failure(server.Stop(c))
	}()
	if o.Diagnostic {
		diagnosticCtx, stopDiagnostics := context.WithCancel(ctx)
		diagnosticsDone := make(chan struct{})
		go func() {
			defer close(diagnosticsDone)
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for records.sampleConnections(server) {
				select {
				case <-diagnosticCtx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
		defer func() { stopDiagnostics(); <-diagnosticsDone }()
	}
	control, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	// 控制面不经过被测网络。先停止业务发送，再让客户端关闭连接，
	// 避免把测试主动退出制造的 session-not-found 混入运行期故障。
	mux.HandleFunc("POST /finish", func(w http.ResponseWriter, _ *http.Request) {
		finishScene()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("/stats", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(records.snapshot(scene.Details()))
	})
	httpServer := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go func() {
		if err := httpServer.Serve(control); err != nil && !errors.Is(err, http.ErrServerClosed) {
			records.failure(err)
		}
	}()
	defer httpServer.Close()
	if err = writeJSON(o.Info, map[string]any{"benchmark_schema": benchmarkSchema, "transport_contract": transportContract(o.Mode), "tcp": server.Addr().String(), "dual": server.DualAddr().String(), "public_key": public, "ticket": o.Ticket, "control": control.Addr().String(), "scenario": o.Scenario, "players": o.Players, "details": scene.Details(), "started_unix_ns": records.start.UnixNano()}); err != nil {
		return err
	}
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			sceneMu.Lock()
			if !sceneStopped && records.joins.Load() == int64(o.Players) {
				began := time.Now()
				records.failure(scene.Tick(ctx))
				records.record("tick_duration", 0, uint64(time.Since(began)), time.Now())
			}
			sceneMu.Unlock()
		}
	}
}
