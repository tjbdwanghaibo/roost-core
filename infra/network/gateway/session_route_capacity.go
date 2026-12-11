package gateway

import (
	"fmt"
	"sync"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
)

// EnableFPSCapacity 对已构造的 Gate 和实际配套 TCPServer 核验静态上限，并开启按房/席计量的可靠写预算。
// 预算档承诺一席一个反向 Input/Ready 槽，且路由数据份额能装下每席两份最大 RS 帧（含正在写的一份）。
// 此检查不是 RSS 估算、网络时延保证或将不同 TCPServer 指向同一 Gate 的授权。
func (g *Gate) EnableFPSCapacity(t *TCPServer, seats int, profile string, frameBody int) error {
	if g == nil || t == nil || g.routes == nil || seats <= 0 || seats > hardMaxConnections || frameBody <= 0 || frameBody > sessroute.MaxFrameBody {
		return fmt.Errorf("%w: missing Gate/TCP/manifest or invalid seat limit", ErrRouteUnsupported)
	}
	t.mu.RLock()
	bound := t.handshake == g
	t.mu.RUnlock()
	if !bound {
		return fmt.Errorf("%w: player TCP must be handshake-bound to this Gate", ErrRouteUnsupported)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fpsWriterBudget.Load() == nil && len(g.connections) != 0 {
		return fmt.Errorf("%w: enable room capacity before accepting bindings", ErrRouteUnsupported)
	}
	spec, ok := g.routes.Group(sessroute.Group)
	if !ok || spec.Profile != profile {
		return fmt.Errorf("%w: capacity manifest mismatch", ErrRouteUnsupported)
	}
	for _, id := range spec.FrameIDs {
		e, found := g.routes.Lookup(id)
		if !found || e.MaxBody != frameBody {
			return fmt.Errorf("%w: capacity frame mismatch", ErrRouteUnsupported)
		}
	}
	if err := checkFPSLimits(g.config, t.config, seats, frameBody); err != nil {
		return err
	}
	two := 2 * int64(sessroute.EnvelopeSize(sessroute.MaxTag, frameBody)+headerSize)
	b := &fpsWriterBudget{perSeat: two, seats: make(map[fpsWriteSeat]int64), runs: make(map[fpsWriteRun]int64)}
	if !g.fpsWriterBudget.CompareAndSwap(nil, b) && g.fpsWriterBudget.Load().perSeat != two {
		return ErrInvalidRequest
	}
	return nil
}

// FPSWriterPending 按 Game、owner 代次和不可变房键核对真实待写字节；不取 Gate 的路由锁。
func (g *Gate) FPSWriterPending(game, owner ProcessIdentity, run string) bool {
	b := g.fpsWriterBudget.Load()
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.runs[fpsWriteRun{game, owner, run}] > 0
}

type fpsWriteRun struct {
	game, owner ProcessIdentity
	run         string
}
type fpsWriteSeat struct {
	fpsWriteRun
	seat uint64
}
type fpsWriterBudget struct {
	mu      sync.Mutex
	perSeat int64
	seats   map[fpsWriteSeat]int64
	runs    map[fpsWriteRun]int64
}

func keyForWrite(g RouteGrant) fpsWriteSeat {
	return fpsWriteSeat{fpsWriteRun{g.Binding.Game, g.Owner.Process, g.RunID}, g.Seat}
}
func (b *fpsWriterBudget) take(g RouteGrant, n int64) bool {
	k := keyForWrite(g)
	b.mu.Lock()
	defer b.mu.Unlock()
	if n > b.perSeat-b.seats[k] {
		return false
	}
	b.seats[k] += n
	b.runs[k.fpsWriteRun] += n
	return true
}
func (b *fpsWriterBudget) give(g RouteGrant, n int64) {
	k := keyForWrite(g)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.seats[k] -= n
	b.runs[k.fpsWriteRun] -= n
	if b.seats[k] == 0 {
		delete(b.seats, k)
	}
	if b.runs[k.fpsWriteRun] == 0 {
		delete(b.runs, k.fpsWriteRun)
	}
}
func checkFPSLimits(c Config, t TCPConfig, seats, frameBody int) error {
	pb := sessroute.EnvelopeSize(sessroute.MaxTag, frameBody)
	frame := int64(pb + headerSize)
	n := int64(seats)
	type limit struct {
		name            string
		available, need int64
	}
	for _, v := range []limit{
		{"Gate bindings", int64(min(c.MaxBindings, c.Outbound.MaxSessions, t.MaxConnections)), n},
		{"routed forward workers", int64(max(1, c.ForwardWorkers/2)), n}, {"forward requests", int64(c.MaxForwardRequests), n},
		{"forward bytes", c.MaxForwardBytes, n * int64(sessroute.EnvelopeSize(sessroute.MaxTag, sessroute.InputSize))},
		{"RS payload", int64(min(c.MaxPayloadBytes, int(t.MaxPayloadBytes))), int64(pb)},
		{"stream queue entries", int64(min(c.Outbound.QueueEntries, outboundQueueFrames/2) / 2), 2},
		{"stream queue bytes", min(int64(c.Outbound.PerSessionBytes), outboundQueueBytes(t.MaxPayloadBytes)/2) / 2, 2 * frame},
		{"routed TCP resident bytes", min(c.Outbound.ResidentBytes, t.OutboundResidentBytes) / 2, n * 2 * frame},
	} {
		if v.available < v.need {
			return fmt.Errorf("%w: %s has %d, capacity profile needs %d", ErrAdmissionFull, v.name, v.available, v.need)
		}
	}
	return nil
}
