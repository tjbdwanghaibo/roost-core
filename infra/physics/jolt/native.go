//go:build jolt && cgo

package jolt

/*
#cgo LDFLAGS: -lroost_jolt -lJolt
#cgo darwin LDFLAGS: -lc++
#cgo linux LDFLAGS: -lstdc++ -lm -pthread
#include "native/bridge.h"
*/
import "C"

import (
	"errors"
	"fmt"
)

const nativeAvailable = true

type sdkWorld struct{ w *C.rj_world }

func toVec(v Vec3) C.rj_vec {
	return C.rj_vec{x: C.float(v[0]), y: C.float(v[1]), z: C.float(v[2])}
}

func toPose(p Pose) C.rj_pose {
	q := p.Rotation
	return C.rj_pose{pos: toVec(p.Position), rot: C.rj_quat{x: C.float(q[0]), y: C.float(q[1]), z: C.float(q[2]), w: C.float(q[3])}}
}

func openNative(cfg Config) (nativeWorld, error) {
	w := C.rj_open(toVec(cfg.Gravity), C.int(cfg.Workers), C.int(cfg.MaxBodies))
	if w == nil {
		return nil, errors.New("jolt: SDK world initialization failed")
	}
	return sdkWorld{w}, nil
}

func nativeStatus(op string, rc C.int) error {
	switch rc {
	case C.RJ_OK:
		return nil
	case C.RJ_CAPACITY:
		return fmt.Errorf("%w: %s", ErrCapacity, op)
	default:
		return fmt.Errorf("jolt: SDK %s failed (%d)", op, rc)
	}
}

func (s sdkWorld) add(b Body) (uint32, error) {
	var id C.uint32_t
	rc := C.rj_add(s.w, C.int(b.Motion), C.int(b.Shape), toPose(b.Pose), toVec(b.Size), C.float(b.Mass), &id)
	return uint32(id), nativeStatus("add", rc)
}

func (s sdkWorld) remove(id uint32) (int, error) {
	n := C.rj_remove(s.w, C.uint32_t(id))
	if n < 0 {
		return 0, nativeStatus("remove", n)
	}
	return int(n), nil
}

func (s sdkWorld) move(id uint32, p Pose, dt float32) {
	C.rj_move(s.w, C.uint32_t(id), toPose(p), C.float(dt))
}

func (s sdkWorld) force(id uint32, f Vec3) {
	C.rj_force(s.w, C.uint32_t(id), toVec(f))
}

func (s sdkWorld) point(a, b uint32, local bool, a1, a2 Vec3) error {
	var mode C.int
	if local {
		mode = 1
	}
	return nativeStatus("point constraint", C.rj_point(s.w, C.uint32_t(a), C.uint32_t(b), mode, toVec(a1), toVec(a2)))
}

func (s sdkWorld) step(dt float32) error {
	if flags := C.rj_step(s.w, C.float(dt)); flags != 0 {
		return fmt.Errorf("%w: completed SDK step, omitted contacts (EPhysicsUpdateError=%#x)", ErrCapacity, flags)
	}
	return nil
}

func (s sdkWorld) contact(a, b uint32) bool {
	return C.rj_contact(s.w, C.uint32_t(a), C.uint32_t(b)) != 0
}

func (s sdkWorld) pose(id uint32) Pose {
	p := C.rj_get_pose(s.w, C.uint32_t(id))
	return Pose{
		Position: Vec3{float32(p.pos.x), float32(p.pos.y), float32(p.pos.z)},
		Rotation: Quat{float32(p.rot.x), float32(p.rot.y), float32(p.rot.z), float32(p.rot.w)},
	}
}

func (s sdkWorld) close() { C.rj_close(s.w) }
