// Package relay 是 relay 转发服（契约见 docs/networking/relay.md）。
//
// relay 只转发、不做逻辑：玩法跑在房主的客户端上，relay 只读 client/wire 的帧头（通道、槽位），不解析载荷。
//
//   - 连接：任意 net.Listener（TCP，或 WebSocket 接入层包出来的 net.Listener）。第一帧是 lobby 签的令牌；
//     房主的连接到达时房间才建成，成员只能进已建成的房间。
//   - 游戏通道：成员的帧加上成员槽位只转给房主；房主的帧按目标转给某个成员或全体成员。
//   - 房间通道：聊天、表情、语音，按目标直达（全体或某个槽位），房主也是收件人；另有单独限额，可被房主禁言。
//   - 控制帧：relay 告诉房主成员上下线；房主让 relay 踢人、禁言。lobby 的 leave 命令经 Server.Leave 移出账号。
//   - 报告：房间建成、成员进出、关闭时立即一条，另外每个房间定时一条心跳（Reporter，契约同 service/lobby.RoomEvent）。
//   - 验权：令牌本地验签通过后，每条连接都经 Admission 问 lobby 能不能进房；拒绝、出错、超时都拒绝连接。
//   - 换 host（见 room.go）：主动转交、房主离开立即换；房主断线等宽限期，期满按候选顺序选新房主，新房主回
//     host_ready 才生效；房主推来的最新快照只存不解，换 host 时交给新房主。选不出人才关房。
//
// 并发：每条连接一个读 goroutine（验权、限额、按通道分发）和一个写 goroutine（有界发送队列，满了断开这一条，不阻塞别人）；
// 房间状态由 room.mu 保护，锁的顺序是 Server.mu → room.mu → conn.mu，持有 conn.mu 时不取别的锁。房间的两个计时器
// （宽限期、host_ready 期限）的回调也只在 room.mu 内改状态。向 lobby 验权在不持任何锁时进行。
// 向 lobby 的报告（Reporter）都在释放锁之后发出。
package relay

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"math"
	"net"
	"regexp"
	"sync"
	"time"

	"github.com/tjbdwanghaibo/roost-core/client/wire"
	"github.com/tjbdwanghaibo/roost-core/service/relay/delivery"
	"github.com/tjbdwanghaibo/roost-core/service/relay/token"
)

// 缺省值（docs/networking/relay.md §4 有取值理由）。
const (
	DefaultMaxPayloadBytes     = 64 << 10
	DefaultFramesPerSecond     = 200
	DefaultRoomFramesPerSecond = 30
	DefaultRoomBytesPerSecond  = 64 << 10
	DefaultSendQueueFrames     = 1024
	DefaultSendQueueBytes      = 4 << 20
	DefaultIdleTimeout         = 30 * time.Second
	DefaultAuthTimeout         = 5 * time.Second
	DefaultWriteTimeout        = 10 * time.Second
	DefaultEmptyRoomTimeout    = 10 * time.Minute
	DefaultClosedRoomRetention = 2 * time.Minute
	DefaultHeartbeatInterval   = 5 * time.Second

	// 换 host。
	DefaultHostIdleTimeout     = 2 * time.Second
	DefaultHostGrace           = 5 * time.Second
	DefaultHostReadyTimeout    = 10 * time.Second
	DefaultSnapshotMinInterval = time.Second
	DefaultSnapshotMaxBytes    = 256 << 10

	// 向 lobby 验权。
	DefaultAdmitTimeout = 2 * time.Second
)

