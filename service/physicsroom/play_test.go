package physicsroom

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/network/bus"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

// 夹具与真实玩法一样不加锁；owner 必须保证单房间串行回调。帧缓冲由玩法复用。
type playProbe struct {
	interval       time.Duration
	step           func(time.Time) error
	joinErr, inErr error
	joined, left   []uint64
	inputs         []Input
	inputSeat      uint64
	frames, closed int
	frame          []byte
}

func (p *playProbe) Interval() time.Duration  { return p.interval }
func (p *playProbe) ValidSeat(id uint64) bool { return id >= 1 && id <= 5 }
func (p *playProbe) Join(id uint64) error {
	if p.joinErr == nil {
		p.joined = append(p.joined, id)
	}
	return p.joinErr
}
func (p *playProbe) Leave(id uint64) { p.left = append(p.left, id) }
func (p *playProbe) Submit(id, seq uint64, in PlayInput) error {
	if p.inErr == nil {
		p.inputs = append(p.inputs, Input{Sequence: seq, Play: in})
		p.inputSeat = id
	}
	return p.inErr
}
func (p *playProbe) Step(now time.Time) error {
	if p.step == nil {
		return nil
	}
	return p.step(now)
}
func (p *playProbe) Frame(id uint64) ([]byte, error) {
	p.frames++
	if len(p.frame) > 1 {
		p.frame[1] = byte(id)
	}
	return p.frame, nil
}
func (p *playProbe) Close() { p.closed++ }

