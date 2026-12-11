package roost

import (
	"context"
	"testing"
)

func TestModuleMatchmakingGenerated(t *testing.T) {
	root, roost, _ := moduleProject(t, "matchmakingplay")
	roost("module", "add", "matchmaking")
	report, err := VerifyModules(context.Background(), root, nil, nil)
	if err != nil {
		t.Fatalf("matchmaking: %v %+v", err, report)
	}
	checkTaskModuleRows(t, report, map[string]int{"room": 44, "facebook": 9, "team": 32, "matchroom": 12, "room+matchroom": 1, "matchmaking": 17})
	roost("module", "add", "rehome")
	report, err = VerifyModules(context.Background(), root, nil, nil)
	if err != nil {
		t.Fatalf("matchmaking/rehome: %v %+v", err, report)
	}
	checkTaskModuleRows(t, report, map[string]int{"room": 44, "facebook": 9, "team": 32, "matchroom": 12, "room+matchroom": 1, "matchmaking": 17, "rehome": 64, "team+rehome": 2, "matchmaking+rehome": 2})
	before := moduleProjectDigest(t, root)
	roost("module", "add", "team", "matchroom", "matchmaking")
	if moduleProjectDigest(t, root) != before {
		t.Fatal("repeat install changed project")
	}

	runGeneratedGo(t, root, "test", "-race", "-count=2", "-run", "^TestMatchmaking|^TestMatchroom|^TestTeam|^TestWithMatchmakingRehome|^TestWithRoomMatchroom", "./game/handler", "./game/modules/matchmaking", "./game/controllers")
}
