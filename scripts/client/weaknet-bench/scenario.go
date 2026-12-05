package main

import (
	"context"
	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/infra/network/gateway"
	"time"
)

const (
	inputMessage            uint32 = 100
	inputReply              uint32 = 101
	snapshotMessage         uint32 = 102
	snapshotReply           uint32 = 103
	stateMessage            uint32 = 200
	snapshotDataMessage     uint32 = 201
	snapshotDownloadMessage uint32 = 202
)

// 场景适配只使用正式领域 API。网络故障和测量不进入生产代码。
// Input 的业务序号由客户端生成；Observe 在客户端解码后提取已展示输入的序号。
type scenario interface {
	Join(context.Context, int, gateway.ConnectionSession) error
	Input(context.Context, int, uint64) error
	Snapshot(context.Context, int) error
	Tick(context.Context) error
	Close() error
	Details() map[string]any
}

type scenarioConfig struct {
	ls5              *ls5Authority // terminal evidence only; nil outside the LS5 lockstep run
	SingleRoomStudy  bool          // 专用 VM 的固定百人运行时世界；不改变通用关卡格式。
	SnapshotDownload bool
	Players          int
	SnapshotBytes    int
	Period           time.Duration
	Runtime          *gateway.TCPRuntime
	// 记录服务端阶段；所有时间来自同一进程，禁止跨机直接相减。
	Record func(event string, player int, sequence uint64, at time.Time)
}

type observed struct {
	RecoveryResumed  bool // 强制快照安装/追帧后，首次重新解码到正常实时通道的帧。
	Frame            uint64
	InputSequences   []uint64 // 本连接已观察到的自身输入；可以为空。
	SnapshotComplete bool
	SnapshotBytes    int
}

type observer interface {
	Observe(*wire.Packet) (observed, error)
}