// Config 是一个 relay 实例的设置。零值字段取上面的缺省值（WithDefaults）；Instance 必填。
type Config struct {
	// Instance 是本实例名：令牌里的 relay 实例必须等于它，etcd 广播与 NATS 报告也带它。
	Instance string
	// ShortHeader 允许普通房在 Welcome 后逐连接协商定向短头；默认关闭，DL1 不使用。
	ShortHeader bool
	// DL1 is opt-in. Policies are immutable for a running server: policy → business message → (1 << DL1 kind).
	DeliveryPolicies map[string]map[uint32]uint32
	// FramePolicies 仅用于带 FC1 协商及签名摘要的房间。普通票不启动时钟。
	FramePolicies map[string]wire.FrameClockPolicy
	// DeliveryRoomBytesPerSecond 是每个 DL1 房间新发玩法的扇出 RS 字节上限；突发量为一秒。
	// 严格事件包含离线席义务；恢复既有债务不再扣费。不改变 rt1 或房间社交通道限额。
	DeliveryRoomBytesPerSecond int
	// Store must fence by both generation and process boot ID. Session rooms never use it.
	DeliveryStore  delivery.Store
	DeliveryBootID string
	// TokenKey 是与 lobby 共用的令牌密钥（relay.token_key_env，token.KeyFromEnv 读），至少 token.MinKeyBytes 字节。
	TokenKey []byte
	// MaxPayloadBytes 是单帧载荷上限；超过的帧（包括令牌首帧之后的任何帧）断开连接。
	MaxPayloadBytes int
	// FramesPerSecond 是每条连接每秒的帧数上限（所有通道合计，含心跳），突发量同为一秒的额度；超过断开连接。
	FramesPerSecond int
	// RoomFramesPerSecond / RoomBytesPerSecond 是房间通道另外的每秒帧数与字节数上限；超过的房间帧丢弃，连接保留，
	// 语音挤不掉游戏通道。
	RoomFramesPerSecond int
	RoomBytesPerSecond  int
	// SendQueueFrames / SendQueueBytes 是每条连接发送队列（排队 + 正在写）的上限；超过时断开这条连接。
	SendQueueFrames int
	SendQueueBytes  int
	// IdleTimeout：连接上这么久没收到任何帧（含心跳）就断开。客户端按它的三分之一左右发 RelayOpPing。
	IdleTimeout time.Duration
	// AuthTimeout：接入后这么久内没送来令牌首帧就断开。
	AuthTimeout time.Duration
	// WriteTimeout：一次写 socket 的期限；写不出去断开这条连接。
	WriteTimeout time.Duration
	// EmptyRoomTimeout：房间里只剩房主这么久就关房（成员都走了、房主还在的房间不会永远留着）。
	EmptyRoomTimeout time.Duration
	// ClosedRoomRetention：关过的房间号记住这么久，期间同一房间号的 host 令牌不能再建房。要不短于 lobby 签的令牌有效期。
	ClosedRoomRetention time.Duration
	// HeartbeatInterval：每个房间经 Reporter 发心跳的间隔，也是检查空房超时的间隔。
	HeartbeatInterval time.Duration

	// HostIdleTimeout：房主连接上这么久没收到任何帧就当房主断线（relay 心跳超时），进入宽限期。
	// 房主的 SDK 要按它的三分之一左右发 Ping（房主一直在广播时不用另发）。成员仍按 IdleTimeout。
	HostIdleTimeout time.Duration
	// HostGrace：房主断线后等它用同一账号重连回来的时间；期满按候选顺序换 host。
	HostGrace time.Duration
	// HostReadyTimeout：新房主候选收到 you_are_host 后回 host_ready 的期限；超时或断开换下一个人。
	HostReadyTimeout time.Duration
	// SnapshotMinInterval：同一个房主两份快照之间的最小间隔，太密的拒收并告诉房主。
	SnapshotMinInterval time.Duration
	// SnapshotMaxBytes：单份快照（压缩后的字节）与主动转交的交接数据的上限，超限拒收并告诉房主。
	// relay 每个房间只存最新一份，快照内存上限约为“房间数 × SnapshotMaxBytes”。
	SnapshotMaxBytes int

	// AdmitTimeout：一次验权的期限；超时按 lobby 不可用拒绝这条连接（失败即关闭）。
	AdmitTimeout time.Duration
}

