package relay

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
)

func TestShortHeaderConfigAndAdvertisementRoundTrip(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	boots := map[string]bool{}
	for _, tc := range []struct {
		name, yaml string
		short, dl1 bool
	}{
		{"default", "", false, false}, {"off", "short_header: false", false, false},
		{"ordinary", "short_header: true", true, false}, {"restart", "short_header: true", true, false},
		{"dl1 only", deliveryTestPolicies, false, true}, {"both", "short_header: true\n  " + deliveryTestPolicies, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig()
			if tc.yaml != "" {
				cfg = deliveryConfig(t, tc.yaml)
			}
			m := NewMod()
			if err := app.CheckConfig(cfg, m); err != nil {
				t.Fatal(err)
			}
			if err := m.Init(cfg); err != nil {
				t.Fatal(err)
			}
			r := deliveryRegistry(t, cfg, nil)
			if err := m.Provide(r); err != nil {
				t.Fatal(err)
			}
			rt := app.MustLookup[*runtime](r, runtimeName)
			active, value := rt.server.Config(), rt.advertiser.value()
			var ad lobby.Relay
			if err := json.Unmarshal([]byte(value), &ad); err != nil {
				t.Fatal(err)
			}
			if active.ShortHeader != tc.short || ad.ShortHeader != tc.short || strings.Contains(value, `"short_header"`) != tc.short || ad.Instance != active.Instance || (len(ad.DeliveryProfiles) > 0) != tc.dl1 {
				t.Fatalf("short_header config=%t advert=%s", active.ShortHeader, value)
			}
			if tc.short || tc.dl1 {
				if ad.BootID == "" || ad.BootID != active.DeliveryBootID || boots[ad.BootID] {
					t.Fatalf("wrong or reused process identity: %s", value)
				}
				boots[ad.BootID] = true
			} else if ad.BootID != "" {
				t.Fatalf("legacy registration changed: %s", value)
			}
		})
	}
}
