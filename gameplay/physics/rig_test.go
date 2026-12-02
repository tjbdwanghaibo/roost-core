package physics

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/chunksync"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

func rigFixture(t testing.TB) ([]physx.Body, []physx.State, *RigIndex) {
	t.Helper()
	bodies := []physx.Body{
		{ID: 1, Shape: physx.Sphere, Dimensions: physx.Vec3{.5}, Mass: 1},
		{ID: 2, Shape: physx.Sphere, Dimensions: physx.Vec3{.5}, Mass: 1},
		{ID: 3, Shape: physx.Sphere, Dimensions: physx.Vec3{.5}, Mass: 1},
		{ID: 4, Shape: physx.Box, Motion: physx.Kinematic, Dimensions: physx.Vec3{.5, .5, .5}, Mass: 1},
	}
	states := []physx.State{
		{ID: 1, Rotation: physx.Quat{0, 0, 0, 1}},
		{ID: 2, Position: physx.Vec3{12}, Rotation: physx.Quat{0, 0, 0, 1}},
		{ID: 3, Position: physx.Vec3{13}, Rotation: physx.Quat{0, 0, 0, 1}},
		{ID: 4, Position: physx.Vec3{20}, Rotation: physx.Quat{0, 0, 0, 1}},
	}
	index, err := NewRigIndex(bodies, []Rig{{Root: 2, Bones: []BoneBinding{{BodyID: 2, Bone: "Hips"}, {BodyID: 3, Bone: "Hips/Chest"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return bodies, states, index
}

func TestRigDefinitionValidationAndOwnership(t *testing.T) {
	bodies, _, _ := rigFixture(t)
	valid := func() []Rig {
		return []Rig{{Root: 2, Bones: []BoneBinding{{BodyID: 2, Bone: "Hips"}, {BodyID: 3, Bone: "Hips/Chest"}}}}
	}
	for name, change := range map[string]func([]Rig){
		"root not in bones":  func(r []Rig) { r[0].Root = 1 },
		"missing body":       func(r []Rig) { r[0].Bones[1].BodyID = 99 },
		"kinematic bone":     func(r []Rig) { r[0].Bones[1].BodyID = 4 },
		"duplicate body":     func(r []Rig) { r[0].Bones[1].BodyID = 2 },
		"duplicate path":     func(r []Rig) { r[0].Bones[1].Bone = "Hips" },
		"parent path":        func(r []Rig) { r[0].Bones[1].Bone = "Hips/../Chest" },
		"absolute path":      func(r []Rig) { r[0].Bones[1].Bone = "/Hips" },
		"empty path segment": func(r []Rig) { r[0].Bones[1].Bone = "Hips//Chest" },
		"empty path":         func(r []Rig) { r[0].Bones[1].Bone = "" },
		"path too long":      func(r []Rig) { r[0].Bones[1].Bone = strings.Repeat("x", 129) },
		"nonfinite offset":   func(r []Rig) { r[0].Bones[1].PositionOffset[0] = float32(math.NaN()) },
		"offset range":       func(r []Rig) { r[0].Bones[1].PositionOffset[0] = 101 },
		"nonunit rotation":   func(r []Rig) { r[0].Bones[1].RotationOffset[3] = 2 },
		"too many bones":     func(r []Rig) { r[0].Bones = make([]BoneBinding, MaxRigBones+1) },
	} {
		t.Run(name, func(t *testing.T) {
			rigs := valid()
			change(rigs)
			if _, err := NewRigIndex(bodies, rigs); err == nil {
				t.Fatal("invalid rig accepted")
			}
		})
	}
	// 和 client/physics-viewer/tests/RigTests.cs 用同一个容差边界值：服务器接受，查看器也必须接受。
	edge := valid()
	edge[0].Bones[1].RotationOffset = physx.Quat{0.1, 0, 0, 0.995037675}
	if _, err := NewRigIndex(bodies, edge); err != nil {
		t.Fatal("rotation offset at the tolerance edge rejected:", err)
	}
	rigs := valid()
	if _, err := NewRigIndex(bodies, append(rigs, Rig{Root: 3, Bones: []BoneBinding{{BodyID: 3, Bone: "Other"}}})); err == nil {
		t.Fatal("body belongs to multiple rigs")
	}
	index, err := NewRigIndex(bodies, rigs)
	if err != nil {
		t.Fatal(err)
	}
	rigs[0].Bones[0].BodyID = 88
	got := index.AppendMembers(nil, 3)
	got[0] = 99
	if index.Root(3) != 2 || index.Root(4) != 4 || !slices.Equal(index.AppendMembers(nil, 2), []uint64{2, 3}) || !slices.Equal(index.AppendMembers(nil, 4), []uint64{4}) {
		t.Fatal("mutable rig index or wrong singleton")
	}
}

func TestRigLevelContentIncludesBindings(t *testing.T) {
	bodies, _, _ := rigFixture(t)
	level := Level{Version: LevelVersion, Name: "rig", Revision: 1, Bodies: bodies, Players: []uint64{1}, Rigs: []Rig{{Root: 2, Bones: []BoneBinding{{BodyID: 2, Bone: "Hips"}, {BodyID: 3, Bone: "Hips/Chest"}}}}}
	data, hash, err := level.Content()
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeLevel(data)
	if err != nil || !reflect.DeepEqual(decoded.Rigs, level.Rigs) {
		t.Fatalf("rig round trip: %v", err)
	}
	level.Rigs[0].Bones[1].PositionOffset[1] = .2
	_, changed, err := level.Content()
	if err != nil || changed == hash {
		t.Fatal("bone offset missing from content hash", err)
	}
	level.Players = []uint64{3}
	if level.Validate() == nil {
		t.Fatal("non-root control body accepted")
	}
	level.Players = []uint64{2, 3}
	if level.Validate() == nil {
		t.Fatal("two players can control the same rig")
	}
	level.Players = []uint64{1}
	level.Version = 2
	if level.Validate() == nil {
		t.Fatal("old level schema accepted")
	}
}

func TestRigAOIEntersAndLeavesAsWholeGroup(t *testing.T) {
	_, states, index := rigFixture(t)
	var acknowledged map[uint64]bool
	for n, step := range []struct {
		root, limb float32
		visible    bool
	}{{16, 9, true}, {16, 11, true}, {16, 13, false}, {16, 11, false}, {16, 9, true}} {
		states[1].Position[0], states[2].Position[0] = step.root, step.limb
		spatial, err := NewQuantizedSpatialFrameWithRigs(Frame{Epoch: 1, Tick: uint64(n + 1), States: states}, 10, index)
		if err != nil {
			t.Fatal(err)
		}
		view, selected, err := spatial.Visible(1, 10, 2, acknowledged)
		if err != nil {
			t.Fatal(err)
		}
		if selected[2] != step.visible || selected[3] != step.visible || !selected[1] {
			t.Fatalf("step %d: %v", n, selected)
		}
		if len(view.Objects) != len(selected) {
			t.Fatal("rig member emitted twice")
		}
		acknowledged = selected
	}
	// 观察者自身属于组时，不会因为其余骨骼远离自身中心就被裁掉。
	spatial, _ := NewQuantizedSpatialFrameWithRigs(Frame{Epoch: 1, Tick: 9, States: states}, 10, index)
	_, selected, err := spatial.Visible(2, 1, 0, nil)
	if err != nil || !selected[2] || !selected[3] {
		t.Fatal("own rig partially visible", err)
	}
	incomplete, _ := NewQuantizedSpatialFrameWithRigs(Frame{Epoch: 1, States: states[:2]}, 10, index)
	if _, _, err := incomplete.Visible(2, 1, 0, nil); err == nil {
		t.Fatal("incomplete rig accepted")
	}
	// 未 ACK 的本次命中不能反过来改变上次可见集合，否则丢帧也会提前获得滞回保留权。
	previous := map[uint64]bool{1: true}
	if _, _, err := spatial.Visible(1, 10, 2, previous); err != nil {
		t.Fatal(err)
	}
	if len(previous) != 1 || previous[2] || previous[3] {
		t.Fatal("AOI plan mutated ACK baseline")
	}
}

func TestRigViewCadenceTeleportPromotionAndAck(t *testing.T) {
	bodies, states, index := rigFixture(t)
	scene := NewReplicationSceneWithRigs(bodies, []MotionTrack{{ID: 4}}, index)
	run := func(tick uint64, previous map[uint64]ViewEntry, grabs map[uint64]uint64) ViewPlan {
		t.Helper()
		snapshot, err := QuantizedSnapshot(Frame{Epoch: 1, Tick: tick, States: states})
		if err != nil {
			t.Fatal(err)
		}
		plan, err := scene.Frame(states).Plan(snapshot, 1, grabs, previous, DefaultReplicationPolicy())
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	baseline := run(1, nil, nil)
	states[1].Position[0] = 12.5
	deferred := run(2, baseline.Entries, nil)
	if deferred.Entries[2].Tick != 1 || deferred.Entries[3].Tick != 1 {
		t.Fatal("partial deferred group")
	}
	states[2].Position[0], states[2].Teleports = 15, 1
	teleported := run(3, baseline.Entries, nil)
	retried := run(4, baseline.Entries, nil)
	for _, id := range []uint64{2, 3} {
		if teleported.Entries[id].Tick != 3 || teleported.Entries[id].Object.Data[33]&ViewTeleported == 0 || retried.Entries[id].Object.Data[33]&ViewTeleported == 0 {
			t.Fatal("group teleport lost before ACK")
		}
		if baseline.Entries[id].Tick != 1 || baseline.Entries[id].Object.Data[33]&ViewTeleported != 0 {
			t.Fatal("ACK baseline mutated")
		}
	}
	cleared := run(4, teleported.Entries, nil)
	for _, id := range []uint64{2, 3} {
		if cleared.Entries[id].Tick != 4 || cleared.Entries[id].Object.Data[33]&ViewTeleported != 0 {
			t.Fatal("group teleport mark not cleared")
		}
	}
	states[2].Position[0] = 26
	migrated := run(5, cleared.Entries, nil)
	if migrated.Entries[2].Tick != 5 || migrated.Entries[3].Tick != 5 {
		t.Fatal("group chunk migration deferred")
	}
	states[2].Position[0] = 2
	states[1].Velocity[2] = 1
	near := run(6, migrated.Entries, nil)
	for _, id := range []uint64{2, 3} {
		if near.Entries[id].Class != "near" || near.Entries[id].Tick != 6 {
			t.Fatal("group promotion not atomic")
		}
	}
	if bytes.Equal(near.Entries[2].Object.Data[15:33], make([]byte, 18)) {
		t.Fatal("group promotion lost velocity")
	}
	states[2].Position[0] = 15
	grabbed := run(7, baseline.Entries, map[uint64]uint64{1: 3})
	if grabbed.Entries[2].Class != "near" || grabbed.Entries[3].Class != "near" {
		t.Fatal("grabbed limb did not promote whole rig")
	}
	if grabbed.Entries[4].Class != "motion" || grabbed.Entries[4].Tick != 1 {
		t.Fatal("independent trajectory cadence changed")
	}
	// 所有组员都到周期才采样；新入组员也立即刷新既有组员。
	periodic := run(11, baseline.Entries, nil)
	if periodic.Entries[2].Tick != 11 || periodic.Entries[3].Tick != 11 {
		t.Fatal("group cadence")
	}
	partial := map[uint64]ViewEntry{2: baseline.Entries[2]}
	joined := run(2, partial, nil)
	if joined.Entries[2].Tick != 2 || joined.Entries[3].Tick != 2 {
		t.Fatal("newly visible member not refreshing group")
	}
	snapshot, _ := QuantizedSnapshot(Frame{Epoch: 1, Tick: 12, States: states})
	for _, objects := range [][]chunksync.Object{
		snapshot.Objects[:2],
		{snapshot.Objects[0], snapshot.Objects[1], snapshot.Objects[1]},
	} {
		bad := snapshot
		bad.Objects = objects
		if _, err := scene.Frame(states).Plan(bad, 1, nil, nil, DefaultReplicationPolicy()); err == nil {
			t.Fatal("partial or duplicated group accepted")
		}
	}
}

// 相同的组采样分别用完整对象与字段增量编码，比较真实 RC2 字节并逐帧核对解码结果。
// 不把“整组可见”说成省流：AOI 边缘会多发成员，收益来自量化、LOD 和字段未变时不重发。
func TestRigFieldDeltaBandwidth(t *testing.T) {
	var bodies []physx.Body
	var bones []BoneBinding
	for id := uint64(1); id <= 9; id++ {
		bodies = append(bodies, physx.Body{ID: id, Shape: physx.Sphere, Dimensions: physx.Vec3{.2}, Mass: 1})
		if id > 1 {
			bones = append(bones, BoneBinding{BodyID: id, Bone: fmt.Sprintf("Body/Bone%d", id)})
		}
	}
	index, err := NewRigIndex(bodies, []Rig{{Root: 2, Bones: bones}})
	if err != nil {
		t.Fatal(err)
	}
	scene := NewReplicationSceneWithRigs(bodies, nil, index)
	states := InitialFrame(1, bodies).States
	for i := range states {
		states[i].Position = physx.Vec3{1, float32(i) * .2, 1}
	}
	var full, delta chunksync.Cursor
	var fullReplica, deltaReplica chunksync.Replica
	var previous map[uint64]ViewEntry
	var fullBytes, deltaBytes int
	for tick := uint64(1); tick <= 120; tick++ {
		for i := 1; i < len(states); i++ {
			states[i].Position[0] += .02
		}
		snapshot, err := QuantizedSnapshot(Frame{Epoch: 1, Tick: tick, States: states})
		if err != nil {
			t.Fatal(err)
		}
		view, err := scene.Frame(states).Plan(snapshot, 1, nil, previous, ReplicationPolicy{})
		if err != nil {
			t.Fatal(err)
		}
		p, err := fullObjectFieldPlan(t, &full, view.Snapshot)
		if err != nil {
			t.Fatal(err)
		}
		q, err := delta.PlanFields(view.Snapshot, QuantizedLayout())
		if err != nil {
			t.Fatal(err)
		}
		if err := fullReplica.ApplyFields(p.Data, QuantizedLayout()); err != nil {
			t.Fatal(err)
		}
		if err := deltaReplica.ApplyFields(q.Data, QuantizedLayout()); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(fullReplica.Objects, deltaReplica.Objects) {
			t.Fatal("field delta changed poses")
		}
		if tick > 1 {
			fullBytes += len(p.Data)
			deltaBytes += len(q.Data)
		}
		if err := full.Commit(p); err != nil {
			t.Fatal(err)
		}
		if err := delta.Commit(q); err != nil {
			t.Fatal(err)
		}
		previous = view.Entries
	}
	if deltaBytes >= fullBytes {
		t.Fatalf("no field delta savings: full=%d delta=%d", fullBytes, deltaBytes)
	}
	t.Logf("8-bone rig, 119 position-only updates after full baseline: full=%d B (%.1f B/frame), delta=%d B (%.1f B/frame), reduction=%.1f%%", fullBytes, float64(fullBytes)/119, deltaBytes, float64(deltaBytes)/119, 100*(1-float64(deltaBytes)/float64(fullBytes)))
}

// 20 客户端观察 20 个八骨骼角色，20Hz 共 10s：确定性合成位置，不启动 native 或网络。
// 两条编码消费完全相同的 AOI/LOD 帧，统计含首次全量、RP4 头和一次关节断裂；不含 Level 下载与 TCP/NATS 开销。
func TestTwentyRigAOIBandwidth20Hz(t *testing.T) {
	for _, sleeping := range []bool{false, true} {
		t.Run(fmt.Sprintf("sleeping=%v", sleeping), func(t *testing.T) { measureTwentyRigBandwidth(t, sleeping) })
	}
}

func measureTwentyRigBandwidth(t *testing.T, sleeping bool) {
	const clients, bonesPerRig, frames, hz = 20, 8, 200, 20
	var bodies []physx.Body
	var states []physx.State
	var rigs []Rig
	var joints []JointRelation
	var definitions []physx.Joint
	var players []uint64
	for character := range clients {
		root := uint64(character*bonesPerRig + 1)
		players = append(players, root)
		rig := Rig{Root: root}
		for bone := range bonesPerRig {
			id := root + uint64(bone)
			position := physx.Vec3{float32(character%5)*8 + 1, 1 + float32(bone)*.2, float32(character/5)*8 + 1}
			bodies = append(bodies, physx.Body{ID: id, Motion: physx.Dynamic, Shape: physx.Sphere, Position: position, Dimensions: physx.Vec3{.2}, Mass: 1})
			states = append(states, physx.State{ID: id, Position: position, Rotation: physx.Quat{0, 0, 0, 1}, Sleeping: sleeping})
			rig.Bones = append(rig.Bones, BoneBinding{BodyID: id, Bone: fmt.Sprintf("Body/Bone%d", bone)})
			if bone > 0 {
				joints = append(joints, JointRelation{ID: id, A: id - 1, B: id, Kind: physx.Hinge})
				definitions = append(definitions, physx.Joint{ID: id, A: id - 1, B: id, Kind: physx.Hinge, BreakForce: 1000})
			}
		}
		rigs = append(rigs, rig)
	}
	// 这份预算必须也能经过真实关卡发布边界，不能只绕过 Level 校验跑复制层统计。
	level := Level{Version: LevelVersion, Name: "twenty-rigs", Revision: 1, Bodies: bodies, Players: players, Rigs: rigs, Joints: definitions}
	content, _, err := level.Content()
	if err != nil {
		t.Fatal("20-rig level cannot publish", err)
	}
	if _, err := DecodeLevel(content); err != nil {
		t.Fatal("20-rig published level cannot decode", err)
	}
	index, err := NewRigIndex(bodies, rigs)
	if err != nil {
		t.Fatal(err)
	}
	scene := NewReplicationSceneWithRigs(bodies, nil, index)
	type recipient struct {
		full, fields              chunksync.Cursor
		fullReplica, fieldReplica RoomReplica
		view                      map[uint64]ViewEntry
		visible                   map[uint64]bool
		joints                    map[uint64]JointRelation
	}
	recipients := make([]recipient, clients)
	var fullBytes, fieldBytes, visibleSum, visibleMax, relationBytes, relationFrames, idlePayloadMax int
	// 服务器物理保持 50Hz，客户端每秒取 20 个已提交帧；LOD 的 Tick 周期使用物理时钟。
	for sample := uint64(1); sample <= frames; sample++ {
		tick := sample * 5 / 2
		if !sleeping {
			for i := range states {
				states[i].Position[0] += .01
			}
		}
		if sample == 100 {
			joints[0].Broken = true
		}
		spatial, err := NewQuantizedSpatialFrameWithRigs(Frame{Epoch: 1, Tick: tick, States: states}, 10, index)
		if err != nil {
			t.Fatal(err)
		}
		replication := scene.Frame(states)
		for client := range recipients {
			r := &recipients[client]
			observer := rigs[client].Root
			visible, seen, err := spatial.Visible(observer, 12, 2, r.visible)
			if err != nil {
				t.Fatal(err)
			}
			visibleSum += len(seen)
			visibleMax = max(visibleMax, len(seen))
			view, err := replication.Plan(visible, observer, nil, r.view, DefaultReplicationPolicy())
			if err != nil {
				t.Fatal(err)
			}
			delta, nextJoints, err := PlanJointRelations(joints, seen, r.joints)
			if err != nil {
				t.Fatal(err)
			}
			jointData, err := encodeJointDelta(delta)
			if err != nil {
				t.Fatal(err)
			}
			if len(jointData) > 0 {
				if sample != 1 && sample != 100 {
					t.Fatalf("unchanged relation retransmitted at tick %d", tick)
				}
				relationFrames++
				relationBytes += len(jointData)
			}
			full, err := fullObjectFieldPlan(t, &r.full, view.Snapshot)
			if err != nil {
				t.Fatal(err)
			}
			fields, err := r.fields.PlanFields(view.Snapshot, QuantizedLayout())
			if err != nil {
				t.Fatal(err)
			}
			fullWire, err := RoomPayload(full.Data, InputAck{}, delta)
			if err != nil {
				t.Fatal(err)
			}
			fieldWire, err := RoomPayload(fields.Data, InputAck{}, delta)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.fullReplica.Apply(fullWire); err != nil {
				t.Fatal(err)
			}
			if err := r.fieldReplica.Apply(fieldWire); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(r.fullReplica.States, r.fieldReplica.States) || !reflect.DeepEqual(r.fullReplica.Joints, r.fieldReplica.Joints) {
				t.Fatal("full and field replicas diverged")
			}
			fullBytes += len(fullWire)
			fieldBytes += len(fieldWire)
			if sleeping && sample > 1 && len(jointData) == 0 {
				idlePayloadMax = max(idlePayloadMax, len(fieldWire))
			}
			if err := r.full.Commit(full); err != nil {
				t.Fatal(err)
			}
			if err := r.fields.Commit(fields); err != nil {
				t.Fatal(err)
			}
			r.view, r.visible, r.joints = view.Entries, seen, nextJoints
		}
	}
	if !sleeping && fieldBytes >= fullBytes {
		t.Fatal("moving group field delta did not reduce payload")
	}
	if relationFrames <= clients {
		t.Fatal("joint break not replicated")
	}
	if sleeping && idlePayloadMax != RoomHeaderBytes+36 {
		t.Fatalf("sleeping unchanged packet carries body or relation data: %d", idlePayloadMax)
	}
	seconds := float64(frames) / hz
	t.Logf("20 rigs x 8 bones, 20 observers, radius=12m margin=2m, %.0fs @20Hz sleeping=%v: full=%d B (%.3f KB/s/client), fields=%d B (%.3f KB/s/client), saving=%.1f%%; visible mean=%.1f max=%d; joint bytes=%d changed frames=%d/%d; idle packet=%d B", seconds, sleeping, fullBytes, float64(fullBytes)/clients/seconds/1000, fieldBytes, float64(fieldBytes)/clients/seconds/1000, 100*(1-float64(fieldBytes)/float64(fullBytes)), float64(visibleSum)/(clients*frames), visibleMax, relationBytes, relationFrames, clients*frames, idlePayloadMax)
}

// 对照编码器仍使用 RC2，但把整个 34B 状态看成一个字段，使任意变化都发送完整状态。
// 将单字段 mask 改写为物理协议的全部五字段 mask；长度和字段顺序完全相同，真实 RoomReplica 可直接解码。
func fullObjectFieldPlan(t testing.TB, cursor *chunksync.Cursor, snapshot chunksync.Snapshot) (*chunksync.Plan, error) {
	t.Helper()
	plan, err := cursor.PlanFields(snapshot, chunksync.FieldLayout{QuantizedBodyBytes})
	if err != nil {
		return nil, err
	}
	data := plan.Data
	at := 36 + int(binary.LittleEndian.Uint32(data[28:]))*8
	groups := binary.LittleEndian.Uint32(data[32:])
	for range groups {
		objects := binary.LittleEndian.Uint32(data[at+8:])
		at += 12
		for range objects {
			length := int(binary.LittleEndian.Uint16(data[at+8:]))
			if length != QuantizedBodyBytes+1 || data[at+10] != 1 {
				t.Fatal("unexpected full object fixture")
			}
			data[at+10] = 31
			at += 10 + length
		}
	}
	if at != len(data) {
		t.Fatal("unconsumed full object fixture")
	}
	return plan, nil
}

func TestLevelRigJointBudget(t *testing.T) {
	bodies, _, _ := rigFixture(t)
	joints := make([]physx.Joint, MaxLevelJoints+1)
	for i := range joints {
		joints[i] = physx.Joint{ID: uint64(i + 1), A: 1, B: 2, Kind: physx.Hinge, BreakForce: 1000}
	}
	level := Level{Version: LevelVersion, Name: "joint-budget", Revision: 1, Bodies: bodies, Players: []uint64{1}, Joints: joints[:MaxLevelJoints]}
	if err := level.Validate(); err != nil {
		t.Fatal("maximum joint budget rejected", err)
	}
	level.Joints = joints
	if level.Validate() == nil {
		t.Fatal("oversized joint level accepted")
	}
	if ValidateMechanisms(bodies, nil, joints) == nil {
		t.Fatal("direct spec bypassed joint budget")
	}
}
