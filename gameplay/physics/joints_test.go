package physics

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/sync/chunksync"
	"github.com/tjbdwanghaibo/roost-core/infra/physics/physx"
)

func jointGoldenFrames(t *testing.T) map[string]string {
	t.Helper()
	states := []physx.State{
		{ID: 1, Position: physx.Vec3{1, 1, 0}, Rotation: physx.Quat{0, 0, 0, 1}},
		{ID: 2, Position: physx.Vec3{2, 1, 0}, Rotation: physx.Quat{0, 0, 0, 1}},
	}
	joints := []JointRelation{
		{ID: 10, A: 1, B: 2, Kind: physx.Hinge, AnchorA: physx.Vec3{.25, 0, 0}},
		{ID: 11, A: 1, AnchorB: physx.Vec3{0, 5, 0}},
	}
	var cursor chunksync.Cursor
	var baseline map[uint64]JointRelation
	var replica RoomReplica
	out := make(map[string]string)
	for i, name := range []string{"Full", "Broken", "Removed", "Updated", "Reset"} {
		epoch, tick := uint64(1), uint64(i+1)
		switch name {
		case "Broken":
			joints[0].Broken = true
			states[0].Position[0] = 1.5
		case "Removed":
			joints = joints[1:]
		case "Updated":
			joints[0].AnchorB[1] = 6
		case "Reset":
			epoch, tick, baseline = 2, 1, nil
			joints = []JointRelation{{ID: 12, A: 1, B: 2}}
		}
		snapshot, err := QuantizedSnapshot(Frame{Epoch: epoch, Tick: tick, States: states})
		if err != nil {
			t.Fatal(err)
		}
		p, err := cursor.PlanFields(snapshot, QuantizedLayout())
		if err != nil {
			t.Fatal(err)
		}
		delta, next, err := PlanJointRelations(joints, map[uint64]bool{1: true, 2: true}, baseline)
		if err != nil {
			t.Fatal(err)
		}
		data, err := RoomPayload(p.Data, InputAck{}, delta)
		if err != nil {
			t.Fatal(err)
		}
		if err = replica.Apply(data); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(replica.Joints, next) {
			t.Fatalf("%s relations: %+v", name, replica.Joints)
		}
		if err = cursor.Commit(p); err != nil {
			t.Fatal(err)
		}
		baseline = next
		out[name] = base64.StdEncoding.EncodeToString(data)
	}
	return out
}