// WithDefaults 把零值字段换成缺省值。
func (c Config) WithDefaults() Config {
	setInt := func(v *int, d int) {
		if *v == 0 {
			*v = d
		}
	}
	setDur := func(v *time.Duration, d time.Duration) {
		if *v == 0 {
			*v = d
		}
	}
	setInt(&c.MaxPayloadBytes, DefaultMaxPayloadBytes)
	setInt(&c.FramesPerSecond, DefaultFramesPerSecond)
	setInt(&c.RoomFramesPerSecond, DefaultRoomFramesPerSecond)
	setInt(&c.RoomBytesPerSecond, DefaultRoomBytesPerSecond)
	setInt(&c.DeliveryRoomBytesPerSecond, DefaultDeliveryRoomBytesPerSecond)
	setInt(&c.SendQueueFrames, DefaultSendQueueFrames)
	setInt(&c.SendQueueBytes, DefaultSendQueueBytes)
	setDur(&c.IdleTimeout, DefaultIdleTimeout)
	setDur(&c.AuthTimeout, DefaultAuthTimeout)
	setDur(&c.WriteTimeout, DefaultWriteTimeout)
	setDur(&c.EmptyRoomTimeout, DefaultEmptyRoomTimeout)
	setDur(&c.ClosedRoomRetention, DefaultClosedRoomRetention)
	setDur(&c.HeartbeatInterval, DefaultHeartbeatInterval)
	setDur(&c.HostIdleTimeout, DefaultHostIdleTimeout)
	setDur(&c.HostGrace, DefaultHostGrace)
	setDur(&c.HostReadyTimeout, DefaultHostReadyTimeout)
	setDur(&c.SnapshotMinInterval, DefaultSnapshotMinInterval)
	setInt(&c.SnapshotMaxBytes, DefaultSnapshotMaxBytes)
	setDur(&c.AdmitTimeout, DefaultAdmitTimeout)
	return c
}

// Validate 检查取过缺省值之后的设置。
func (c Config) Validate() error {
	switch {
	case !instancePattern.MatchString(c.Instance):
		return fmt.Errorf("relay: instance name %q must be 1-64 letters, digits, _ or - (it is the last segment of a NATS subject and an etcd key)", c.Instance)
	case len(c.TokenKey) < token.MinKeyBytes:
		return fmt.Errorf("relay: token key must be at least %d bytes", token.MinKeyBytes)
	case c.MaxPayloadBytes <= 0 || c.FramesPerSecond <= 0 || c.RoomFramesPerSecond <= 0 || c.RoomBytesPerSecond <= 0 ||
		c.SendQueueFrames <= 0 || c.SendQueueBytes <= 0:
		return errors.New("relay: limits must be positive")
	case c.DeliveryRoomBytesPerSecond <= 0:
		return errors.New("relay: delivery_room_bytes_per_second must be positive")
	case c.RoomBytesPerSecond < c.MaxPayloadBytes:
		// 否则一帧满载的房间帧永远发不出去。
		return fmt.Errorf("relay: room_bytes_per_second %d is below max_payload_bytes %d", c.RoomBytesPerSecond, c.MaxPayloadBytes)
	case c.SendQueueBytes < 2*(c.MaxPayloadBytes+wire.HeaderSize):
		return fmt.Errorf("relay: send_queue_bytes %d must hold at least two full frames (%d)", c.SendQueueBytes, 2*(c.MaxPayloadBytes+wire.HeaderSize))
	case c.IdleTimeout <= 0 || c.AuthTimeout <= 0 || c.WriteTimeout <= 0 || c.EmptyRoomTimeout <= 0 ||
		c.ClosedRoomRetention <= 0 || c.HeartbeatInterval <= 0 || c.HostIdleTimeout <= 0 || c.HostGrace <= 0 ||
		c.HostReadyTimeout <= 0 || c.SnapshotMinInterval <= 0 || c.AdmitTimeout <= 0:
		return errors.New("relay: timeouts must be positive")
	case c.SnapshotMaxBytes <= 0 || c.SnapshotMaxBytes > maxSnapshotBytes:
		return fmt.Errorf("relay: snapshot_max_bytes %d must be in 1..%d", c.SnapshotMaxBytes, maxSnapshotBytes)
	case c.SendQueueBytes < c.SnapshotMaxBytes+c.MaxPayloadBytes+2*wire.HeaderSize+youAreHostOverhead:
		// 新房主的发送队列要放得下一份带快照的 you_are_host 和一个满帧，否则候选会被当成慢连接断开。
		return fmt.Errorf("relay: send_queue_bytes %d must hold a you_are_host with a full snapshot plus a full frame (%d)",
			c.SendQueueBytes, c.SnapshotMaxBytes+c.MaxPayloadBytes+2*wire.HeaderSize+youAreHostOverhead)
	}
	if err := validateFramePolicies(c); err != nil {
		return err
	}
	return c.validateDeliveryQueue()
}

