package gate

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/spf13/viper"
	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	fnats "github.com/tjbdwanghaibo/roost-core/infra/network/nats"
	"github.com/tjbdwanghaibo/roost-core/wiring/mods"
)

// offlineRaw 只满足 Provide 阶段的构造检查（报 MaxPayload、按收件箱派生）；Provide 不收发消息。
type offlineRaw struct{ fnats.RawClient }

func (offlineRaw) MaxPayload() (int64, error)                 { return 8 << 20, nil }
func (r offlineRaw) ForInbox(string) (fnats.RawClient, error) { return r, nil }

type acceptAll struct{}

func (acceptAll) Matches(context.Context, string, int32, string) (bool, error) { return true, nil }

// 启用 reserved 容量档的 Gate 要把 Gate 运行时和与它握手绑定的玩家 TCPServer 一起交给 fpsroute
// （Handlers.Gate / Handlers.PlayerTCP）。正式 GateMod 必须把这对对象都登记出来，否则容量档无法启用。
func TestGateModProvidesThePlayerTCPPairedWithItsGate(t *testing.T) {
	catalog, err := sessroute.Freeze(sessroute.DefaultIDs(), 32<<10)
	if err != nil {
		t.Fatal(err)
	}
	options := DefaultOptions()
	options.TCP.Enabled = true
	options.TCP.Addr = "127.0.0.1:0"
	options.Authenticator = gateway.AuthenticatorFunc(func(context.Context, string, net.Addr) (gateway.Principal, error) {
		return gateway.Principal{}, errors.New("not used")
	})
	options.Ready = func() bool { return false }
	options.ResolveGame = func(context.Context, int32) (gateway.ProcessIdentity, error) {
		return gateway.ProcessIdentity{}, errors.New("not used")
	}
	options.Routes = &gateway.RouteOptions{Catalog: catalog,
		Authorize: func(context.Context, gateway.ProcessIdentity, gateway.RouteGrant) error { return nil },
		Forward:   func(context.Context, gateway.RouteGrant, uint32, []byte) error { return nil }}
	registry := app.NewRegistry(viper.New())
	if err := registry.RegisterBatch(
		app.Capability{Name: app.ModSingletonIncarnation, Value: app.SingletonIncarnation{Sid: 2, Token: "gate000000000002"}},
		app.Capability{Name: app.ModSingletonIdentityChecker, Value: app.SingletonIdentityChecker(acceptAll{})},
		app.Capability{Name: mods.ModNatsRaw, Value: fnats.RawClient(offlineRaw{})},
	); err != nil {
		t.Fatal(err)
	}
	mod := NewGateMod(options)
	if err := mod.Init(viper.New()); err != nil {
		t.Fatal(err)
	}
	if err := mod.Provide(registry); err != nil {
		t.Fatal(err)
	}
	runtime, ok := app.Lookup[*gateway.Gate](registry, GateName)
	if !ok {
		t.Fatal("Gate runtime not registered")
	}
	tcp, ok := app.Lookup[*gateway.TCPServer](registry, GatePlayerTCPName)
	if !ok || tcp == nil {
		t.Fatal("player TCP server paired with the Gate is not registered; a reserved-capacity Gate cannot fill fpsroute Handlers.PlayerTCP")
	}
	if err := runtime.EnableFPSCapacity(tcp, 4, catalog.Profile(), catalog.FrameLimit()); err != nil {
		t.Fatalf("registered TCP server is not the one bound to this Gate: %v", err)
	}
}
