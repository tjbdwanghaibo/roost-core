package lobby

import (
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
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

// 配置文件里的键不分大小写，加载后一律小写：modes.Ball 到大厅手里就是 ball（大厅按小写找规则，客户端传 Ball
// 也落在它上面）。policy 是值，保留原样；Relay 登记的策略名只有小写，大写的名字对不上任何 Relay，
// 加载时就拒绝并点名是哪个游戏、哪个玩法，不留到运行期表现成 no_relay。
func TestDeliveryConfigNamesAreCheckedAtLoad(t *testing.T) {
	t.Setenv(keyEnv, testKey)
	load := func(policy string) (*Mod, error) {
		cfg := viper.New()
		cfg.SetConfigType("yaml")
		text := `
lobby:
  key_prefix: roost:test:lobby
  token_key_env: ` + keyEnv + `
  relay_registry_prefix: /test/relays/
  subject: roost.test.lobby
  games:
    party:
      max_members: 4
      modes:
        Ball: {delivery: session, policy: ` + policy + `}
`
		if err := cfg.ReadConfig(strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
		mod := NewMod(nil)
		return mod, mod.Init(cfg)
	}
	mod, err := load("ball_v1")
	if err != nil {
		t.Fatal(err)
	}
	rule := mod.cfg.Lobby.Games["party"].rule()
	if got, ok := rule.Modes["ball"]; !ok || len(rule.Modes) != 1 || got.Delivery != "session" || got.Policy != "ball_v1" {
		t.Fatalf("modes.Ball loaded as %+v; want the single lowercase key ball", rule.Modes)
	}
	if _, err := load("Ball_V1"); err == nil || !strings.Contains(err.Error(), "lobby.games.party") || !strings.Contains(err.Error(), "ball") {
		t.Fatalf("uppercase policy name: Init = %v; want a refusal naming lobby.games.party and mode ball", err)
	}
}
