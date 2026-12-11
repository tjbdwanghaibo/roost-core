package fpsroom

import "github.com/tjbdwanghaibo/roost-core/gameplay/fpsarena"

// WorldInputCounts 是按 SubmitClassified 的实际分支累计的玩家输入快照。
// 只在 drain 才记数：不含协议错误、成功入队后未取的输入，也不含 NPC 调用。
// Accepted 是提交了新序号而非动作已执行；Duplicate 是返回 nil 的幂等空操作。
// 没有连接、席号、房号等标签。可按 fpsarena.InputOutcome 索引并取固定 String 标签。
type WorldInputCounts [fpsarena.InputOutcomeCount]uint64

// Drained = c[InputAccepted] + c[InputDuplicate] + Rejected().
func (c WorldInputCounts) Drained() uint64 {
	return c[fpsarena.InputAccepted] + c[fpsarena.InputDuplicate] + c.Rejected()
}

// Rejected 仅求和实际返回错误的分支，与旧版 Server.RejectedInputs 口径相同。
func (c WorldInputCounts) Rejected() uint64 {
	var n uint64
	for _, v := range c[fpsarena.InputDuplicate+1:] {
		n += v
	}
	return n
}

// WorldInputCounts 返回截至最近一次 drain 的一致副本；不需要开启 Telemetry。
func (s *Server) WorldInputCounts() WorldInputCounts {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.worldInputs
}

func (n *NativeWorld) WorldInputCounts() WorldInputCounts { return n.server.WorldInputCounts() }
