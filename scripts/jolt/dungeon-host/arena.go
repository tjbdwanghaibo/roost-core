package main

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/gameplay/battleasset"
	"github.com/tjbdwanghaibo/roost-core/scripts/jolt/dungeon-host/encounter"
)

const (
	initialHP       = 100
	tailDamage      = 12
	skillDamage     = 10
	skillReach      = 2.0 // metres beyond the player's proxy surface, not center to center
	walkSpeed       = 4.0 // metres/second
	attackGap       = 450 * time.Millisecond
	inputLifetime   = 350 * time.Millisecond
	sessionLifetime = 2 * time.Minute
)

type infoDTO struct {
	Clip     string             `json:"clip"`
	Source   string             `json:"sourceSHA256"`
	Package  string             `json:"packageSHA256"`
	Hz       int                `json:"hz"`
	Duration float64            `json:"duration"`
	Parts    []battleasset.Part `json:"parts"`
	Pillar   encounter.Box      `json:"pillar"`
}
type playerDTO struct {
	ID int64         `json:"id"`
	HP int           `json:"hp"`
	P  encounter.Vec `json:"p"`
}
type frameDTO struct {
	Tick     uint64               `json:"tick"`
	ClipTime float64              `json:"clipTime"`
	BossHP   int                  `json:"bossHP"`
	Players  []playerDTO          `json:"players"`
	Parts    []encounter.PartPose `json:"parts"`
	Contact  bool                 `json:"contact"`
}
type joinDTO struct {
	ID    int64  `json:"id"`
	Token string `json:"token"`
}
type slot struct {
	playerDTO
	radius                 float64
	token                  string
	sequence               int64
	x, z                   float64
	attack                 bool
	inputUntil, nextAttack uint64
	lastSeen               time.Time
}
type arena struct {
	mu          sync.Mutex // Commands, joins, snapshots and complete ticks are serialized; never held for network I/O.
	clip        *battleasset.Clip
	scene       encounter.Scene
	info        infoDTO
	world       *encounter.World
	step        time.Duration
	strike      *battleasset.Strike
	start, end  []battleasset.Pose
	stepsPerLeg uint64
	slots       [5]slot
	sample      encounter.Sample
	clipTime    float64
	bossHP      int
	closed      bool
	failure     error
}

func newArena(c *battleasset.Clip, s encounter.Scene) (*arena, error) {
	a := &arena{clip: c, scene: s, info: infoDTO{Clip: c.Name(), Source: c.SourceHash(), Package: c.PackageHash(), Hz: s.Hz, Duration: c.Duration(), Parts: c.Parts(), Pillar: s.Pillar}}
	if err := a.reset(); err != nil {
		return nil, err
	}
	return a, nil
}

// At boot we open eagerly to fail before listen without Jolt. On the last leave the world is released;
// the next join opens a fresh generation. No join ever opens a second live world.
func (a *arena) reset() error {
	w, sample, err := encounter.Open(a.clip, a.scene)
	if err != nil {
		return err
	}
	a.world = w
	a.step = w.Interval()
	a.sample = sample
	a.clipTime = 0
	a.bossHP = initialHP
	a.strike = a.clip.NewStrike()
	a.stepsPerLeg = uint64(math.Ceil(a.clip.Duration() / a.step.Seconds()))
	a.start = make([]battleasset.Pose, len(a.info.Parts))
	a.end = make([]battleasset.Pose, len(a.start))
	if err := a.clip.Sample(0, a.start); err != nil {
		a.release()
		return err
	}
	for i, p := range a.scene.Players {
		a.slots[i] = slot{playerDTO: playerDTO{p.ID, initialHP, *p.Center}, radius: p.Radius, sequence: -1}
	}
	return nil
}
func (a *arena) release() {
	if a.world != nil {
		a.world.Close()
		a.world = nil
	}
}
func (a *arena) close() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	a.release()
	a.slots = [5]slot{}
}
func (a *arena) count() int {
	n := 0
	for i := range a.slots {
		if a.slots[i].token != "" {
			n++
		}
	}
	return n
}
func (a *arena) ended() bool {
	if a.bossHP == 0 {
		return true
	}
	any := false
	for i := range a.slots {
		s := &a.slots[i]
		if s.token != "" {
			any = true
			if s.HP > 0 {
				return false
			}
		}
	}
	return any
}
func (a *arena) join() (joinDTO, int) { return a.joinSeat(0) }

