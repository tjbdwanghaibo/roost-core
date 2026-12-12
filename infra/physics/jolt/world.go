// Package jolt binds an independent Jolt Physics SDK world to a Go caller.
// Native builds require -tags=jolt, cgo and the archives from scripts/jolt/build-native.sh.
package jolt

import (
	"errors"
	"fmt"
	"math"
	"sync"
)

type Vec3 [3]float32
type Quat [4]float32 // (x,y,z,w); the all-zero Go value means identity on input.
type Pose struct {
	Position Vec3
	Rotation Quat
}

type Motion uint8

const (
	Static Motion = iota
	Kinematic
	Dynamic
)

type Shape uint8

const (
	Box Shape = iota
	Sphere
	Capsule
)

type Body struct {
	ID     uint64 // World-local application ID, including zero.
	Motion Motion
	Shape  Shape
	Pose   Pose
	Size   Vec3    // Box half extents; sphere radius X; Y-axis capsule radius X and cylinder half height Y.
	Mass   float32 // Positive dynamic mass in kg; zero uses the shape's SDK density.
}

type Config struct {
	Gravity   Vec3 // m/s², explicit: zero means no gravity.
	Workers   int  // 0 runs jobs on the stepping thread; 1..8 additional native threads per world.
	MaxBodies int  // 0 selects 256; otherwise 1..4096.
}

var (
	ErrUnavailable = errors.New("jolt: SDK unavailable: build with -tags=jolt, CGO_ENABLED=1 and native archives")
	ErrClosed      = errors.New("jolt: world is closed")
	ErrNotFound    = errors.New("jolt: body ID not found")
	ErrCapacity    = errors.New("jolt: capacity exceeded")
)

type handle struct {
	id     uint32
	motion Motion
}

// Only the cgo build provides an implementation. The stub cannot construct a world.
type nativeWorld interface {
	add(Body) (uint32, error)
	remove(uint32) (int, error)
	move(uint32, Pose, float32)
	force(uint32, Vec3)
	point(uint32, uint32, bool, Vec3, Vec3) error
	step(float32) error
	contact(uint32, uint32) bool
	pose(uint32) Pose
	close()
}

type state struct {
	mu          sync.Mutex
	native      nativeWorld
	closed      bool
	bodies      map[uint64]handle
	maxBodies   int
	constraints int
	workers     int
}

// World serializes calls (including Close). Different worlds may step concurrently.
// Copies refer to the same world. The owner must call Close when finished.
type World struct{ s *state }

// 限制同时存活的世界和原生工作线程，避免每房间创建一整个硬件线程池。
var budget struct {
	sync.Mutex
	worlds, workers int
}

// New creates a completely separate native physics system; there is no Go simulation fallback.
func New(c Config) (*World, error) {
	if !nativeAvailable {
		return nil, ErrUnavailable
	}
	if c.MaxBodies == 0 {
		c.MaxBodies = 256
	}
	if !validVec(c.Gravity) || c.Workers < 0 || c.Workers > 8 || c.MaxBodies < 1 || c.MaxBodies > 4096 {
		return nil, errors.New("jolt: invalid gravity or world capacity")
	}
	budget.Lock()
	if budget.worlds >= 64 || budget.workers+c.Workers > 64 {
		budget.Unlock()
		return nil, fmt.Errorf("%w: process world/worker budget (64 each)", ErrCapacity)
	}
	budget.worlds++
	budget.workers += c.Workers
	budget.Unlock()
	n, err := openNative(c)
	if err != nil {
		releaseBudget(c.Workers)
		return nil, err
	}
	return &World{s: &state{native: n, maxBodies: c.MaxBodies, workers: c.Workers, bodies: make(map[uint64]handle)}}, nil
}

func releaseBudget(workers int) {
	budget.Lock()
	budget.worlds--
	budget.workers -= workers
	budget.Unlock()
}