func playConfig(p *playProbe) Config {
	cfg := DefaultConfig(nil)
	cfg.MaxRooms, cfg.MaxPlayers, cfg.MaxFrameBytes = 1, 2, 256
	cfg.OpenPlay = func(key string) (PlayWorld, error) {
		if key != "registered" {
			return nil, ErrRequestInvalid
		}
		return p, nil
	}
	return cfg
}
func probeOwner(t *testing.T, cfg Config) *Service {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return s
}
func playSpec(s *Service) Spec {
	return Spec{Instance: s.instance, ID: "test", Play: "registered", Seats: map[int64]uint64{1001: 3, 2002: 5}, LifetimeSeconds: 10}
}
func playBinding(id int64) Binding {
	return Binding{PlayerID: id, SessionID: "session", BindID: "0123456789abcdef0123456789abcdef", ConnectionNonce: "1123456789abcdef0123456789abcdef", Gate: gateway.ProcessIdentity{ServerID: 1, Incarnation: "0123456789abcdef"}, Game: gateway.ProcessIdentity{ServerID: 2, Incarnation: "1123456789abcdef"}}
}
func openProbe(t *testing.T, s *Service, spec Spec) Ref {
	t.Helper()
	ref, err := s.Create(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}
func joinProbe(t *testing.T, s *Service, ref Ref, player int64, seat uint64) Member {
	t.Helper()
	m, err := s.Join(context.Background(), ref, playBinding(player), seat)
	if err != nil || m.Play != "registered" || m.Room != ref || m.Token == "" || m.InputGeneration == 0 {
		t.Fatalf("join: %+v %v", m, err)
	}
	return m
}

func TestPlayAdmission(t *testing.T) {
	ctx := context.Background()
	if _, err := New(DefaultConfig(nil)); !errors.Is(err, ErrRequestInvalid) {
		t.Fatalf("no backend: %v", err)
	}
	p := &playProbe{interval: time.Second}
	s := probeOwner(t, playConfig(p))
	for _, change := range []func(*Spec){
		func(v *Spec) { v.Instance = "old owner" }, func(v *Spec) { v.ID = "" },
		func(v *Spec) { v.Play = "unknown" }, func(v *Spec) { v.Seats = nil },
		func(v *Spec) { v.Seats = map[int64]uint64{0: 3} }, func(v *Spec) { v.Seats[1001] = 0 },
		func(v *Spec) { v.Seats[1001] = 5 }, func(v *Spec) { v.Seats[3003] = 4 },
		func(v *Spec) { v.LifetimeSeconds = 0 }, func(v *Spec) { v.LifetimeSeconds = 3601 },
		func(v *Spec) { v.Bodies = []physx.Body{{ID: 1}} }, func(v *Spec) { v.Joints = []physx.Joint{{}} },
		func(v *Spec) { v.Motions = []gamephysics.MotionTrack{{}} }, func(v *Spec) { v.Rigs = []gamephysics.Rig{{}} },
		func(v *Spec) { v.Regions = []gamephysics.Region{{}} }, func(v *Spec) { v.Spawns = []gamephysics.Spawn{{}} },
		func(v *Spec) { v.Players = []uint64{3} }, func(v *Spec) { v.Flow = []byte("{}") }, func(v *Spec) { v.DefaultSpawn = "start" },
		func(v *Spec) {
			v.Play, v.Seats, v.Bodies = "", nil, []physx.Body{{ID: 1, Dimensions: physx.Vec3{1, 1, 1}}}
		},
	} {
		v := playSpec(s)
		change(&v)
		if _, err := s.Create(ctx, v); err == nil {
			t.Fatalf("accepted invalid spec: %+v", v)
		}
	}
	// 不存在的玩法座位只能在构造后检查；失败要关闭私有 world，并不占 ID 或容量。
	v := playSpec(s)
	v.Seats[1001] = 6
	if _, err := s.Create(ctx, v); !errors.Is(err, ErrRequestInvalid) || p.closed != 1 {
		t.Fatalf("seat validation: %v, closes=%d", err, p.closed)
	}
	p.interval = 0
	if _, err := s.Create(ctx, playSpec(s)); !errors.Is(err, ErrRequestInvalid) || p.closed != 2 {
		t.Fatalf("invalid interval: %v, closes=%d", err, p.closed)
	}
	p.interval = time.Second
	v = playSpec(s)
	ref := openProbe(t, s, v)
	v.Seats[1001] = 4
	if _, err := s.Create(ctx, v); !errors.Is(err, ErrRequestInvalid) {
		t.Fatalf("mutated manifest replay: %v", err)
	}
	if same := openProbe(t, s, playSpec(s)); same != ref {
		t.Fatalf("new epoch on retry: %+v", same)
	}
	v.ID = "other"
	if _, err := s.Create(ctx, v); !errors.Is(err, ErrCapacity) {
		t.Fatalf("room cap: %v", err)
	}
	for _, pair := range [][2]int64{{3003, 3}, {1001, 4}, {1001, 5}} {
		if _, err := s.Join(ctx, ref, playBinding(pair[0]), uint64(pair[1])); !errors.Is(err, ErrMember) {
			t.Fatalf("wrong binding/seat %v: %v", pair, err)
		}
	}
	p.joinErr = ErrCapacity
	if _, err := s.Join(ctx, ref, playBinding(1001), 3); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	p.joinErr = nil
	m := joinProbe(t, s, ref, 1001, 3)
	if again := joinProbe(t, s, ref, 1001, 3); again != m || !slices.Equal(p.joined, []uint64{3}) {
		t.Fatalf("join replay: %+v, %v", again, p.joined)
	}
	other := playBinding(1001)
	other.SessionID = "different connection"
	if _, err := s.Join(ctx, ref, other, 3); !errors.Is(err, ErrMember) {
		t.Fatalf("stale binding: %v", err)
	}
	for _, mismatch := range []func(*Member){func(x *Member) { x.Token = "stale" }, func(x *Member) { x.InputGeneration++ }, func(x *Member) { x.Play = "" }} {
		bad := m
		mismatch(&bad)
		if err := s.Submit(ctx, bad, Input{Sequence: 1}); !errors.Is(err, ErrMember) {
			t.Fatalf("invalid credential accepted by Submit: %v", err)
		}
		if _, err := s.Poll(ctx, bad, 0); !errors.Is(err, ErrMember) {
			t.Fatalf("invalid credential accepted by Poll: %v", err)
		}
		if err := s.Leave(ctx, bad); !errors.Is(err, ErrMember) {
			t.Fatalf("invalid credential accepted by Leave: %v", err)
		}
	}
}

func TestPlaySubmitAndReliableFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		p := &playProbe{interval: 10 * time.Millisecond, frame: []byte{8, 0}}
		s := probeOwner(t, playConfig(p))
		ref := openProbe(t, s, playSpec(s))
		m := joinProbe(t, s, ref, 1001, 3)
		other := joinProbe(t, s, ref, 2002, 5)
		for _, invalid := range []Input{{}, {Sequence: 1, Jump: true}, {Sequence: 1, GrabTarget: 1}, {Sequence: 1, Acceleration: physx.Vec3{1}}, {Sequence: 1, Play: PlayInput{X: 1, Z: 1}}, {Sequence: 1, Play: PlayInput{X: float32(math.NaN())}}, {Sequence: 1, Play: PlayInput{Z: float32(math.Inf(1))}}} {
			if err := s.Submit(ctx, m, invalid); !errors.Is(err, ErrRequestInvalid) {
				t.Fatalf("invalid input %+v: %v", invalid, err)
			}
		}
		in := Input{Sequence: 1, Play: PlayInput{X: -.6, Z: .8, Attack: true, Roll: true}}
		p.inErr = ErrCapacity
		if err := s.Submit(ctx, m, in); !errors.Is(err, ErrCapacity) {
			t.Fatal(err)
		}
		p.inErr = nil
		for range 2 {
			if err := s.Submit(ctx, m, in); err != nil {
				t.Fatal(err)
			}
		}
		if err := s.Submit(ctx, m, Input{Sequence: 1}); !errors.Is(err, ErrSequence) {
			t.Fatalf("different payload for same sequence: %v", err)
		}
		zero := Input{Sequence: 9}
		if err := s.Submit(ctx, m, zero); err != nil {
			t.Fatalf("release: %v", err)
		}
		if err := s.Submit(ctx, m, in); !errors.Is(err, ErrSequence) || p.inputSeat != 3 || !slices.Equal(p.inputs, []Input{in, zero}) {
			t.Fatalf("world input ledger: %v, %+v", err, p.inputs)
		}
		poll := func(m Member, ack, seq uint64, want []byte) Delivery {
			t.Helper()
			d, err := s.Poll(ctx, m, ack)
			if err != nil || d.Room != ref || d.Sequence != seq || !bytes.Equal(d.Payload, want) || len(d.Level) != 0 {
				t.Fatalf("poll(%d,%d): %+v, %v; want seq=%d payload=%v", m.PlayerID, ack, d, err, seq, want)
			}
			return d
		}
		if _, err := s.Poll(ctx, m, 1); !errors.Is(err, ErrSequence) {
			t.Fatalf("ACK without pending: %v", err)
		}
		d := poll(m, 0, 1, []byte{8, 3})
		d.Payload[0] = 44
		poll(other, 0, 1, []byte{8, 5}) // 同一 world 缓冲被覆盖不影响首个成员重传。
		poll(m, 0, 1, []byte{8, 3})
		poll(m, 1, 1, nil)
		time.Sleep(49 * time.Millisecond)
		poll(m, 1, 1, nil)
		if p.frames != 2 {
			t.Fatalf("throttle/retry generated new frames: %d", p.frames)
		}
		time.Sleep(time.Millisecond)
		p.frame = make([]byte, 257)
		if _, err := s.Poll(ctx, m, 1); !errors.Is(err, ErrCapacity) {
			t.Fatalf("oversize frame: %v", err)
		}
		if _, err := s.Poll(ctx, m, 2); !errors.Is(err, ErrSequence) {
			t.Fatalf("oversize consumed sequence: %v", err)
		}
		p.frame = []byte{16, 0}
		poll(m, 1, 2, []byte{16, 3})
		if err := s.Leave(ctx, m); err != nil {
			t.Fatal(err)
		}
		next := joinProbe(t, s, ref, 1001, 3)
		if next.Token == m.Token || next.InputGeneration == m.InputGeneration || !slices.Equal(p.left, []uint64{3}) {
			t.Fatalf("rejoin retained member state: %+v %v", next, p.left)
		}
		if err := s.Leave(ctx, m); !errors.Is(err, ErrMember) {
			t.Fatalf("previous member removed replacement: %v", err)
		}
		poll(next, 0, 1, []byte{16, 3})
	})
}

func TestPlayOwnerExpiresMembersAndRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		p := &playProbe{interval: 700 * time.Millisecond}
		steps := 0
		p.step = func(time.Time) error { steps++; return nil }
		cfg := playConfig(p)
		cfg.MemberTTL = 250 * time.Millisecond
		closed := make(chan Ref, 1)
		cfg.Closed = func(r Ref) { closed <- r }
		s := probeOwner(t, cfg)
		spec := playSpec(s)
		spec.LifetimeSeconds = 1
		ref := openProbe(t, s, spec)
		m := joinProbe(t, s, ref, 2002, 5)
		time.Sleep(550 * time.Millisecond)
		synctest.Wait()
		if !slices.Equal(p.left, []uint64{5}) || steps != 0 {
			t.Fatalf("expiry must release idle seat even between slow steps: %v, %d", p.left, steps)
		}
		if err := s.Submit(ctx, m, Input{Sequence: 1}); !errors.Is(err, ErrMember) {
			t.Fatal(err)
		}
		time.Sleep(300 * time.Millisecond)
		joinProbe(t, s, ref, 2002, 5)
		if got := <-closed; got != ref {
			t.Fatalf("closed wrong room: %+v", got)
		}
		synctest.Wait()
		if p.closed != 1 || steps != 1 || !slices.Equal(p.left, []uint64{5, 5}) {
			t.Fatalf("lifetime cleanup: %d steps, %d closes, leaves %v", steps, p.closed, p.left)
		}
		if err := s.Destroy(ctx, ref); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Create(ctx, spec); !errors.Is(err, ErrMissing) {
			t.Fatalf("retired room resurrected: %v", err)
		}
	})
}