// HTTP 的 0 仍自动分座；Rooms 则只允许 Game 分配给该玩家的准确席号。
func (a *arena) joinSeat(seat uint64) (joinDTO, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed || a.failure != nil {
		return joinDTO{}, 503
	}
	if a.world == nil {
		if err := a.reset(); err != nil {
			a.failure = err
			return joinDTO{}, 503
		}
	}
	if a.ended() {
		return joinDTO{}, 409
	}
	var best *slot
	for i := range a.slots {
		s := &a.slots[i]
		if (seat == 0 || uint64(s.ID) == seat) && s.token == "" && (best == nil || best.HP == 0 && s.HP > 0) {
			best = s
		}
	}
	if best == nil {
		return joinDTO{}, 409
	}
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return joinDTO{}, 500
	}
	best.token = hex.EncodeToString(buf[:])
	best.sequence = -1
	best.lastSeen = time.Now()
	return joinDTO{best.ID, best.token}, 200
}
func (a *arena) auth(token string) (*slot, int) {
	if a.closed || a.failure != nil {
		return nil, 503
	}
	if token != "" {
		for i := range a.slots {
			s := &a.slots[i]
			if s.token == token {
				s.lastSeen = time.Now()
				return s, 200
			}
		}
	}
	return nil, 401
}
func (a *arena) clearSession(s *slot) {
	s.token = ""
	s.x = 0
	s.z = 0
	s.attack = false
	s.inputUntil = 0
	s.lastSeen = time.Time{}
}
func (a *arena) leave(token string) int { return a.leaveSeat(token, true) }

// Rooms 由 owner 决定房间寿命，单纯退到零人不重置战斗。
func (a *arena) leaveSeat(token string, resetEmpty bool) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, status := a.auth(token)
	if s == nil {
		return status
	}
	a.clearSession(s)
	if resetEmpty && a.count() == 0 {
		a.release()
	}
	return 200
}
func (a *arena) input(token string, seq int64, x, z float64, attack bool) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, status := a.auth(token)
	if s == nil {
		return status
	}
	if seq < 0 || !(math.Hypot(x, z) <= 1.00001) {
		return 400
	}
	if seq <= s.sequence {
		return 409
	}
	s.sequence = seq
	// Unity float32 roundoff near the unit circle must never grant extra speed.
	if n := math.Hypot(x, z); n > 1 {
		x /= n
		z /= n
	}
	s.x, s.z = x, z
	s.inputUntil = a.sample.Tick + ticksFor(inputLifetime, a.step)
	s.attack = s.attack || attack
	return 200
}
func ticksFor(d, dt time.Duration) uint64 { return uint64((d + dt - 1) / dt) }
func (a *arena) frame(token string) (frameDTO, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s, status := a.auth(token); s == nil {
		return frameDTO{}, status
	}
	f := frameDTO{a.sample.Tick, a.clipTime, a.bossHP, make([]playerDTO, 0, 5), a.sample.Parts, a.sample.Contact}
	for i := range a.slots {
		s := &a.slots[i]
		if s.token != "" {
			f.Players = append(f.Players, s.playerDTO)
		}
	}
	return f, http.StatusOK
}

// Move along each horizontal axis, stopping at sphere/box first touch even if a whole tick
// would cross the far face. At constant other coordinates the forbidden interval is exact.
func walk(p encounter.Vec, r, dx, dz float64, b encounter.Box) encounter.Vec {
	for _, axis := range []int{0, 2} {
		delta := dx
		if axis == 2 {
			delta = dz
		}
		dest := math.Max(-1e6, math.Min(1e6, p[axis]+delta))
		other2 := 0.0
		for k := range p {
			if k != axis {
				d := math.Max(0, math.Abs(p[k]-b.Center[k])-b.Half[k])
				other2 += d * d
			}
		}
		if other2 < r*r {
			h := b.Half[axis] + math.Sqrt(r*r-other2)
			lo, hi := b.Center[axis]-h, b.Center[axis]+h
			if delta > 0 && p[axis] <= lo+1e-9 {
				dest = math.Min(dest, lo)
			} else if delta < 0 && p[axis] >= hi-1e-9 {
				dest = math.Max(dest, hi)
			}
		}
		p[axis] = dest
	}
	return p
}

