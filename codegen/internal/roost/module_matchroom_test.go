package roost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// Simulate an installed room whose catalog has changed since installation. The
// installed IDs and business files are authoritative; a new matchroom can be added,
// but its current catalog's invite test cannot be attached to that room implicitly.
func TestModuleAddingMatchroomToAnotherRoomVersion(t *testing.T) {
	t.Parallel()
	root, roost, try := moduleProject(t, "oldroom")
	roost("module", "add", "room")
	m, err := LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	installed := m.Modules["room"]
	installed.Digest = "previous-room-catalog"
	m.Modules["room"] = installed
	if err := saveManifest(root, m); err != nil {
		t.Fatal(err)
	}
	before := moduleProjectDigest(t, root)
	for _, command := range []string{"plan", "add"} {
		if _, err := try("module", command, "room", "matchroom"); err == nil || !strings.Contains(err.Error(), "module room with matchroom: room was installed from another version") {
			t.Fatalf("explicit %s should refuse incompatible glue: %v", command, err)
		}
		if moduleProjectDigest(t, root) != before {
			t.Fatalf("explicit %s changed the project", command)
		}
	}
	var plan ModulePlan
	if err := json.Unmarshal([]byte(roost("module", "plan", "matchroom", "--json")), &plan); err != nil {
		t.Fatal(err)
	}
	if len(plan.Glue) != 0 || len(plan.GlueNotes) != 1 || !strings.Contains(plan.GlueNotes[0], "glue room with matchroom: not added because room was installed from another version") || moduleProjectDigest(t, root) != before {
		t.Fatalf("implicit plan should explain, not write, the missing glue: %+v", plan)
	}
	if output := roost("module", "add", "matchroom"); !strings.Contains(output, plan.GlueNotes[0]) {
		t.Fatalf("install should explain the missing glue: %s", output)
	}
	m, err = LoadManifest(root)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m.Modules["room"], installed) || m.Modules["matchroom"].Digest == "" {
		t.Fatalf("ownership changed or matchroom not installed: %+v", m.Modules)
	}
	if _, err := os.Stat(filepath.Join(root, "game/handler/room_matchroom_test.go")); !os.IsNotExist(err) {
		t.Fatalf("incompatible invite glue should not have been written: %v", err)
	}
}

func TestModuleMatchroomGenerated(t *testing.T) {
	root, roost, _ := moduleProject(t, "matchroomplay")
	roost("module", "add", "matchroom")
	report, err := VerifyModules(context.Background(), root, nil, nil)
	if err != nil {
		t.Fatalf("matchroom: %v %+v", err, report)
	}
	checkTaskModuleRows(t, report, map[string]int{"room": 44, "matchroom": 12, "room+matchroom": 1})
	before := moduleProjectDigest(t, root)
	roost("module", "add", "room", "matchroom")
	if moduleProjectDigest(t, root) != before {
		t.Fatal("repeat install changed project")
	}
	recipeMutationMustFail(t, root, "game/components/matchroom/matchroom.go", `state.GetMatchID() != "" && !slices.Contains`, `false && state.GetMatchID() != "" && !slices.Contains`, "./game/handler", "TestMatchroomRejectsOutsiderWithoutTakingReservedSeat", "outsider admitted:")
	runGeneratedGo(t, root, "test", "-race", "-count=2", "-run", "^TestRoom|^TestMatchroom|^TestWithRoomMatchroom", "./game/handler", "./game/modules/matchroom", "./game/controllers")
}