// restorePage 是候选恢复时一页权威尾部的大小：发送队列的八分之一（帧数和字节）。严格类至少保留四分之一的
// 队列，所以一页加上候选自己席位流的追赶页也放得下；同一时刻队列里最多驻留一页恢复帧。
func (c Config) restorePage() (events, bytes int) {
	return max(c.SendQueueFrames/8, 1), max(c.SendQueueBytes/8, 1)
}

// validateDeliveryQueue：开了 DL1 的实例，发送队列按类别保留额度（deliveryFits：控制帧与完整值各八分之一，
// 严格类四分之一），一类消息能用到的不是整条队列。这里核对两种必须放得下的最大项，放不下的话它们一入队，
// 连接就被当成慢连接断开：
//   - 候选恢复：一份最大的检查点，加一页权威尾部（一页至少一条满帧事件），同在严格类；
//   - 一份最大的 Latest 完整值，在完整值类。
func (c Config) validateDeliveryQueue() error {
	if len(c.DeliveryPolicies) == 0 {
		return nil
	}
	baseline := min(wire.DeliveryMaxAssembly, c.SnapshotMaxBytes+8192) // 与 forwardable、encodeDeliveryFrames 的上限一致
	frames, size := 1, int64(baseline)+wire.HeaderSize
	if baseline > c.MaxPayloadBytes {
		span := c.MaxPayloadBytes - wire.DeliveryChunkHeaderSize
		if span <= 0 {
			return fmt.Errorf("relay: max_payload_bytes %d cannot carry a DL1 baseline chunk (header %d)", c.MaxPayloadBytes, wire.DeliveryChunkHeaderSize)
		}
		frames, size = (baseline+span-1)/span, deliveryRSBytes(int64(baseline), c.MaxPayloadBytes)
	}
	holds := func(class deliveryClass, moreFrames, moreBytes int) bool {
		var f, b [deliveryClasses]int
		f[class] = frames + moreFrames
		b[class] = int(min(size+int64(moreBytes), math.MaxInt))
		return deliveryFits(c.SendQueueFrames, f) && deliveryFits(c.SendQueueBytes, b)
	}
	pageFrames, pageBytes := c.restorePage()
	pageBytes = max(pageBytes, c.MaxPayloadBytes+wire.HeaderSize)
	if !holds(deliveryStrict, pageFrames, pageBytes) {
		return fmt.Errorf("relay: with DL1 enabled, three quarters of the send queue (%d frames, %d bytes) must hold a full checkpoint (%d frames, %d bytes) plus one restore page (%d frames, %d bytes)",
			c.SendQueueFrames, c.SendQueueBytes, frames, size, pageFrames, pageBytes)
	}
	if !holds(deliveryState, 0, 0) {
		return fmt.Errorf("relay: with DL1 enabled, five eighths of the send queue (%d frames, %d bytes) must hold a full Latest baseline (%d frames, %d bytes)",
			c.SendQueueFrames, c.SendQueueBytes, frames, size)
	}
	return nil
}

// maxSnapshotBytes 是 snapshot_max_bytes 的上限：快照帧在读入前按帧头里的长度分配内存，这里给它一个硬顶。
const maxSnapshotBytes = 16 << 20

// youAreHostOverhead 是 you_are_host 除状态字节以外的余量（固定头 + 成员列表），只用于发送队列的下限检查。
const youAreHostOverhead = 16 << 10

// MaxFrameBytes 是客户端发来的单帧（含 16 字节帧头）可能的最大字节数：快照与转交帧可以到 2 × SnapshotMaxBytes
// （超过 SnapshotMaxBytes 的拒收并通知，超过两倍按超大帧断开），其余帧到 MaxPayloadBytes。WebSocket 接入的单条
// 消息上限取它。
func (c Config) MaxFrameBytes() int {
	return max(c.MaxPayloadBytes, stateFrameHardLimit(c)) + wire.HeaderSize
}