func TestJointGoldenSharedWithCSharp(t *testing.T) {
	want := jointGoldenFrames(t)
	const path = "../../client/physics-viewer/tests/rig-joints.json"
	if os.Getenv("ROOST_UPDATE_GOLDEN") == "1" {
		data, err := json.MarshalIndent(want, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(path, append(data, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]string
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("shared RP4 joint fixture drift")
	}
}

func TestJointPlanVisibilityAndIdleBytes(t *testing.T) {
	joints := []JointRelation{{ID: 3, A: 1, B: 2, AnchorA: physx.Vec3{.001, 0, 0}}}
	delta, baseline, err := PlanJointRelations(joints, map[uint64]bool{1: true}, nil)
	if err != nil || len(delta.Upserts) != 1 {
		t.Fatal(delta, err)
	}
	// 对端不可见仍保留关系；低于线上精度的变化不污染待发送增量。
	joints[0].AnchorA[0] = .002
	delta, _, err = PlanJointRelations(joints, map[uint64]bool{1: true}, baseline)
	if err != nil || len(delta.Upserts) != 0 || len(delta.Removed) != 0 {
		t.Fatal(delta, err)
	}
	wire, err := encodeJointDelta(delta)
	if err != nil || len(wire) != 0 {
		t.Fatal("idle relation section must be empty", err)
	}
	delta, next, err := PlanJointRelations(joints, nil, baseline)
	if err != nil || len(next) != 0 || !reflect.DeepEqual(delta.Removed, []uint64{3}) {
		t.Fatal(delta, err)
	}
	delta, _, err = PlanJointRelations(joints, map[uint64]bool{2: true}, next)
	if err != nil || len(delta.Upserts) != 1 {
		t.Fatal("re-entry needs relation baseline", err)
	}
	for _, bad := range []JointRelation{
		{ID: 3, A: 1, B: 1}, {ID: 3, A: 1, Kind: 2},
		{ID: 3, A: 1, AnchorA: physx.Vec3{float32(math.NaN()), 0, 0}},
	} {
		if _, _, err = PlanJointRelations([]JointRelation{bad}, map[uint64]bool{1: true}, nil); err == nil {
			t.Fatal("invalid joint accepted", bad)
		}
	}
}

func TestMalformedJointDoesNotPublishPoseOrAck(t *testing.T) {
	g := jointGoldenFrames(t)
	full, _ := base64.StdEncoding.DecodeString(g["Full"])
	delta, _ := base64.StdEncoding.DecodeString(g["Broken"])
	var r RoomReplica
	if err := r.Apply(full); err != nil {
		t.Fatal(err)
	}
	before := r
	mutations := []func([]byte){
		func(b []byte) { binary.LittleEndian.PutUint32(b[20:], math.MaxUint32) },
		func(b []byte) { binary.LittleEndian.PutUint16(b[26:], 1025) },
		func(b []byte) { b[28+24] = 2 }, // unsupported kind
		func(b []byte) { b[28+25] = 2 }, // unknown flag
		func(b []byte) { binary.LittleEndian.PutUint64(b[28:], 0) },
		func(b []byte) { binary.LittleEndian.PutUint64(b[28+16:], 1) },
	}
	for i, mutate := range mutations {
		bad := bytes.Clone(delta)
		mutate(bad)
		if err := r.Apply(bad); err == nil {
			t.Fatalf("mutation %d accepted", i)
		}
		if !reflect.DeepEqual(r, before) {
			t.Fatalf("mutation %d published partial frame", i)
		}
	}
	for n := 0; n < len(delta); n++ {
		if err := r.Apply(delta[:n]); err == nil || !reflect.DeepEqual(r, before) {
			t.Fatalf("truncated frame %d changed baseline", n)
		}
	}
	if err := r.Apply(delta); err != nil {
		t.Fatal(err)
	}
	if !r.Joints[10].Broken || r.States[1].Position[0] != 1.5 {
		t.Fatal("valid frame did not publish both state kinds")
	}
}

func TestJointDuplicateAndFullResetValidation(t *testing.T) {
	j := JointRelation{ID: 1, A: 2}
	for _, delta := range []JointDelta{
		{Removed: []uint64{1, 1}}, {Upserts: []JointRelation{j, j}},
		{Removed: []uint64{1}, Upserts: []JointRelation{j}},
	} {
		if _, err := encodeJointDelta(delta); err == nil {
			t.Fatal("duplicate joint change accepted")
		}
	}
	b, err := encodeJointDelta(JointDelta{Removed: []uint64{1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = applyJointDelta(b, nil, true); err == nil {
		t.Fatal("full with removals accepted")
	}
	// 不要求所有端点都在姿态基线；世界/静态/视野外端点合法。
	b, err = encodeJointDelta(JointDelta{Upserts: []JointRelation{j}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = applyJointDelta(b, nil, true); err != nil {
		t.Fatal(err)
	}
	binary.LittleEndian.PutUint32(b[4+26:], math.MaxInt32)
	binary.LittleEndian.PutUint32(b[4+30:], uint32(1<<31))
	if _, err = applyJointDelta(b, nil, true); err != nil {
		t.Fatal("valid int32 anchor refused after float conversion", err)
	}
	if _, err = applyJointDelta(make([]byte, 4), nil, false); err == nil {
		t.Fatal("noncanonical empty relation section accepted")
	}
}