func TestPlayBlocksCloseUntilStepExits(t *testing.T) {
	// Submit 会阻塞在普通互斥锁上；synctest 不把它视作可推进虚拟时间的等待。
	// 用显式屏障固定交错，并让 Shutdown 使用真实截止时间。
	ctx := context.Background()
	armed, entered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	blockStep := sync.OnceFunc(func() { close(entered); <-release })
	p := &playProbe{interval: 5 * time.Millisecond, step: func(time.Time) error {
		select {
		case <-armed:
			blockStep()
		default:
		}
		return nil
	}}
	s := probeOwner(t, playConfig(p))
	t.Cleanup(unblock) // 即使断言失败也先释放 Step，再排空 owner。
	ref := openProbe(t, s, playSpec(s))
	m := joinProbe(t, s, ref, 1001, 3)
	close(armed)
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("step never started")
	}
	if same := openProbe(t, s, playSpec(s)); same != ref {
		t.Fatal("duplicate create while stepping")
	}
	submitted := make(chan error, 1)
	go func() { submitted <- s.Submit(ctx, m, Input{Sequence: 1}) }()
	short, cancel := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancel()
	if err := s.Shutdown(short); !errors.Is(err, context.DeadlineExceeded) || p.closed != 0 || len(p.inputs) != 0 {
		t.Fatalf("shutdown raced slow step: err=%v, closes=%d, inputs=%v", err, p.closed, p.inputs)
	}
	unblock()
	if err := <-submitted; !errors.Is(err, ErrStopping) {
		t.Fatalf("queued submit after shutdown: %v", err)
	}
	if err := s.Shutdown(ctx); err != nil || p.closed != 1 || len(p.inputs) != 0 {
		t.Fatalf("shutdown didn't drain: %v", err)
	}
}