func (w *World) lock() (*state, error) {
	if !nativeAvailable {
		return nil, ErrUnavailable
	}
	if w == nil || w.s == nil {
		return nil, ErrClosed
	}
	s := w.s
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, ErrClosed
	}
	return s, nil
}

func validVec(v Vec3) bool {
	for _, x := range v {
		if !(x >= -1e6 && x <= 1e6) { // Also rejects NaNs and infinities.
			return false
		}
	}
	return true
}

func cleanPose(p Pose) (Pose, bool) {
	if !validVec(p.Position) {
		return p, false
	}
	if p.Rotation == (Quat{}) {
		p.Rotation[3] = 1
		return p, true
	}
	var n float64
	for _, x := range p.Rotation {
		n += float64(x) * float64(x)
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return p, false
	}
	r := 1 / math.Sqrt(n)
	for i, x := range p.Rotation {
		p.Rotation[i] = float32(float64(x) * r)
	}
	return p, true
}

func validDT(dt float32) bool { return dt >= 1e-6 && dt <= 0.25 }

// Add creates one rigid body; failed additions do not consume its application ID.
func (w *World) Add(b Body) error {
	s, err := w.lock()
	if err != nil {
		return err
	}
	defer s.mu.Unlock()
	if _, exists := s.bodies[b.ID]; exists {
		return fmt.Errorf("jolt: duplicate body ID %d", b.ID)
	}
	if len(s.bodies) >= s.maxBodies {
		return ErrCapacity
	}
	p, ok := cleanPose(b.Pose)
	if !ok || b.Motion > Dynamic || b.Shape > Capsule || !validVec(b.Size) || !(b.Mass >= 0 && b.Mass <= 1e9) || (b.Mass > 0 && b.Mass < 1e-6) {
		return errors.New("jolt: invalid body pose, mass, motion or shape")
	}
	dim := func(x float32) bool { return x >= 1e-3 && x <= 1e3 }
	if !dim(b.Size[0]) || b.Shape == Box && (!dim(b.Size[1]) || !dim(b.Size[2])) || b.Shape == Capsule && !dim(b.Size[1]) {
		return errors.New("jolt: invalid shape dimensions (required half extents/radii in [0.001,1000] m)")
	}
	b.Pose = p
	id, err := s.native.add(b)
	if err == nil {
		s.bodies[b.ID] = handle{id, b.Motion}
	}
	return err
}

// RemoveBodies destroys the bodies and all their incident constraints, leaving surviving bodies' velocities untouched.
// All IDs are checked before changing the world; a missing or repeated ID returns ErrNotFound and changes nothing.
// Call it between two Steps. Freed IDs, body slots and constraint budget can be reused at once.
// A native SDK failure may leave the batch partly applied; Close the world after such an error.
func (w *World) RemoveBodies(ids []uint64) error {
	s, err := w.lock()
	if err != nil {
		return err
	}
	defer s.mu.Unlock()
	if len(ids) > len(s.bodies) {
		return ErrNotFound
	}
	seen := make(map[uint64]bool, len(ids))
	for _, id := range ids {
		if _, ok := s.bodies[id]; !ok || seen[id] {
			return ErrNotFound
		}
		seen[id] = true
	}
	for _, id := range ids {
		n, err := s.native.remove(s.bodies[id].id)
		if err != nil {
			return err
		}
		s.constraints -= n
		delete(s.bodies, id)
	}
	return nil
}

// MoveKinematic sets velocity to reach target in dt seconds. Issue a target each tick
// (repeat the current pose to stop); a kinematic body is not blocked by static geometry.
func (w *World) MoveKinematic(id uint64, target Pose, dt float32) error {
	s, err := w.lock()
	if err != nil {
		return err
	}
	defer s.mu.Unlock()
	b, ok := s.bodies[id]
	if !ok {
		return ErrNotFound
	}
	p, valid := cleanPose(target)
	if b.motion != Kinematic || !valid || !validDT(dt) {
		return errors.New("jolt: invalid kinematic move")
	}
	s.native.move(b.id, p, dt)
	return nil
}

