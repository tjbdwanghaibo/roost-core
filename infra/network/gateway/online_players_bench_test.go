package gateway

import (
	"strconv"
	"testing"
	"time"
)

// 缺省容量上界，玩家各占一条连接。只量采样，不量建表、网络或上报 RPC。
func BenchmarkOnlinePlayerCount(b *testing.B) {
	b.Run("embedded", func(b *testing.B) {
		s := &TCPServer{started: true, sessions: make(map[string]*tcpSession), playerSessions: make(map[int64]map[string]*tcpSession)}
		rt := NewTCPRuntime(nil, time.Second)
		rt.server.Store(s)
		n := DefaultTCPConfig().MaxConnections
		for i := range n {
			id, p := strconv.Itoa(i), int64(i+1)
			v := &tcpSession{principal: Principal{ServerID: 2, PlayerID: p, SessionID: id}}
			v.activated.Store(true)
			s.sessions[id] = v
			s.playerSessions[p] = map[string]*tcpSession{id: v}
		}
		b.ReportAllocs()
		for b.Loop() {
			if got, known := rt.OnlinePlayerCount(2); !known || got != n {
				b.Fatal(got, known)
			}
		}
	})
	b.Run("ingress", func(b *testing.B) {
		cfg := DefaultConfig()
		g := &GameIngress{started: true, identity: ProcessIdentity{ServerID: 2}, deps: GameDependencies{Ready: func() bool { return true }}, resources: make(map[uint64]*ingressBinding)}
		g.bindings = newBindingTable(cfg, g.identity)
		g.healthy.Store(true)
		until := time.Now().Add(time.Hour)
		for i := range cfg.MaxBindings {
			id, rid := strconv.Itoa(i), uint64(i+1)
			r := &bindingRecord{receiverID: rid, state: bindingActive, leaseUntil: until}
			g.bindings.bySession[id] = r
			g.resources[rid] = &ingressBinding{record: r, activated: true, principal: Principal{ServerID: 2, PlayerID: int64(rid), SessionID: id}}
		}
		b.ReportAllocs()
		for b.Loop() {
			if got, known := g.OnlinePlayerCount(2); !known || got != cfg.MaxBindings {
				b.Fatal(got, known)
			}
		}
	})
}
