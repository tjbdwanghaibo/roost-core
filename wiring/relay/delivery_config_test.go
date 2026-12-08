package relay

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/service/lobby"
	domain "github.com/tjbdwanghaibo/roost-core/service/relay"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

const deliveryTestPolicies = `delivery_policies:
    party-v1:
      '42': [intent, event]
      '4294967295': [latest, delta, transient]
    other-v1:
      '42': [transient]
`

// 启用项走 YAML → Viper → 配置声明，不直接构造 domain.Config。
func deliveryConfig(t *testing.T, block string) *viper.Viper {
	t.Helper()
	c := testConfig()
	c.SetConfigType("yaml")
	if err := c.ReadConfig(strings.NewReader("relay:\n  " + block)); err != nil {
		t.Fatal(err)
	}
	return c
}

func deliveryRegistry(t *testing.T, cfg *viper.Viper, log fnats.JetStreamLog) *app.Registry {
	t.Helper()
	r := app.NewRegistry(cfg)
	registerTestRedis(t, r)
	if err := r.RegisterBatch(app.Capability{Name: mods.ModNatsRaw, Value: newFakeNats()}, app.Capability{Name: mods.ModEtcd, Value: newFakeEtcd()}); err != nil {
		t.Fatal(err)
	}
	if log != nil {
		if err := r.Register(mods.ModNatsLog, log); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestDeliveryConfigAndLegacyAdvertisement(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	wantPolicies := map[string]map[uint32]uint32{
		"party-v1": {42: 1<<wire.DeliveryIntent | 1<<wire.DeliveryEvent, math.MaxUint32: 1<<wire.DeliveryLatest | 1<<wire.DeliveryDelta | 1<<wire.DeliveryTransient},
		"other-v1": {42: 1 << wire.DeliveryTransient},
	}
	// 独立金样：大端 (42,6),(4294967295,56) 与 (42,32) 的 SHA-256。
	wantDigests := map[string]string{
		"party-v1": "eb6eee0d983d164593c559bdcf90a020c7c6001d91ab1c1ce434fed7f9761011",
		"other-v1": "57fe0bb1deee9b33c647bd1626b48815626105dadeaffd41259f96e269db598c",
	}
	if starter := NewMod().ConfigSchema().StarterYAML(map[string]string{"project": "sample"}); strings.Contains(starter, "delivery_policies:") || strings.Contains(starter, "delivery_bucket:") {
		t.Fatalf("starter unexpectedly configures DL1: %s", starter)
	}
	boots := map[string]bool{}
	for _, tc := range []struct {
		name string
		cfg  *viper.Viper
		dl1  bool
	}{
		{"legacy", testConfig(), false}, {"empty", deliveryConfig(t, "delivery_policies: {}"), false},
		{"session", deliveryConfig(t, deliveryTestPolicies), true}, {"restarted", deliveryConfig(t, deliveryTestPolicies), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := NewMod()
			if err := app.CheckConfig(tc.cfg, m); err != nil {
				t.Fatal(err)
			}
			if err := m.Init(tc.cfg); err != nil {
				t.Fatal(err)
			}
			// 注册有一个一旦被调用就 panic 的日志。无 bucket 时连探测 JetStream 都不该做。
			r := deliveryRegistry(t, tc.cfg, struct{ fnats.JetStreamLog }{})
			if err := m.Provide(r); err != nil {
				t.Fatal(err)
			}
			rt := app.MustLookup[*runtime](r, runtimeName)
			active := rt.server.Config()
			if active.DeliveryStore != nil {
				t.Fatal("unconfigured store installed")
			}
			value := rt.advertiser.value()
			if !tc.dl1 {
				if len(active.DeliveryPolicies) != 0 || value != `{"instance":"relay-3","tcp_addr":"relay.test:7100"}` {
					t.Fatalf("legacy DL1 state or changed advertisement: policies=%v advert=%s", active.DeliveryPolicies, value)
				}
				return
			}
			var adv lobby.Relay // 通过另一端的 JSON 声明消费实际广告。
			if err := json.Unmarshal([]byte(value), &adv); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(active.DeliveryPolicies, wantPolicies) || !reflect.DeepEqual(adv.DeliveryPolicies, wantDigests) || !reflect.DeepEqual(adv.DeliveryProfiles, []string{"session"}) || adv.BootID == "" || adv.BootID != active.DeliveryBootID || boots[adv.BootID] {
				t.Fatalf("invalid or reused session identity / policy: policies=%v advertisement=%s", active.DeliveryPolicies, value)
			}
			boots[adv.BootID] = true
		})
	}
}

func TestDeliveryConfigRefusesInvalidPoliciesBeforeProviding(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	for name, block := range map[string]string{
		"no policies": "delivery_bucket: roomlog", "bad bucket": "delivery_bucket: 'bad.*'\n  " + deliveryTestPolicies,
		"unknown kind": "delivery_policies: {party: {'1': [last]}}", "control kind": "delivery_policies: {party: {'1': [applied]}}",
		"empty list": "delivery_policies: {party: {'1': []}}", "duplicate kind": "delivery_policies: {party: {'1': [event, event]}}",
		"zero message": "delivery_policies: {party: {'0': [event]}}", "aliased message": "delivery_policies: {party: {'01': [event]}}",
		"oversize message": "delivery_policies: {party: {'4294967296': [event]}}", "invalid policy name": "delivery_policies: {'*': {'1': [event]}}",
	} {
		t.Run(name, func(t *testing.T) {
			cfg, m := deliveryConfig(t, block), NewMod()
			for _, err := range []error{app.CheckConfig(cfg, m), m.Init(cfg)} {
				if err == nil || !strings.Contains(err.Error(), "relay.delivery_") {
					t.Fatalf("config accepted or unhelpful error: %v", err)
				}
			}
		})
	}
}

func TestDeliveryBucketRequiresWorkingLogBeforeRegistration(t *testing.T) {
	t.Setenv(testKeyEnv, testKey)
	cfg := deliveryConfig(t, "delivery_bucket: MATCH_TEST\n  "+deliveryTestPolicies)
	failing := &exactDeliveryLog{err: errors.New("R3 unavailable")}
	for _, log := range []fnats.JetStreamLog{nil, struct{ fnats.JetStreamLog }{}, failing} {
		m := NewMod()
		if err := m.Init(cfg); err != nil {
			t.Fatal(err)
		}
		r := deliveryRegistry(t, cfg, log)
		if err := m.Provide(r); err == nil || !strings.Contains(err.Error(), "relay.delivery_bucket") {
			t.Fatalf("configured but unavailable durable store: %v", err)
		}
		for _, name := range []app.ModName{CapabilityName, runtimeName} {
			if _, ok := r.Get(name); ok {
				t.Fatalf("published %q despite unavailable durable store", name)
			}
		}
	}
	if failing.called != 1 {
		t.Fatalf("expected real store construction to attempt exact R3 validation, calls=%d", failing.called)
	}
	log := &exactDeliveryLog{}
	m, r := NewMod(), deliveryRegistry(t, cfg, log)
	if err := m.Init(cfg); err != nil {
		t.Fatal(err)
	}
	if err := m.Provide(r); err != nil {
		t.Fatal(err)
	}
	rt := app.MustLookup[*runtime](r, runtimeName)
	var adv lobby.Relay
	if err := json.Unmarshal([]byte(rt.advertiser.value()), &adv); err != nil {
		t.Fatal(err)
	}
	if log.called != 1 || log.cfg.Bucket != "MATCH_TEST" || log.cfg.Replicas != 3 || rt.server.Config().DeliveryStore == nil || !reflect.DeepEqual(adv.DeliveryProfiles, []string{"session", "recoverable"}) || adv.BootID != rt.server.Config().DeliveryBootID || len(adv.DeliveryPolicies) != 2 {
		t.Fatalf("wrong R3 config or advertisement: log=%+v advert=%+v", log, adv)
	}
}

type exactDeliveryLog struct {
	fnats.JetStreamLog
	called int
	cfg    fnats.LogKVConfig
	err    error
}

func (l *exactDeliveryLog) ExactKeyValue(_ context.Context, cfg fnats.LogKVConfig) (fnats.LogKV, error) {
	l.called++
	l.cfg = cfg
	if l.err != nil {
		return nil, l.err
	}
	return struct{ fnats.LogKV }{}, nil
}

func TestDeliveryNATSWireFieldsAndLegacyOmission(t *testing.T) {
	for _, generation := range []uint64{0, math.MaxUint64} {
		admit := domain.AdmitRequest{Room: "r", Account: "a", Relay: "s"}
		report := domain.Report{Type: domain.EventHeartbeat, Room: "r", Relay: "s", Seq: 1}
		if generation != 0 {
			admit.Delivery, admit.Policy = "recoverable", "party-v1"
			admit.Incarnation, admit.Generation, admit.BootID = "room-inc", generation, "process-boot"
			report.Incarnation, report.Generation, report.BootID = admit.Incarnation, generation, admit.BootID
		}
		n := newFakeNats()
		if err := (natsAdmission{client: n, subject: "v"}).Admit(context.Background(), admit); err != nil {
			t.Fatal(err)
		}
		(natsReporter{client: n, subject: "events"}).Report(report)
		if len(n.published) != 1 {
			t.Fatalf("lost report: %+v", n.published)
		}
		var asked lobby.RelayVerifyRequest
		if err := json.Unmarshal(n.lastRequest().data, &asked); err != nil || asked != (lobby.RelayVerifyRequest{Room: admit.Room, Account: admit.Account, Relay: admit.Relay, Delivery: admit.Delivery, Policy: admit.Policy, Incarnation: admit.Incarnation, Generation: generation, BootID: admit.BootID}) {
			t.Fatalf("lobby reads admission as %+v: %v", asked, err)
		}
		var event lobby.RoomEvent
		if err := json.Unmarshal(n.published[0].data, &event); err != nil || event.Generation != generation || event.Incarnation != report.Incarnation || event.BootID != report.BootID {
			t.Fatalf("lobby reads report as %+v: %v", event, err)
		}
		if generation == 0 && string(n.lastRequest().data) != `{"room":"r","account":"a","relay":"s"}` {
			t.Fatalf("changed legacy admission: %s", n.lastRequest().data)
		}
		for _, data := range [][]byte{n.lastRequest().data, n.published[0].data} {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{"generation": `"18446744073709551615"`, "boot_id": `"process-boot"`, "incarnation": `"room-inc"`} {
				if generation == 0 {
					want = ""
				}
				if got := string(fields[key]); got != want {
					t.Fatalf("%s: %s = %s, want %s", data, key, got, want)
				}
			}
		}
	}
}