// instancePattern 是实例名的写法（与 lobby 的 relay 广播约定相同）。
var instancePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// Admission 是 relay 每条连接进房前向 lobby 的验权（契约同 service/lobby 的 RelayVerifyRequest）：
// 令牌本地验签通过后，问 lobby“这个账号此刻能不能进这个房间”。lobby 只核对能不能进房（房间还在、分在本实例、
// 是成员、没被踢；建房时是房间记录里的房主），不核对角色——角色以 relay 的房间状态为准。
//
// 返回包着 ErrAdmissionDenied 的错误表示 lobby 拒绝（RelayReasonLobbyRejected）；其他错误、ctx 到期都按
// lobby 不可用处理（RelayReasonLobbyUnavailable）。两种都拒绝这条连接：失败即关闭。
type Admission interface {
	Admit(ctx context.Context, request AdmitRequest) error
}

// AdmitRequest 是一次验权的内容。Create 为 true 表示 relay 上还没有这个房间、这条连接拿的是 host 令牌，
// 要用它建房：lobby 额外核对账号是房间记录里的房主。
type AdmitRequest struct {
	Room         string
	Account      string
	Relay        string
	Create       bool
	Delivery     string
	Policy       string
	Incarnation  string
	Generation   uint64
	BootID       string
	FramePolicy  string
	FrameDigest  string
	PolicyDigest string // combined rt3 also binds the exact DL1 permission table
}

// AdmissionFunc 把函数当 Admission 用。
type AdmissionFunc func(ctx context.Context, request AdmitRequest) error

func (f AdmissionFunc) Admit(ctx context.Context, request AdmitRequest) error { return f(ctx, request) }

// ErrAdmissionDenied 是 lobby 明确拒绝的验权结果。
var ErrAdmissionDenied = errors.New("relay: the lobby refused this connection")

// ErrStopped 是停机之后再调用 Serve 的结果。
var ErrStopped = errors.New("relay: server stopped")

// Server 是一个 relay 实例：持有本实例上的全部房间与连接。
type Server struct {
	config          Config
	dlMetrics       deliveryMetrics
	frameRules      map[string]*frameRules
	deliveryDigests map[string]string
	report          Reporter
	admission       Admission
	now             func() time.Time

	mu        sync.Mutex
	stopping  bool
	rooms     map[string]*room
	opening   map[string]chan struct{} // serialize durable opens per room, without holding mu across storage I/O
	closed    map[string]time.Time     // 关过的房间号 → 记到什么时候（ClosedRoomRetention）
	listeners map[net.Listener]struct{}
	conns     map[*conn]struct{}
	wg        sync.WaitGroup

	// stopped 在 Shutdown 时取消，打断正在等 lobby 验权的连接。
	stopped context.Context
	stop    context.CancelFunc
}

// NewServer 建一个 relay 实例。report 为 nil 时不报告（只用于测试）；admission 是每条连接进房前向 lobby 的验权，
// 必填（wiring/relay 接 NATS request，单测接替身）。
func NewServer(config Config, report Reporter, admission Admission) (*Server, error) {
	config = config.WithDefaults()
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if admission == nil {
		return nil, errors.New("relay: admission (the lobby check on every connection) is required")
	}
	if report == nil {
		report = ReporterFunc(func(Report) {})
	}
	if config.DeliveryBootID == "" {
		config.DeliveryBootID = rand.Text()
	}
	config.DeliveryPolicies = clonePolicies(config.DeliveryPolicies)
	config.FramePolicies = cloneFramePolicies(config.FramePolicies)
	var digests map[string]string
	if len(config.FramePolicies) > 0 {
		digests = make(map[string]string, len(config.DeliveryPolicies))
		for name, mask := range config.DeliveryPolicies {
			digests[name] = delivery.PolicyDigest(mask)
		}
	}
	stopped, stop := context.WithCancel(context.Background())
	return &Server{config: config, deliveryDigests: digests, frameRules: compileFrameRules(config.FramePolicies), report: report, admission: admission, now: time.Now, stopped: stopped, stop: stop,
		rooms: map[string]*room{}, opening: map[string]chan struct{}{}, closed: map[string]time.Time{}, listeners: map[net.Listener]struct{}{}, conns: map[*conn]struct{}{}}, nil
}

