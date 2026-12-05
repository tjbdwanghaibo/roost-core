package lobby

import (
	"strings"
	"testing"
	"time"
)

func TestGameDefaultAndModeDeliveryOverrides(t *testing.T) {
	t.Setenv(keyEnv, testKey)
	cfg := validConfig("roost:test:lobby")
	cfg.Set("lobby.games.party.delivery", "recoverable")
	cfg.Set("lobby.games.party.policy", "cards_v1")
	cfg.Set("lobby.games.party.recovery_window", "15m")
	cfg.Set("lobby.games.party.modes.practice.delivery", "legacy")
	cfg.Set("lobby.games.party.modes.football.delivery", "session")
	cfg.Set("lobby.games.party.modes.football.policy", "football_v2")
	mod := NewMod(nil)
	if err := mod.Init(cfg); err != nil {
		t.Fatal(err)
	}
	r := mod.cfg.Lobby.Games["party"].rule()
	if r.Delivery != "recoverable" || r.RecoveryWindow != 15*time.Minute || r.Policy != "cards_v1" {
		t.Fatalf("game default: %+v", r)
	}
	practice, ok := r.Modes["practice"]
	if !ok || practice.Delivery != "" || practice.Policy != "" || practice.RecoveryWindow != 0 {
		t.Fatalf("legacy override inherited privileges: %+v", practice)
	}
	football := r.Modes["football"]
	if football.Delivery != "session" || football.Policy != "football_v2" || football.RecoveryWindow != 0 {
		t.Fatalf("session override: %+v", football)
	}
	cfg.Set("lobby.games.party.modes.football.recovery_window", "10m")
	if err := NewMod(nil).Init(cfg); err == nil || !strings.Contains(err.Error(), "football") {
		t.Fatalf("session accepted takeover window: %v", err)
	}
}
