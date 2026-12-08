package gateway

import "time"

// OnlinePlayerCount 返回本地这个承载 sid 下至少有一条已激活连接的正 PlayerID 数。
// 没有运行中的接入源时 ok 为 false，不是测得 0 人。此能力不扩充 PlayerRuntime：
// 只实现了连接数的旧适配仍可提供推送，但不能给在线人数作证。
func (runtime *TCPRuntime) OnlinePlayerCount(serverID int32) (count int, ok bool) {
	if runtime == nil || serverID <= 0 {
		return 0, false
	}
	server := runtime.server.Load()
	if server == nil {
		return 0, false
	}
	server.mu.RLock()
	defer server.mu.RUnlock()
	if server.stopping || !server.started {
		return 0, false
	}
	// 复用 TCP / WS 共用的玩家索引，不存第二份在线表。SessionID 可重用：
	// 只认当前连接，不等被替换的旧连接发关闭事件。
	for player, sessions := range server.playerSessions {
		if player <= 0 {
			continue
		}
		for id, session := range sessions {
			if session.principal.ServerID == serverID && server.sessions[id] == session && session.activated.Load() && !session.closed.Load() {
				count++
				break
			}
		}
	}
	return count, true
}

// OnlinePlayerCount 只在 Game 端采样，不与 Gate 的物理连接数相加。
func (game *GameIngress) OnlinePlayerCount(serverID int32) (int, bool) {
	if game == nil || serverID <= 0 || serverID != game.identity.ServerID || !game.ready() {
		return 0, false
	}
	game.mu.Lock()
	defer game.mu.Unlock()
	if !game.started || game.closing {
		return 0, false
	}
	// 与 receiveForward 相同的锁序。只看当前绑定（不扫 tombstone）；激活中的记录
	// 可以推送，但可能被回调拒绝。已过租期的绑定不等下一次 sweep 就不计。
	table := game.bindings
	table.mu.Lock()
	defer table.mu.Unlock()
	now := time.Now()
	players := make(map[int64]struct{}, len(table.bySession))
	for _, record := range table.bySession {
		if record.state != bindingActive || !now.Before(record.leaseUntil) {
			continue
		}
		r := game.resources[record.receiverID]
		if r != nil && r.activated && !r.closed && r.principal.ServerID == serverID && r.principal.PlayerID > 0 {
			players[r.principal.PlayerID] = struct{}{}
		}
	}
	return len(players), true
}