// Config 返回取过缺省值的设置。
func (s *Server) Config() Config {
	c := s.config
	c.DeliveryPolicies = clonePolicies(c.DeliveryPolicies)
	c.FramePolicies = cloneFramePolicies(c.FramePolicies)
	return c
}

// Serve 在 listener 上接受连接，直到 listener 出错或 Shutdown。可以对多个 listener（TCP、WebSocket）各调用一次，
// 同一个房间里的连接可以来自不同的 listener。Shutdown 关闭 listener 后返回 nil。
func (s *Server) Serve(listener net.Listener) error {
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		_ = listener.Close()
		return ErrStopped
	}
	s.listeners[listener] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.listeners, listener)
		s.mu.Unlock()
	}()
	for {
		netConn, err := listener.Accept()
		if err != nil {
			s.mu.Lock()
			stopping := s.stopping
			s.mu.Unlock()
			if stopping {
				return nil
			}
			var temporary interface{ Temporary() bool }
			if errors.As(err, &temporary) && temporary.Temporary() {
				time.Sleep(10 * time.Millisecond)
				continue
			}
			return err
		}
		c := newConn(s, netConn)
		s.mu.Lock()
		if s.stopping {
			s.mu.Unlock()
			_ = netConn.Close()
			continue
		}
		s.conns[c] = struct{}{}
		s.wg.Add(1)
		s.mu.Unlock()
		go s.serveConn(c)
	}
}

// Run 每个 HeartbeatInterval 给每个房间发一次心跳、关掉只剩房主太久的房间、清理过期的关房记录，直到 ctx 结束。
func (s *Server) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.config.HeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			s.tick()
		}
	}
}

func (s *Server) tick() {
	now := s.now()
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return
	}
	rooms := make([]*room, 0, len(s.rooms))
	for _, r := range s.rooms {
		if d := r.delivery; d != nil && d.mode == "recoverable" {
			// A fenced heartbeat can wait on a slow room transaction or JetStream. Never
			// block the common ticker (and unrelated room leases), or queue ticks for that room.
			if !d.beating {
				d.beating = true
				s.wg.Add(1) // under mu, before Shutdown can start Wait
				go func() {
					defer s.wg.Done()
					r.heartbeat(now)
					s.mu.Lock()
					d.beating = false
					s.mu.Unlock()
				}()
			}
			continue
		}
		rooms = append(rooms, r)
	}
	for id, until := range s.closed {
		if !now.Before(until) {
			delete(s.closed, id)
		}
	}
	s.mu.Unlock()
	for _, r := range rooms {
		r.heartbeat(now)
	}
}

// Stats 是本实例的规模（etcd 广播用）。
type Stats struct {
	Rooms       int // 已建成的房间
	Connections int // 已接受的连接，含还在等令牌的
}

func (s *Server) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Stats{Rooms: len(s.rooms), Connections: len(s.conns)}
}

// Shutdown 停止接入、关闭全部房间（每条连接收到 RelayReasonShutdown 后断开），等连接收尾到 ctx 结束；
// 到期仍没收尾的连接直接关 socket。
func (s *Server) Shutdown(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	s.stop()
	for listener := range s.listeners {
		_ = listener.Close()
	}
	rooms := make([]*room, 0, len(s.rooms))
	for _, r := range s.rooms {
		rooms = append(rooms, r)
	}
	conns := make([]*conn, 0, len(s.conns))
	for c := range s.conns {
		conns = append(conns, c)
	}
	s.mu.Unlock()
	for _, r := range rooms {
		r.close(wire.RelayReasonShutdown)
	}
	for _, c := range conns { // 还在等令牌的连接
		c.finish(wire.RelayReasonShutdown, true)
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		for _, c := range conns {
			_ = c.netConn.Close()
		}
		<-done
		return ctx.Err()
	}
}