// AddForce accumulates world-space force (N) at the dynamic body's center of mass
// for the next Step. Multiple calls add; a continuous force must be applied each tick.
func (w *World) AddForce(id uint64, force Vec3) error {
	s, err := w.lock()
	if err != nil {
		return err
	}
	defer s.mu.Unlock()
	b, ok := s.bodies[id]
	if !ok {
		return ErrNotFound
	}
	if b.motion != Dynamic || !validVec(force) {
		return errors.New("jolt: force requires a dynamic body and finite components in [-1e6,1e6] N")
	}
	s.native.force(b.id, force)
	return nil
}

// PointConstraint joins two distinct bodies at the current world-space anchor (m).
// At least one body must be dynamic. The joint allows free relative rotation.
func (w *World) PointConstraint(a, b uint64, worldAnchor Vec3) error {
	return w.point(a, b, false, worldAnchor, worldAnchor)
}

// PointConstraintLocal joins two local-space anchors, in metres relative to each
// body's center of mass (the shape origin for all three supported shapes).
// Unlike a world anchor, these need not already coincide at creation.
func (w *World) PointConstraintLocal(a, b uint64, localA, localB Vec3) error {
	return w.point(a, b, true, localA, localB)
}

func (w *World) point(a, b uint64, local bool, anchorA, anchorB Vec3) error {
	s, err := w.lock()
	if err != nil {
		return err
	}
	defer s.mu.Unlock()
	x, okX := s.bodies[a]
	y, okY := s.bodies[b]
	if !okX || !okY {
		return ErrNotFound
	}
	if a == b || (x.motion != Dynamic && y.motion != Dynamic) || !validVec(anchorA) || !validVec(anchorB) {
		return errors.New("jolt: invalid point constraint")
	}
	if s.constraints >= s.maxBodies*4 {
		return ErrCapacity
	}
	if err := s.native.point(x.id, y.id, local, anchorA, anchorB); err != nil {
		return err
	}
	s.constraints++
	return nil
}

// Step advances one collision step. Use a fixed tick (typically 1/60 s).
// A solver-capacity error means the step finished with some contacts omitted; do not replay it.
func (w *World) Step(dt float32) error {
	s, err := w.lock()
	if err != nil {
		return err
	}
	defer s.mu.Unlock()
	if !validDT(dt) {
		return errors.New("jolt: timestep must be in [1e-6,0.25] seconds")
	}
	return s.native.step(dt)
}

// InContact reads Jolt's last-step contact manifold cache, not bounding-box overlap.
// Static-static pairs and pairs before the first step return false. The SDK's
// speculative contacts may include a small gap. This is not a sweep or event log.
func (w *World) InContact(a, b uint64) (bool, error) {
	s, err := w.lock()
	if err != nil {
		return false, err
	}
	defer s.mu.Unlock()
	x, okX := s.bodies[a]
	y, okY := s.bodies[b]
	if !okX || !okY {
		return false, ErrNotFound
	}
	return s.native.contact(x.id, y.id), nil
}

// Pose reads the current SDK body pose (not the last submitted kinematic target).
func (w *World) Pose(id uint64) (Pose, error) {
	s, err := w.lock()
	if err != nil {
		return Pose{}, err
	}
	defer s.mu.Unlock()
	b, ok := s.bodies[id]
	if !ok {
		return Pose{}, ErrNotFound
	}
	return s.native.pose(b.id), nil
}

// Close releases constraints, bodies and the worker pool. Safe to repeat.
func (w *World) Close() {
	s, err := w.lock()
	if err != nil {
		return
	}
	defer s.mu.Unlock()
	s.native.close()
	s.native = nil
	s.closed = true
	s.bodies = nil
	releaseBudget(s.workers)
}