// Limit the short-range skill to a part in reach whose centre isn't hidden behind the pillar.
func visible(a, b encounter.Vec, p encounter.Box) bool {
	lo, hi := 0.0, 1.0
	for k := range a {
		d := b[k] - a[k]
		mn, mx := p.Center[k]-p.Half[k], p.Center[k]+p.Half[k]
		if math.Abs(d) < 1e-12 {
			if a[k] < mn || a[k] > mx {
				return true
			}
			continue
		}
		u, v := (mn-a[k])/d, (mx-a[k])/d
		if u > v {
			u, v = v, u
		}
		lo = math.Max(lo, u)
		hi = math.Min(hi, v)
		if lo > hi {
			return true
		}
	}
	return false
}
func (a *arena) inReach(s *slot, parts []encounter.PartPose) bool {
	for i, p := range parts {
		r := s.radius + skillReach + a.info.Parts[i].Radius
		d := math.Hypot(p.P[0]-s.P[0], math.Hypot(p.P[1]-s.P[1], p.P[2]-s.P[2]))
		if d <= r && visible(s.P, p.P, a.scene.Pillar) {
			return true
		}
	}
	return false
}

func (a *arena) tick(now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failure != nil {
		return a.failure
	}
	if a.closed {
		return fmt.Errorf("arena closed")
	}
	if a.world == nil {
		return nil
	}
	for i := range a.slots {
		s := &a.slots[i]
		if s.token != "" && now.Sub(s.lastSeen) > sessionLifetime {
			a.clearSession(s)
			if a.count() == 0 {
				a.release()
				return nil
			}
		}
	}
	if a.count() == 0 || a.ended() {
		return nil
	}
	err := a.advance()
	if err != nil {
		a.failure = fmt.Errorf("after published tick %d: %w", a.sample.Tick, err)
		a.release()
		return a.failure
	}
	return nil
}
func (a *arena) advance() error {
	// Forward: one damaging clip activation. Reverse: non-damaging recovery to frame zero,
	// avoiding an instantaneous teleport if the attack clip is not a seamless loop.
	idx := a.sample.Tick % a.stepsPerLeg
	forward := (a.sample.Tick/a.stepsPerLeg)%2 == 0
	dt := a.step.Seconds()
	t0 := float64(idx) * dt
	t1 := float64(idx+1) * dt
	t := math.Min(a.clip.Duration(), t1)
	if !forward {
		t = math.Max(0, a.clip.Duration()-t1)
	}
	if err := a.clip.Sample(t, a.end); err != nil {
		return err
	}
	out, err := a.world.Step(a.start, a.end)
	if err != nil {
		return err
	}
	targets := make([]battleasset.Target, 0, 5)
	for i := range a.slots {
		s := &a.slots[i]
		if s.token == "" || s.HP <= 0 {
			continue
		}
		prev := s.P
		if out.Tick <= s.inputUntil {
			s.P = walk(prev, s.radius, s.x*walkSpeed*dt, s.z*walkSpeed*dt, a.scene.Pillar)
		}
		targets = append(targets, battleasset.Target{ID: uint64(s.ID), Motion: battleasset.SphereMotion{From: prev, To: s.P, Radius: s.radius}})
	}
	if forward {
		if idx == 0 {
			a.strike = a.clip.NewStrike()
		}
		hits, err := a.strike.Step(t0, t1, out.TailMotions, targets)
		if err != nil {
			return err
		}
		for _, h := range hits {
			for i := range a.slots {
				s := &a.slots[i]
				if uint64(s.ID) == h.ID {
					s.HP = max(0, s.HP-tailDamage)
					break
				}
			}
		}
	}
	for i := range a.slots {
		s := &a.slots[i]
		if s.attack && s.token != "" && s.HP > 0 && out.Tick >= s.nextAttack && a.bossHP > 0 {
			s.nextAttack = out.Tick + ticksFor(attackGap, a.step)
			if a.inReach(s, out.Parts) {
				a.bossHP = max(0, a.bossHP-skillDamage)
			}
		}
		s.attack = false
	}
	a.clipTime = t
	a.start, a.end = a.end, a.start
	a.sample = out
	return nil
}