// serveConn 是一条连接的读 goroutine：令牌 → 进房 → 读循环 → 离房 → 等写 goroutine 收尾。
func (s *Server) serveConn(c *conn) {
	go c.writeLoop()
	defer func() {
		if c.idleTimer != nil {
			c.idleTimer.Stop()
		}
		<-c.writerDone
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
		s.wg.Done()
	}()
	claims, reason := c.readToken()
	if reason != wire.RelayReasonNone {
		c.finish(reason, reason != wire.RelayReasonDisconnected)
		return
	}
	var fence admissionFence
	if reason = s.checkWithLobby(claims, &fence); reason != wire.RelayReasonNone {
		c.finish(reason, true)
		return
	}
	r, reason := s.admit(claims, c, fence)
	if reason != wire.RelayReasonNone {
		c.finish(reason, true)
		return
	}
	reason = c.readLoop(r)
	c.finish(reason, reason != wire.RelayReasonDisconnected)
	r.leave(c)
}

// 在向目录验权之前读，入席事务内比对。命令确认之后，不能让更早获得 OK 的连接重新创造已撤销的席位。
// 不在房锁内做 RPC；并发撤权时宁可让这一条连接重试，不阻塞玩法操作。
type admissionFence struct {
	room     *room
	leaveSeq uint64
}