func TestPlayWireKeepsOldFieldsAndOmitsZeroExtensions(t *testing.T) {
	codec := bus.MessagePackCodec{}
	oldInput := struct {
		GrabTarget   uint64
		Sequence     uint64
		Acceleration physx.Vec3
		Jump         bool
	}{7, 5, physx.Vec3{3}, true}
	oldMember := struct {
		InputGeneration uint64
		Room            Ref
		PlayerID        int64
		Token           string
	}{3, Ref{"room", 9}, 42, "opaque"}
	for _, tc := range []struct{ old, current any }{
		{oldInput, Input{GrabTarget: 7, Sequence: 5, Acceleration: physx.Vec3{3}, Jump: true}},
		{oldMember, Member{InputGeneration: 3, Room: Ref{"room", 9}, PlayerID: 42, Token: "opaque"}},
	} {
		for _, encode := range []func(any) ([]byte, error){codec.Marshal, json.Marshal} {
			a, err := encode(tc.old)
			if err != nil {
				t.Fatal(err)
			}
			b, err := encode(tc.current)
			if err != nil || !bytes.Equal(a, b) {
				t.Fatalf("legacy wire changed for %T: %x != %x (%v)", tc.current, a, b, err)
			}
		}
	}
	for _, value := range []any{Spec{Play: "test", Seats: map[int64]uint64{999: 1}}, Member{Play: "test"}, Input{Sequence: 1, Play: PlayInput{Z: .5, Attack: true, Roll: true}}} {
		out := reflect.New(reflect.TypeOf(value))
		raw, err := codec.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := codec.Unmarshal(raw, out.Interface()); err != nil || !reflect.DeepEqual(value, out.Elem().Interface()) {
			t.Fatalf("extended wire roundtrip %T: %v, %v", value, out.Elem(), err)
		}
	}
	for _, wire := range []struct {
		encode func(any) ([]byte, error)
		decode func([]byte, any) error
	}{{codec.Marshal, codec.Unmarshal}, {json.Marshal, json.Unmarshal}} {
		raw, err := wire.encode(Spec{ID: "legacy"})
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]any
		if err := wire.decode(raw, &fields); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"Play", "Seats"} {
			if _, ok := fields[key]; ok {
				t.Fatalf("legacy spec leaked %s extension", key)
			}
		}
	}
}

func TestPlayAndPhysXShareOneOwner(t *testing.T) {
	ctx := context.Background()
	cfg := playConfig(&playProbe{interval: time.Second})
	cfg.Commit = func(context.Context, Ref, Tick) (Settled, error) { return Settled{}, nil }
	cfg.MaxRooms, cfg.MaxFrameBytes = 2, 4096
	s := probeOwner(t, cfg)
	joinProbe(t, s, openProbe(t, s, playSpec(s)), 1001, 3)
	legacy := Spec{Instance: s.instance, ID: "legacy", LifetimeSeconds: 10, Bodies: []physx.Body{{ID: 1, Shape: physx.Sphere, Dimensions: physx.Vec3{1}, Mass: 1}}}
	legacy.Seats = map[int64]uint64{1: 1}
	if _, err := s.Create(ctx, legacy); !errors.Is(err, ErrRequestInvalid) {
		t.Fatalf("legacy accepted seats: %v", err)
	}
	legacy.Seats = map[int64]uint64{}
	ref, err := s.Create(ctx, legacy)
	if physx.Version() == "unavailable" {
		if !errors.Is(err, physx.ErrUnavailable) {
			t.Fatalf("legacy room fell back to play: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	legacy.Seats = nil
	if retry := openProbe(t, s, legacy); retry != ref {
		t.Fatal("empty extension changed create identity")
	}
	m, err := s.Join(ctx, ref, playBinding(1001), 1)
	if err != nil || m.Play != "" {
		t.Fatalf("legacy member: %+v %v", m, err)
	}
	if err := s.Submit(ctx, m, Input{Sequence: 1, Play: PlayInput{Roll: true}}); !errors.Is(err, ErrRequestInvalid) {
		t.Fatalf("legacy accepted play input: %v", err)
	}
	if err := s.Submit(ctx, m, Input{Sequence: 1, Jump: true}); err != nil {
		t.Fatal(err)
	}
	d, err := s.Poll(ctx, m, 0)
	var replica gamephysics.RoomReplica
	if err != nil || replica.Apply(d.Payload) != nil || replica.Epoch != ref.Epoch {
		t.Fatalf("legacy frame not decodable: %v", err)
	}
}

func TestFailedPlayStepRetiresRoom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p := &playProbe{interval: 10 * time.Millisecond, step: func(time.Time) error { return errors.New("test step failure") }}
		cfg := playConfig(p)
		closed := make(chan Ref, 1)
		cfg.Closed = func(r Ref) { closed <- r }
		s := probeOwner(t, cfg)
		ref := openProbe(t, s, playSpec(s))
		m := joinProbe(t, s, ref, 1001, 3)
		if got := <-closed; got != ref {
			t.Fatal(got)
		}
		synctest.Wait()
		if _, err := s.Poll(context.Background(), m, 0); !errors.Is(err, ErrMissing) || p.frames != 0 || p.closed != 1 {
			t.Fatalf("failed play still exposed frames: %v, %d frames, %d closes", err, p.frames, p.closed)
		}
	})
}
