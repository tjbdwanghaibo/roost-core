package mmofight

import (
	"bufio"
	"crypto/rand"
	"encoding/json"
	"net"
	"sync"
	"time"
)

// 入站协议没有阵营、施法者、站位、目标或接收者字段。一次性测试房间签发每席一个随机恢复凭证。
type request struct {
	Op    string `json:"op"`
	Key   string `json:"key,omitempty"`
	Seq   int    `json:"seq,omitempty"`
	Nonce string `json:"nonce,omitempty"`
}
type message struct {
	Kind   string   `json:"kind"`
	Nonce  string   `json:"nonce,omitempty"`
	Status string   `json:"status,omitempty"`
	Units  []unitHP `json:"units,omitempty"`
}

type room struct {
	mu       sync.Mutex // 固定房间串行执行；同步扇出、限时写，不用于评估慢客户端隔离。
	f        *fight
	listener net.Listener
	peers    map[int]net.Conn
	keys     map[string]int
	last     map[int]int                 // 属于权威席位，不属于 TCP 连接。
	onCast   func(string, int, []unitHP) // 在权限裁剪之前记录权威结果；不经玩家连接下发。
	wg       sync.WaitGroup
}

func startRoom(onCast func(string, int, []unitHP)) (*room, map[int]string, error) {
	f, err := newFight()
	if err != nil {
		return nil, nil, err
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, nil, err
	}
	r := &room{f: f, listener: ln, peers: map[int]net.Conn{}, keys: map[string]int{}, last: map[int]int{}, onCast: onCast}
	keys := map[int]string{}
	for _, s := range seats {
		key := rand.Text()
		r.keys[key] = s.id
		keys[s.id] = key
	}
	r.wg.Go(func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			r.wg.Go(func() { r.serve(c) })
		}
	})
	return r, keys, nil
}
func (r *room) close() {
	r.listener.Close()
	r.mu.Lock()
	for _, c := range r.peers {
		c.Close()
	}
	r.mu.Unlock()
	r.wg.Wait()
}

func send(c net.Conn, m message) bool {
	if c.SetWriteDeadline(time.Now().Add(3*time.Second)) != nil {
		return false
	}
	return json.NewEncoder(c).Encode(m) == nil
}
func (r *room) serve(c net.Conn) {
	defer c.Close()
	reader := bufio.NewReaderSize(c, 4096)
	var viewer int
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.peers[viewer] == c {
			delete(r.peers, viewer)
		}
	}()
	for {
		if c.SetReadDeadline(time.Now().Add(10*time.Second)) != nil {
			return
		}
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return
		}
		var in request
		if json.Unmarshal(line, &in) != nil {
			return
		}
		r.mu.Lock()
		keep := r.handle(c, &viewer, in)
		r.mu.Unlock()
		if !keep {
			return
		}
	}
}
func (r *room) handle(c net.Conn, seatID *int, in request) bool {
	if *seatID == 0 {
		id, ok := r.keys[in.Key]
		if in.Op != "join" || !ok {
			return false
		}
		if old := r.peers[id]; old != nil {
			old.Close()
		}
		*seatID = id
		r.peers[id] = c
		return send(c, message{Kind: "full", Units: r.f.project(id, r.f.health())})
	}
	id := *seatID
	if r.peers[id] != c {
		return false
	}
	switch in.Op {
	case "fence": // 同连接有序边界，用来证明此席没有收到某条记录；不是稳态流量。
		return send(c, message{Kind: "fence"})
	case "wave":
		status := "ok"
		switch {
		case id == observerSeat:
			status = "not_player"
		case in.Seq <= r.last[id]:
			status = "repeat"
		case in.Seq != r.last[id]+1 || in.Nonce == "":
			status = "bad_input"
		default:
			hits, err := r.f.cast(id)
			if err != nil {
				send(c, message{Kind: "error", Status: err.Error()})
				return false
			}
			r.last[id] = in.Seq
			if r.onCast != nil {
				r.onCast(in.Nonce, id, hits)
			}
			for _, s := range seats {
				peer := r.peers[s.id]
				if peer == nil {
					continue
				}
				units := r.f.project(s.id, hits)
				if len(units) == 0 {
					continue
				}
				if !send(peer, message{Kind: "delta", Nonce: in.Nonce, Units: units}) {
					peer.Close()
					delete(r.peers, s.id)
				}
			}
		}
		return send(c, message{Kind: "ack", Status: status, Nonce: in.Nonce})
	default:
		return false
	}
}