// checkWithLobby 先按本地状态挡掉显然进不来的连接（房间不在而令牌不是 host、关过的房间号、本地记着被踢），
// 再向 lobby 验权。lobby 拒绝、出错、超时都拒绝这条连接。本地的被踢记录只挡“踢出”报到 lobby 之前的
// 那一小段时间；lobby 的被踢名单才是权威。
func (s *Server) checkWithLobby(claims token.Claims, fence *admissionFence) wire.RelayReason {
	now := s.now()
	s.mu.Lock()
	if s.stopping {
		s.mu.Unlock()
		return wire.RelayReasonShutdown
	}
	r := s.rooms[claims.Room]
	until, closed := s.closed[claims.Room]
	s.mu.Unlock()
	restore := claims.Delivery == "recoverable" && claims.Generation > 1
	create := r == nil && !restore
	switch {
	case !s.supportsFrame(claims) || !s.supportsDelivery(claims) || (r != nil && (!r.matchesFrame(claims) || !r.matchesDelivery(claims))):
		return wire.RelayReasonLobbyRejected
	case r == nil && ((closed && now.Before(until)) || (!restore && claims.Role != token.RoleHost)):
		return wire.RelayReasonRoomNotFound
	case r != nil && r.isKicked(claims.Account):
		return wire.RelayReasonKicked
	}
	if r != nil && claims.Delivery != "" {
		r.mu.Lock()
		*fence = admissionFence{room: r, leaveSeq: r.leaveSeq}
		r.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(s.stopped, s.config.AdmitTimeout)
	defer cancel()
	req := AdmitRequest{Room: claims.Room, Account: claims.Account, Relay: s.config.Instance, Create: create, FramePolicy: claims.FramePolicy, FrameDigest: claims.FrameDigest, PolicyDigest: claims.PolicyDigest}
	if _, _, managed := token.ManagedRoom(claims.Room); managed || claims.FramePolicy != "" {
		req.BootID = s.config.DeliveryBootID
	}
	if claims.Delivery != "" {
		req.Delivery, req.Policy, req.Incarnation, req.Generation, req.BootID = claims.Delivery, claims.Policy, claims.Incarnation, claims.Generation, s.config.DeliveryBootID
	}
	err := s.admission.Admit(ctx, req)
	switch {
	case err == nil:
		return wire.RelayReasonNone
	case errors.Is(err, ErrAdmissionDenied):
		return wire.RelayReasonLobbyRejected
	case s.stopped.Err() != nil:
		return wire.RelayReasonShutdown
	}
	return wire.RelayReasonLobbyUnavailable
}

// admit 把通过验签的连接放进房间：房间不存在时，只有 host 令牌能建房（关过的房间号在 ClosedRoomRetention 内不能重建）；
// 房间已存在时由 room.join 按房间状态定角色，不看令牌里的角色。
func (s *Server) admit(claims token.Claims, c *conn, fence admissionFence) (*room, wire.RelayReason) {
	if claims.Delivery != "" {
		return s.admitDelivery(claims, c, fence)
	}
	s.mu.Lock()
	now := s.now()
	if s.stopping {
		s.mu.Unlock()
		return nil, wire.RelayReasonShutdown
	}
	// End 和 admission 使用同一把锁。即使验权 OK 之后在队列里等到了计划过期，也不能建房。
	_, managedUntil, managed := token.ManagedRoom(claims.Room)
	if managed && now.Unix() >= managedUntil {
		s.mu.Unlock()
		return nil, wire.RelayReasonRoomNotFound
	}
	r := s.rooms[claims.Room]
	if r == nil {
		if until, closed := s.closed[claims.Room]; (closed && now.Before(until)) || s.opening[claims.Room] != nil || claims.Role != token.RoleHost {
			s.mu.Unlock()
			return nil, wire.RelayReasonRoomNotFound
		}
		r = newRoom(s, claims, c, now, managedUntil)
		s.rooms[claims.Room] = r
		s.mu.Unlock()
		s.report.Report(r.opened)
		return r, wire.RelayReasonNone
	}
	s.mu.Unlock()
	return r, r.join(claims, c, now, fence)
}

// Leave 是 lobby 发来的 leave 命令（service/lobby.CommandLeave）：把 account 移出 room，等同于它自己断开；
// 是房主时按房主离开处理。房间或账号不在时什么也不做（命令可能迟到）。
func (s *Server) Leave(room, account string) { s.LeaveBound(room, account, "", 0, "") }

// LeaveBound 保留旧签名。没有操作号的命令不能删除 DL1 席位：仅写者身份不能区分同号重进。
func (s *Server) LeaveBound(room, account, incarnation string, generation uint64, bootID string) {
	s.LeaveBoundSeq(room, account, incarnation, generation, bootID, 0)
}

// LeaveBoundSeq 在正确写者的房间事务里应用指定的目录离席操作；0 仅供 rt1 的未绑定命令。
func (s *Server) LeaveBoundSeq(room, account, incarnation string, generation uint64, bootID string, leaveSeq uint64) {
	if account == "" {
		return
	}
	s.mu.Lock()
	r := s.rooms[room]
	s.mu.Unlock()
	if r == nil {
		return
	}
	d := r.delivery
	if d == nil {
		wantBoot := ""
		if r.clock != nil {
			wantBoot = s.config.DeliveryBootID
		}
		if incarnation != "" || generation != 0 || bootID != wantBoot || leaveSeq != 0 {
			return
		}
	} else if incarnation != d.incarnation || generation != d.generation || bootID != s.config.DeliveryBootID || leaveSeq == 0 {
		return
	}
	r.remove(account, leaveSeq)
}

// EndManaged 的成功回执表示转发已停止、旧验权不能再建房。即使本地从未见过该房间，
// 也必须设置 fence：Host 的验权可能已经获准，但还没进入 admit 的临界区。
func (s *Server) EndManaged(id, boot string) bool {
	_, until, ok := token.ManagedRoom(id)
	if !ok || boot != s.config.DeliveryBootID {
		return false
	}
	s.mu.Lock()
	r := s.rooms[id]
	if deadline := time.Unix(until, 0); s.now().Before(deadline) {
		s.closed[id] = deadline
	}
	s.mu.Unlock()
	if r != nil {
		r.close(wire.RelayReasonRoomClosed)
	}
	return true
}

// forgetRoom 在房间关闭后把它从表里摘掉，并记下房间号，挡住还没过期的 host 令牌重建同一个房间。
func (s *Server) forgetRoom(r *room) {
	s.mu.Lock()
	if s.rooms[r.id] == r {
		delete(s.rooms, r.id)
	}
	deadline := s.now().Add(s.config.ClosedRoomRetention)
	if r.managedUntil != 0 && deadline.Unix() < r.managedUntil {
		deadline = time.Unix(r.managedUntil, 0)
	}
	s.closed[r.id] = deadline
	s.mu.Unlock()
}
