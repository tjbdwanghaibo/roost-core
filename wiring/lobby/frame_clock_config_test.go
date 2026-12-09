package lobby

import (
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"strings"
	"testing"
)

func TestFrameModeConfigIsExplicitAndValidated(t *testing.T) {
	t.Setenv(keyEnv, testKey)
	cfg := validConfig("roost:test:lobby")
	cfg.Set("server_type", "lobby")
	cfg.Set("sid", 1)
	const prefix = "lobby.games.party.modes.duel."
	cfg.Set(prefix+"frame_policy", "arena_v1")
	mod := NewMod(nil)
	if err := mod.Init(cfg); err != nil {
		t.Fatal(err)
	}
	r := mod.cfg.Lobby.Games["party"].rule()
	if r.FramePolicies["duel"] != "arena_v1" || len(r.FramePolicies) != 1 || r.Delivery != "" {
		t.Fatalf("rules: %+v", r)
	}
	cfg.Set(prefix+"delivery", "session")
	cfg.Set(prefix+"policy", "reliable_v1")
	if err := app.CheckConfig(cfg, mod); err != nil {
		t.Fatal(err)
	}
	if err := mod.Init(cfg); err != nil {
		t.Fatal(err)
	}
	r = mod.cfg.Lobby.Games["party"].rule()
	if r.FramePolicies["duel"] != "arena_v1" || r.Modes["duel"].Delivery != "session" || r.Modes["duel"].Policy != "reliable_v1" {
		t.Fatalf("lost joint rule: %+v", r)
	}
	for _, test := range []struct{ frame, delivery, policy string }{{"Arena", "", ""}, {"arena_v1", "session", ""}, {"arena_v1", "recoverable", "duel"}} {
		cfg.Set(prefix+"frame_policy", test.frame)
		cfg.Set(prefix+"delivery", test.delivery)
		cfg.Set(prefix+"policy", test.policy)
		for _, err := range []error{app.CheckConfig(cfg, mod), mod.Init(cfg)} {
			if err == nil || !strings.Contains(err.Error(), "lobby.games.party") {
				t.Fatalf("invalid rule accepted: %+v, %v", test, err)
			}
		}
	}
}
