//go:build physx && cgo

package physicsroom

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	gamephysics "github.com/tjbdwanghaibo/roost-core/gameplay/physics"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

func TestRigOwnsOneControllerAndClonesDefinition(t *testing.T) {
	s := newTestService(t, testConfig())
	ctx := context.Background()
	spec := testSpec("rig-controller", s)
	spec.Bodies = append(spec.Bodies, physx.Body{ID: 2, Shape: physx.Sphere, Position: physx.Vec3{1, 3, 0}, Dimensions: physx.Vec3{.2}, Mass: 1})
	spec.Rigs = []gamephysics.Rig{{Root: 1, Bones: []gamephysics.BoneBinding{{BodyID: 1, Bone: "root"}, {BodyID: 2, Bone: "root/head"}}}}
	ref, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	spec.Rigs[0].Bones[1].BodyID = 999
	r, _ := s.lookup(ref)
	if r.spec.Rigs[0].Bones[1].BodyID != 2 || r.rigs.Root(2) != 1 {
		t.Fatal("caller changed the room's rig definition")
	}
	first, err := s.Join(ctx, ref, testBinding(), 1)
	if err != nil {
		t.Fatal(err)
	}
	second := testBinding()
	second.PlayerID = 2
	second.SessionID = "second"
	if _, err := s.Join(ctx, ref, second, 2); !errors.Is(err, ErrRequestInvalid) {
		t.Fatalf("non-root was accepted as controller: %v", err)
	}
	if _, err := s.Join(ctx, ref, second, 1); !errors.Is(err, ErrMember) {
		t.Fatalf("two controllers entered one rig: %v", err)
	}
	if err := s.Leave(ctx, first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Join(ctx, ref, second, 1); err != nil {
		t.Fatalf("released rig cannot be controlled: %v", err)
	}
}

func TestRigTeleportMovesAllBodiesAndKeepsInternalJoint(t *testing.T) {
	w, err := physx.New(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	bodies := []physx.Body{{ID: 1, Shape: physx.Sphere, Dimensions: physx.Vec3{.2}, Mass: 1}, {ID: 2, Shape: physx.Sphere, Position: physx.Vec3{1, 0, 0}, Dimensions: physx.Vec3{.2}, Mass: 1}}
	for _, body := range bodies {
		if err := w.Add(body); err != nil {
			t.Fatal(err)
		}
	}
	joint := physx.Joint{ID: 3, A: 1, B: 2, MaxDistance: 1, Stiffness: 100, Damping: 10, BreakForce: 10000}
	if err := w.AddJoint(joint); err != nil {
		t.Fatal(err)
	}
	rigs, err := gamephysics.NewRigIndex(bodies, []gamephysics.Rig{{Root: 1, Bones: []gamephysics.BoneBinding{{BodyID: 1, Bone: "root"}, {BodyID: 2, Bone: "root/head"}}}})
	if err != nil {
		t.Fatal(err)
	}
	r := &room{spec: Spec{Bodies: bodies, Joints: []physx.Joint{joint}}, world: w, rigs: rigs, dynamic: map[uint64]bool{1: true, 2: true}, members: map[int64]*memberState{1: {body: 1, jumpPending: true}}, flow: &flow{slots: map[uint64]int{1: 0}, spawns: map[string]gamephysics.Spawn{"b": {Positions: []physx.Vec3{{5, 2, 3}}, Rotation: physx.Quat{0, 1, 0, 0}}}, teleports: make(map[uint64]uint32), teleported: make(map[uint64]bool)}}
	r.replication = gamephysics.NewReplicationSceneWithRigs(bodies, nil, rigs)
	r.viewFrame = r.replication.Frame(gamephysics.InitialFrame(1, bodies).States)
	s := &Service{}
	if reason, err := s.runAction(r, teleportTo(1, 2, "b")); err != nil || reason != "" {
		t.Fatalf("rig teleport: %s %v", reason, err)
	}
	states, err := w.Step(.001, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !near(states[0].Position, physx.Vec3{5, 2, 3}, .001) || !near(states[1].Position, physx.Vec3{4, 2, 3}, .001) {
		t.Fatalf("rig was pulled apart: %+v", states)
	}
	for _, state := range states {
		if r.flow.teleports[state.ID] != 1 || !r.flow.teleported[state.ID] || state.Velocity != (physx.Vec3{}) || state.AngularVelocity != (physx.Vec3{}) {
			t.Fatalf("incomplete teleport state: %+v", state)
		}
	}
	if r.members[1].jumpPending {
		t.Fatal("pre-teleport jump survived")
	}
	if joints, err := w.JointStates(); err != nil || len(joints) != 1 || joints[0].Broken {
		t.Fatalf("internal joint changed: %+v %v", joints, err)
	}
	// 后一个骨骼越过 native 坐标范围，整个动作在写第一个刚体前拒绝。
	r.flow.spawns["b"] = gamephysics.Spawn{Positions: []physx.Vec3{{1e6, 0, 0}}}
	if reason, err := s.runAction(r, teleportTo(2, 1, "b")); err != nil || reason != "target" {
		t.Fatalf("invalid member target: %s %v", reason, err)
	}
	if states, err := w.Step(.001, nil); err != nil || !near(states[0].Position, physx.Vec3{5, 2, 3}, .001) {
		t.Fatalf("part of a rejected group moved: %+v %v", states, err)
	}
	// 世界锚点不属于角色，不能用整组传送把它也搬走。
	r.spec.Joints = append(r.spec.Joints, physx.Joint{ID: 4, A: 2})
	if reason, err := s.runAction(r, teleportTo(3, 1, "b")); err != nil || reason != "jointed" {
		t.Fatalf("external joint accepted: %s %v", reason, err)
	}
	// 组内成员作为抓取目标也是自己，不能创建自抓约束。
	r.grabs, r.grabIntents, r.brokenGrabs = make(map[uint64]uint64), make(map[uint64]grabIntent), make(map[uint64]bool)
	r.members[1].member.InputGeneration = 1
	r.members[1].input = Input{Sequence: 1, GrabTarget: 2}
	r.members[1].inputAt, r.members[1].seenAt = time.Now(), time.Now()
	s.cfg = testConfig()
	clear(r.flow.teleported)
	if err := s.updateGrabs(r); err != nil || len(r.grabs) != 0 {
		t.Fatalf("self rig grab: %v %v", r.grabs, err)
	}
}

func TestJointBaselineCountsAgainstRoomBudget(t *testing.T) {
	cfg := testConfig()
	cfg.MaxFrameBytes = 256
	s := newTestService(t, cfg)
	spec := testSpec("joint-budget", s)
	spec.Joints = []physx.Joint{{ID: 1, A: 1, BreakForce: 1000}, {ID: 2, A: 1, BreakForce: 1000}}
	if _, err := s.Create(context.Background(), spec); !errors.Is(err, ErrCapacity) {
		t.Fatalf("joint baseline did not count against frame bytes: %v", err)
	}
}

func TestGrabLODAndRelationWaitForCommit(t *testing.T) {
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	var hold, unblock sync.Once
	cfg := testConfig()
	cfg.InputTTL = time.Second
	cfg.Commit = func(ctx context.Context, _ Ref, tick Tick) (Settled, error) {
		if len(tick.Frame.Joints) != 0 {
			hold.Do(func() {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
		}
		return Settled{}, nil
	}
	s := newTestService(t, cfg)
	defer unblock.Do(func() { close(release) })
	spec := testSpec("grab-commit", s)
	spec.Bodies = append(spec.Bodies, physx.Body{ID: 2, Shape: physx.Sphere, Position: physx.Vec3{1, 3, 0}, Dimensions: physx.Vec3{.2}, Mass: 1})
	ref, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	m, err := s.Join(ctx, ref, testBinding(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Submit(ctx, m, Input{Sequence: 1, GrabTarget: 2}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("grab did not reach commit")
	}
	r, _ := s.lookup(ref)
	r.mu.Lock()
	inProgress, published := r.grabs[1], r.committedGrabs[1]
	r.mu.Unlock()
	if inProgress != 2 || published != 0 {
		t.Fatalf("pending grab leaked into LOD: in-progress=%d published=%d", inProgress, published)
	}
	baseline, err := s.Poll(ctx, m, 0)
	if err != nil {
		t.Fatal(err)
	}
	var replica gamephysics.RoomReplica
	if err := replica.Apply(baseline.Payload); err != nil {
		t.Fatal(err)
	}
	if len(replica.Joints) != 0 {
		t.Fatal("pending grab relation leaked")
	}
	unblock.Do(func() { close(release) })
	eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.committedGrabs[1] == 2
	})
	retry, err := s.Poll(ctx, m, 0)
	if err != nil || !bytes.Equal(baseline.Payload, retry.Payload) {
		t.Fatalf("pending payload changed: %v", err)
	}
}

func TestJointBreakPublishesOnlyAfterCommitAndAck(t *testing.T) {
	ctx := context.Background()
	entered, release := make(chan Tick, 1), make(chan struct{})
	var first, unblock sync.Once
	cfg := testConfig()
	cfg.Commit = func(ctx context.Context, _ Ref, tick Tick) (Settled, error) {
		first.Do(func() {
			entered <- tick
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		return Settled{}, nil
	}
	s := newTestService(t, cfg)
	defer unblock.Do(func() { close(release) })
	spec := testSpec("joint-commit", s)
	spec.Joints = []physx.Joint{{ID: 9, A: 1, MaxDistance: .1, Stiffness: 1000, Damping: 10, BreakForce: 1}}
	ref, err := s.Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	var sampled Tick
	select {
	case sampled = <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("first commit did not arrive")
	}
	if len(sampled.Frame.Joints) != 1 || !sampled.Frame.Joints[0].Broken {
		t.Fatalf("commit lacks solver break: %+v", sampled.Frame.Joints)
	}
	m, err := s.Join(ctx, ref, testBinding(), 1)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := s.Poll(ctx, m, 0)
	if err != nil {
		t.Fatal(err)
	}
	var replica gamephysics.RoomReplica
	if err := replica.Apply(baseline.Payload); err != nil {
		t.Fatal(err)
	}
	if joint, ok := replica.Joints[9]; !ok || joint.Broken {
		t.Fatalf("uncommitted break escaped: %+v", replica.Joints)
	}
	unblock.Do(func() { close(release) })
	r, _ := s.lookup(ref)
	eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return len(r.joints) == 1 && r.joints[0].Broken
	})
	retry, err := s.Poll(ctx, m, 0)
	if err != nil || !bytes.Equal(baseline.Payload, retry.Payload) {
		t.Fatalf("pending relation changed: %v", err)
	}
	var changed Delivery
	eventually(t, func() bool {
		changed, err = s.Poll(ctx, m, baseline.Sequence)
		return err != nil || len(changed.Payload) > 0
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := replica.Apply(changed.Payload); err != nil {
		t.Fatal(err)
	}
	if !replica.Joints[9].Broken {
		t.Fatal("confirmed baseline did not advance to broken state")
	}
	r.mu.Lock()
	v := r.members[m.PlayerID]
	acknowledgedBroken, pendingBroken := v.joints[9].Broken, v.nextJoints[9].Broken
	r.mu.Unlock()
	if acknowledgedBroken || !pendingBroken {
		t.Fatal("joint ledger advanced before its ACK")
	}
	if _, err := s.Poll(ctx, m, changed.Sequence); err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	acknowledgedBroken = v.joints[9].Broken
	r.mu.Unlock()
	if !acknowledgedBroken {
		t.Fatal("ACK did not commit joint ledger")
	}
}

// 真实求解器拉断一次抓取后，即使按住目标并回到附近也不重建；松手再按才创建新约束。
func TestBrokenGrabRequiresNewIntent(t *testing.T) {
	w, err := physx.New(0, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	bodies := []physx.Body{{ID: 1, Shape: physx.Sphere, Dimensions: physx.Vec3{.2}, Mass: 1}, {ID: 2, Shape: physx.Sphere, Position: physx.Vec3{1, 0, 0}, Dimensions: physx.Vec3{.2}, Mass: 1}}
	for _, body := range bodies {
		if err := w.Add(body); err != nil {
			t.Fatal(err)
		}
	}
	member := &memberState{member: Member{InputGeneration: 7}, body: 1, grabVersion: 1, input: Input{GrabTarget: 2}, inputAt: time.Now(), seenAt: time.Now()}
	r := &room{spec: Spec{Bodies: bodies}, world: w, members: map[int64]*memberState{1: member}, dynamic: map[uint64]bool{1: true, 2: true}, grabs: make(map[uint64]uint64), grabIntents: make(map[uint64]grabIntent), brokenGrabs: make(map[uint64]bool)}
	r.replication = gamephysics.NewReplicationScene(bodies, nil)
	r.viewFrame = r.replication.Frame(gamephysics.InitialFrame(1, bodies).States)
	s := &Service{cfg: testConfig()}
	if err := s.updateGrabs(r); err != nil {
		t.Fatal(err)
	}
	if err := w.SetPose(2, physx.Vec3{10, 0, 0}, physx.Quat{0, 0, 0, 1}, physx.Vec3{}, physx.Vec3{}); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		if _, err := w.Step(.02, nil); err != nil {
			t.Fatal(err)
		}
	}
	relations, active, err := r.sampleJoints()
	if err != nil || len(relations) != 1 || !relations[0].Broken || len(active) != 0 {
		t.Fatalf("broken grab: %+v active=%v error=%v", relations, active, err)
	}
	if err := s.updateGrabs(r); err != nil {
		t.Fatal(err)
	}
	relations, _, err = r.sampleJoints()
	if err != nil || len(relations) != 1 || !relations[0].Broken {
		t.Fatalf("held grab was recreated: %+v %v", relations, err)
	}
	member.input.GrabTarget, member.grabVersion = 0, 2
	if err := s.updateGrabs(r); err != nil {
		t.Fatal(err)
	}
	if relations, _, err := r.sampleJoints(); err != nil || len(relations) != 0 {
		t.Fatalf("release retained joint: %+v %v", relations, err)
	}
	member.input.GrabTarget, member.grabVersion = 2, 3
	if err := s.updateGrabs(r); err != nil {
		t.Fatal(err)
	}
	if relations, _, err := r.sampleJoints(); err != nil || len(relations) != 1 || relations[0].Broken {
		t.Fatalf("new intent did not create new joint: %+v %v", relations, err)
	}
}
