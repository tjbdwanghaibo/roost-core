package roomhost

import (
	"github.com/spf13/cobra"
	"github.com/tjbdwanghaibo/roost-core/framework/app"
	"github.com/tjbdwanghaibo/roost-core/framework/app/buildinfo"
	rooms "github.com/tjbdwanghaibo/roost-core/service/physicsroom"
	kitetcd "github.com/tjbdwanghaibo/roost-core/wiring/etcd"
	kitnats "github.com/tjbdwanghaibo/roost-core/wiring/nats"
	roomwiring "github.com/tjbdwanghaibo/roost-core/wiring/physicsroom"
)

// RunOwner 使用与 PhysX 相同的 App、单实例锁、NATS 和生成的 Rooms handler。这里没有玩家监听器。
// args 包含 physicsroom 子命令；场景及资产只来自 owner 的本地配置，不由 RPC 请求指定路径。
func RunOwner(args []string, configure func(*cobra.Command), open func(string) (rooms.PlayWorld, error)) error {
	cfg := rooms.DefaultConfig(nil)
	cfg.MaxPlayers = 5
	cfg.OpenPlay = open
	a := app.New("jolt-room-owner", buildinfo.VersionString()).Singleton(kitetcd.SingletonStore)
	configure(a.RootCmd())
	a.RegisterServer(app.ServiceName(rooms.ServiceType), roomwiring.NewServer(), kitnats.NewNatsMod(nil), roomwiring.NewMod(cfg))
	a.RootCmd().SetArgs(args)
	return a.Execute()
}
