//go:build physx && cgo

package physx

/*
#cgo darwin LDFLAGS: -L${SRCDIR}/lib -lroost_physx -Wl,-rpath,${SRCDIR}/lib
#cgo linux LDFLAGS: -L${SRCDIR}/lib -lroost_physx -Wl,-rpath,${SRCDIR}/lib
#include "native/bridge.h"
*/
import "C"
import (
	"errors"
	"slices"
	"sync"
	"unsafe"

	"github.com/tjbdwanghaibo/roost-core/infra/base/fctx"
)

type World struct {
	mu      sync.Mutex
	native  *C.rp_world
	ids     map[uint64]Motion
	dynamic int
	joints  map[uint64]bool
	// input / raw / seen 是 Step 的交换缓冲，只在 w.mu 下使用并在每次使用前清零。
	// C 侧在调用返回前读写完毕、不保留指针；返回给调用方的 []State 每次新建，不与之共享。
	input    []C.rp_command
	raw      []C.rp_state
	seen     map[uint64]bool
	jointRaw []C.rp_joint_state
}

func New(gravity float32, workers int) (*World, error) {
	if err := fctx.BlockingError("physx.New"); err != nil {
		return nil, err
	}
	if C.rp_abi_version() != nativeABI {
		return nil, errors.New("physx: native ABI mismatch; rebuild native library")
	}
	if !finite(gravity) || workers < 1 || workers > 64 {
		return nil, errors.New("physx: invalid world config")
	}
	p := C.rp_create(C.float(gravity), C.uint(workers))
	if p == nil {
		return nil, errors.New("physx: create failed")
	}
	return &World{native: p, ids: make(map[uint64]Motion), joints: make(map[uint64]bool), seen: make(map[uint64]bool)}, nil
}
func (w *World) Add(b Body) error {
	if err := fctx.BlockingError("physx.Add"); err != nil {
		return err
	}
	if e := validateBody(b); e != nil {
		return e
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.native == nil {
		return ErrClosed
	}
	if len(w.ids) >= 16384 {
		return errors.New("physx: body capacity")
	}
	if _, ok := w.ids[b.ID]; ok {
		return errors.New("physx: duplicate body")
	}
	if b.Rotation == (Quat{}) {
		b.Rotation = Quat{0, 0, 0, 1}
	}
	var freeRotation C.uint
	if b.CapsuleFreeRotation {
		freeRotation = 1
	}
	if C.rp_add_pose(w.native, C.uint64_t(b.ID), C.uint(b.Shape), C.uint(b.MotionType()), (*C.float)(unsafe.Pointer(&b.Position[0])), (*C.float)(unsafe.Pointer(&b.Rotation[0])), (*C.float)(unsafe.Pointer(&b.Dimensions[0])), C.float(b.Mass), freeRotation) == 0 {
		return errors.New("physx: add failed")
	}
	w.ids[b.ID] = b.MotionType()
	if b.MotionType() != Static {
		w.dynamic++
	}
	return nil
}
func (w *World) Step(dt float32, commands []Command) ([]State, error) {
	if err := fctx.BlockingError("physx.Step"); err != nil {
		return nil, err
	}
	if fctx.InIOWorker() {
		return nil, errors.New("physx: simulation cannot run in io worker")
	}
	if !finite(dt) || dt <= 0 || dt > 0.1 || len(commands) > 16384 {
		return nil, errors.New("physx: invalid step")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.native == nil {
		return nil, ErrClosed
	}
	input := slices.Grow(w.input[:0], len(commands))[:len(commands)]
	clear(input) // 下面只在为真时写 target/jump，复用前必须清零。
	w.input = input
	seen := w.seen
	clear(seen)
	for i, c := range commands {
		motion, ok := w.ids[c.ID]
		if !ok || motion == Static || seen[c.ID] || !validVec(c.Acceleration) || (motion == Kinematic) != c.Target || c.Target && (!validVec(c.Position) || !validQuat(c.Rotation) || c.Jump || c.Acceleration != (Vec3{})) {
			return nil, errors.New("physx: invalid command")
		}
		seen[c.ID] = true
		input[i].id = C.uint64_t(c.ID)
		if c.Target {
			input[i].target = 1
		}
		for j := range 3 {
			input[i].p[j] = C.float(c.Position[j])
		}
		for j := range 4 {
			input[i].q[j] = C.float(c.Rotation[j])
		}
		if c.Jump {
			input[i].jump = 1
		}
		for j := range 3 {
			input[i].acceleration[j] = C.float(c.Acceleration[j])
		}
	}
	var p *C.rp_command
	if len(input) > 0 {
		p = &input[0]
	}
	if C.rp_step_control(w.native, C.float(dt), p, C.uint(len(input))) == 0 {
		return nil, errors.New("physx: simulation failed")
	}
	if w.dynamic == 0 {
		return nil, nil
	}
	raw := slices.Grow(w.raw[:0], w.dynamic)[:w.dynamic]
	clear(raw)
	w.raw = raw
	if int(C.rp_read(w.native, &raw[0], C.uint(len(raw)))) != w.dynamic {
		return nil, errors.New("physx: incomplete snapshot")
	}
	states := make([]State, len(raw))
	for i, s := range raw {
		v := &states[i]
		v.ID = uint64(s.id)
		v.Sleeping = s.sleeping != 0
		for j := range 3 {
			v.Position[j] = float32(s.p[j])
			v.Velocity[j] = float32(s.v[j])
			v.AngularVelocity[j] = float32(s.w[j])
		}
		for j := range 4 {
			v.Rotation[j] = float32(s.q[j])
		}
	}
	return states, nil
}

// SetPose 把一个动态刚体直接放到指定位姿并设定速度（传送 / 重生），下一次 Step 从这个状态出发；休眠体会被唤醒。
// 与 Step 共用 w.mu，所以不会落在一次模拟中间；只能由房间执行器或可信业务调用，不能来自玩家输入。
// 静态、运动学（由 Command.Target 驱动）或未知 ID 返回 ErrPoseTarget，世界不变。关节不在这里处理：被关节连着的
// 刚体由调用方先决定拒绝还是先 RemoveJoint。
func (w *World) SetPose(id uint64, position Vec3, rotation Quat, velocity, angularVelocity Vec3) error {
	if err := fctx.BlockingError("physx.SetPose"); err != nil {
		return err
	}
	if !validVec(position) || !validQuat(rotation) || !validVec(velocity) || !validVec(angularVelocity) {
		return errors.New("physx: invalid pose")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.native == nil {
		return ErrClosed
	}
	if w.ids[id] != Dynamic {
		return ErrPoseTarget
	}
	if C.rp_set_pose(w.native, C.uint64_t(id), (*C.float)(unsafe.Pointer(&position[0])), (*C.float)(unsafe.Pointer(&rotation[0])), (*C.float)(unsafe.Pointer(&velocity[0])), (*C.float)(unsafe.Pointer(&angularVelocity[0]))) == 0 {
		// Go 账本认为它是动态刚体而 native 拒绝：两边状态不一致，按 native 故障处理。
		return errors.New("physx: set pose failed")
	}
	return nil
}
func (w *World) Close() {
	fctx.AssertBlockingAllowed("physx.Close")
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.native != nil {
		C.rp_destroy(w.native)
		w.native = nil
	}
}
func Version() string { return C.GoString(C.rp_version()) }

// AddJoint/RemoveJoint 与 Step 使用同一锁；只能由房间执行器或可信业务调用。
func (w *World) AddJoint(j Joint) error {
	if e := fctx.BlockingError("physx.AddJoint"); e != nil {
		return e
	}
	if e := j.Validate(); e != nil {
		return e
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.native == nil {
		return ErrClosed
	}
	a, ok := w.ids[j.A]
	b, bok := w.ids[j.B]
	if !ok || (j.B != 0 && !bok) || (a != Dynamic && (j.B == 0 || b != Dynamic)) || w.joints[j.ID] || len(w.joints) >= 1024 {
		return errors.New("physx: invalid joint actors or capacity")
	}
	if j.RotationA == (Quat{}) {
		j.RotationA = Quat{0, 0, 0, 1}
	}
	if j.RotationB == (Quat{}) {
		j.RotationB = Quat{0, 0, 0, 1}
	}
	v := C.rp_joint{id: C.uint64_t(j.ID), a: C.uint64_t(j.A), b: C.uint64_t(j.B), kind: C.uint(j.Kind), distance: C.float(j.MaxDistance), stiffness: C.float(j.Stiffness), damping: C.float(j.Damping), speed: C.float(j.MotorSpeed), force: C.float(j.MotorForce), break_force: C.float(j.BreakForce)}
	for i := range 3 {
		v.pa[i] = C.float(j.AnchorA[i])
		v.pb[i] = C.float(j.AnchorB[i])
	}
	for i := range 4 {
		v.qa[i] = C.float(j.RotationA[i])
		v.qb[i] = C.float(j.RotationB[i])
	}
	if C.rp_joint_add(w.native, &v) == 0 {
		return errors.New("physx: joint creation failed")
	}
	w.joints[j.ID] = true
	return nil
}
func (w *World) RemoveJoint(id uint64) error {
	if e := fctx.BlockingError("physx.RemoveJoint"); e != nil {
		return e
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.native == nil {
		return ErrClosed
	}
	C.rp_joint_remove(w.native, C.uint64_t(id))
	delete(w.joints, id)
	return nil
}

// JointStates 按 ID 排序返回仍存在的约束，包含已断裂但尚未移除的约束。
// 房间执行器在 Step 后立即采样，再和该帧一起提交；不能用它直接发布未提交事实。
func (w *World) JointStates() ([]JointState, error) {
	if err := fctx.BlockingError("physx.JointStates"); err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.native == nil {
		return nil, ErrClosed
	}
	if len(w.joints) == 0 {
		return nil, nil
	}
	raw := slices.Grow(w.jointRaw[:0], len(w.joints))[:len(w.joints)]
	w.jointRaw = raw
	if int(C.rp_joint_read(w.native, &raw[0], C.uint(len(raw)))) != len(raw) {
		return nil, errors.New("physx: incomplete joint snapshot")
	}
	states := make([]JointState, len(raw))
	for i, state := range raw {
		states[i] = JointState{ID: uint64(state.id), Broken: state.broken != 0}
	}
	return states, nil
}
