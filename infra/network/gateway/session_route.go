package gateway

import (
	"context"
	"errors"
	"time"
	"unicode/utf8"

	"github.com/tjbdwanghaibo/roost-core/client/wire/sessroute"
)

// RoutePeer 是受信传输确认的来源角色与进程代次；不能用报文自述的 Owner 代替。
type RoutePeer struct {
	Role    string
	Process ProcessIdentity
}

// RouteGrant 从不交给外部连接。GrantID 不复用；续期只可修改绝对到期时间。
type RouteGrant struct {
	Binding                                     Binding
	Group, Profile, GrantID, AdmissionID, RunID string
	InstallVersion                              uint64 // 首次安装版本；续期不改，用于 owner 的无表热路径。
	Owner                                       RoutePeer
	WorldEpoch, Seat                            uint64
	FrameMessageID                              uint32
	ExpiresUnixMilli                            int64
}

// RouteFrame 的 Seq 是此授权的内部下行序号，第一帧为 1，与 Game.OutSeq 和外链 Seq 无关。
type RouteFrame struct {
	Grant     RouteGrant
	MessageID uint32
	Seq       uint64
	Baseline  bool
	Body      []byte
}

// RouteOptions 在 NewGate 冻结。Authorize 是冷路径的受信实例/摘要登记核对；Forward 只提交给 grant.Owner，
// 返回前须复制继续使用的 body。异步处理必须携带整份 grant，不可稍后按 tag 找玩家或席位。
type RouteOptions struct {
	Catalog      *sessroute.Catalog
	Directory    *sessroute.Directory // 多组部署时替代单组 Catalog，两者只设一个。
	MaxTag       uint16
	ReadyTimeout time.Duration
	Authorize    func(context.Context, ProcessIdentity, RouteGrant) error
	Forward      func(context.Context, RouteGrant, uint32, []byte) error
}

var ErrRouteFencePending = errors.New("gateway: ordered route fence pending; retry same installation")
var ErrRouteUnsupported = errors.New("gateway: unsupported session route")

type routeCatalog struct {
	*sessroute.Directory
	ids     sessroute.ControlIDs
	options RouteOptions
	// 仅已声明为连续状态推送的组设置 silence，由 Gate.mu 保护；同一组不能改档。
	stateSilence map[string]time.Duration
}

func freezeRoutes(o *RouteOptions, c Config) (*routeCatalog, error) {
	if o == nil {
		return nil, nil
	}
	if (o.Catalog == nil) == (o.Directory == nil) || o.Authorize == nil || o.Forward == nil || o.MaxTag > sessroute.MaxTag || o.ReadyTimeout < 0 {
		return nil, ErrRouteUnsupported
	}
	d := o.Directory
	if d == nil {
		d = o.Catalog.Directory()
	}
	if d == nil || d.Controls().RouteClosed == 0 {
		return nil, ErrRouteUnsupported
	}
	if err := d.CheckPayloadBudget(min(c.MaxPayloadBytes, c.Outbound.PerSessionBytes-headerSize, int(c.Outbound.ResidentBytes/2-headerSize))); err != nil {
		return nil, err
	}
	r := &routeCatalog{Directory: d, ids: d.Controls(), options: *o}
	if r.options.MaxTag == 0 {
		r.options.MaxTag = sessroute.MaxTag
	}
	if r.options.ReadyTimeout == 0 {
		r.options.ReadyTimeout = 10 * time.Second
	}
	return r, nil
}

func routeText(s string) bool { return s != "" && len(s) <= 256 && utf8.ValidString(s) }
func (g *Gate) routeMessage(id uint32) (sessroute.Entry, bool) {
	if g.routes == nil {
		return sessroute.Entry{}, false
	}
	return g.routes.Lookup(id)
}

// 只保留每组最后一次控制和当前流（含待 Fence 的安装），不累积历史 Grant。
type bindingRoutes struct {
	next    uint16
	wrapped bool
	groups  map[string]*routeGroupState
	tags    map[uint16]*routeStream
}
type routeGroupState struct {
	version          uint64
	install          bool
	grant            RouteGrant
	replace, revoked string
	stream           *routeStream
}
type routeStream struct {
	writerBudget *fpsWriterBudget // immutable after Install; nil for original path
	// writerSeat 是 writerBudget 记账用的席位，安装时定下、之后不变。续期会改写 grant，
	// 而 writer 只持 queueMu 记账，所以不能再从 grant 现算。
	writerSeat         fpsWriteSeat
	grant              RouteGrant
	tag                uint16
	fence              string
	fenceQueued, acked bool
	fenceSent          time.Time
	fenceWrites        uint8
	ready              bool
	last               uint64
	readyBy            time.Time
	stateBy            time.Time // 仅已 Ready 且启用连续流恢复时非零；本地单调时钟。
	// 以下两个数只在 tcpSession.queueMu 内访问，包括 writer 手上的一批。
	queuedBytes  int64
	queuedFrames int
}

func sameRoute(a, b RouteGrant) bool { a.ExpiresUnixMilli = b.ExpiresUnixMilli; return a == b }
func (g *Gate) routeConnectionLocked(b Binding) (*gateConnection, *tcpSession, error) {
	c := g.connections[b.ConnectionNonce]
	if c == nil || c.binding != b || !c.active || g.closing || !g.ready() || (!c.lease.IsZero() && time.Until(c.lease) <= g.config.ClockSkew) {
		return nil, nil, ErrBindingStale
	}
	s, ok := c.session.(*tcpSession)
	if !ok || !s.orderedRoutes() {
		return nil, nil, ErrRouteUnsupported
	}
	return c, s, nil
}
func (c *gateConnection) routeGroup(group string) *routeGroupState {
	if c.routes == nil {
		c.routes = &bindingRoutes{groups: map[string]*routeGroupState{}, tags: map[uint16]*routeStream{}}
	}
	st := c.routes.groups[group]
	if st == nil {
		st = &routeGroupState{}
		c.routes.groups[group] = st
	}
	return st
}
func (r *bindingRoutes) allocate(maxTag uint16) (uint16, bool) {
	for range int(maxTag) {
		if r.next == maxTag {
			r.wrapped = true
			r.next = 0
		}
		r.next++
		if r.tags[r.next] == nil {
			return r.next, r.wrapped
		}
	}
	return 0, false
}

// InstallRoute 供已认证的 Game 控制端调用。非阻塞 Fence：旧号不指向新授权，收到同一通道的 ACK 后，
// 同版本同内容重试才返回短号；不占住等待客户端发 ACK 的 RoomAccess 请求。
func (g *Gate) InstallRoute(ctx context.Context, source ProcessIdentity, grant RouteGrant, replaceGrantID string, version uint64) (uint16, error) {
	if g.routes == nil {
		return 0, ErrRouteUnsupported
	}
	m, ok := g.routes.Lookup(grant.FrameMessageID)
	if ctx == nil || !ok || grant.Profile != m.Profile || grant.Owner.Role != m.OwnerRole || grant.Owner.Process.Validate() != nil || grant.Binding.Validate() != nil || source != grant.Binding.Game || grant.Binding.Gate != g.identity || version == 0 || !routeText(grant.GrantID) || !routeText(grant.RunID) || grant.InstallVersion == 0 || grant.InstallVersion > version || !routeText(grant.AdmissionID) || grant.WorldEpoch == 0 || grant.Seat == 0 || !m.Frame || m.Group != grant.Group || grant.ExpiresUnixMilli <= time.Now().UnixMilli() {
		return 0, ErrInvalidRequest
	}
	g.mu.Lock()
	_, socket, err := g.routeConnectionLocked(grant.Binding)
	if err == nil && g.routeControlInFlight >= g.config.ControlWorkers {
		err = ErrAdmissionFull
	}
	if err == nil {
		budget := min(int64(socket.maxPayloadBytes), socket.maxQueuedBytes/2-headerSize)
		if socket.budget != nil {
			budget = min(budget, socket.budget.limit/2-headerSize)
		}
		err = g.routes.CheckPayloadBudget(int(budget))
	}
	if err != nil {
		g.mu.Unlock()
		return 0, err
	}
	g.routeControlInFlight++
	g.forwards.Add(1)
	g.mu.Unlock()
	defer func() { g.mu.Lock(); g.routeControlInFlight--; g.mu.Unlock(); g.forwards.Done() }()
	ctx, cancel := context.WithTimeout(ctx, g.config.RequestTimeout)
	defer cancel()
	if err := g.routes.options.Authorize(ctx, source, grant); err != nil {
		return 0, err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	c, s, err := g.routeConnectionLocked(grant.Binding)
	if err != nil {
		return 0, err
	}
	if grant.ExpiresUnixMilli <= time.Now().UnixMilli() {
		return 0, ErrBindingStale
	}
	st := c.routeGroup(grant.Group)
	if version < st.version {
		return 0, ErrBindingStale
	}
	// 已认证控制明确替换的旧流不再要求下一帧；若先于 sweep 取得此锁，与 Revoke 一样正常收尾。
	replacing := st.stream != nil && !st.stream.stateBy.IsZero() && replaceGrantID == st.stream.grant.GrantID &&
		replaceGrantID != grant.GrantID && version > st.version && grant.InstallVersion == version
	if st.stream != nil && !replacing && g.expired(st.stream) {
		g.retireLocked(c, st, "expired")
		if !c.active { // 连续流已封住物理绑定；不得把新授权装回同一个 socket。
			return 0, ErrBindingStale
		}
	}
	if version == st.version {
		if !st.install || st.grant != grant || st.replace != replaceGrantID || st.stream == nil {
			return 0, ErrBindingStale
		}
		return g.finishInstallLocked(ctx, c, s, st.stream)
	}
	if old := st.stream; old != nil && old.grant.GrantID == grant.GrantID {
		if !sameRoute(old.grant, grant) || old.fence != "" || grant.ExpiresUnixMilli <= old.grant.ExpiresUnixMilli || replaceGrantID != "" {
			return 0, ErrBindingStale
		}
		old.grant = grant
		*st = routeGroupState{version: version, install: true, grant: grant, stream: old}
		return old.tag, nil
	}
	if grant.InstallVersion != version {
		return 0, ErrBindingStale
	}
	if st.stream != nil {
		if st.stream.grant.GrantID != replaceGrantID {
			return 0, ErrBindingStale
		}
		g.removeRouteLocked(c, st, "replaced")
	} else if (st.grant.GrantID == grant.GrantID || st.revoked == grant.GrantID) || (replaceGrantID != "" && replaceGrantID != st.grant.GrantID && replaceGrantID != st.revoked) {
		return 0, ErrBindingStale
	}
	tag, reuse := c.routes.allocate(g.routes.options.MaxTag)
	if tag == 0 {
		return 0, ErrAdmissionFull
	}
	stream := &routeStream{grant: grant, tag: tag}
	if grant.Group == sessroute.Group {
		stream.writerBudget = g.fpsWriterBudget.Load()
		stream.writerSeat = keyForWrite(grant)
	}
	if reuse {
		stream.fence = newBindingToken()
	}
	*st = routeGroupState{version: version, install: true, grant: grant, replace: replaceGrantID, stream: stream}
	c.routes.tags[tag] = stream
	s.routeWriter.Store(true)
	return g.finishInstallLocked(ctx, c, s, stream)
}
func (g *Gate) finishInstallLocked(ctx context.Context, c *gateConnection, s *tcpSession, r *routeStream) (uint16, error) {
	if r.fence != "" && !r.acked {
		// 只在重试安装时重发原 nonce，三次以内、间隔至少一个请求预算。超时本身永远不放行。
		if !r.fenceQueued || (r.fenceWrites < 3 && time.Since(r.fenceSent) >= g.config.RequestTimeout) {
			b, err := sessroute.EncodeFence(r.tag, r.fence)
			if err != nil {
				return 0, err
			}
			if err = g.queueRouteLocked(ctx, c, s, g.routes.ids.RouteReuseFence, b, nil); err != nil {
				return 0, err
			}
			r.fenceQueued = true
			r.fenceSent = time.Now()
			r.fenceWrites++
		}
		return 0, ErrRouteFencePending
	}
	if r.readyBy.IsZero() {
		r.readyBy = time.Now().Add(g.routes.options.ReadyTimeout)
	}
	r.fence = ""
	return r.tag, nil
}
func (g *Gate) expired(r *routeStream) bool {
	now := time.Now()
	if now.UnixMilli() >= r.grant.ExpiresUnixMilli {
		return true
	}
	if !r.stateBy.IsZero() {
		return !now.Before(r.stateBy)
	}
	return !r.readyBy.IsZero() && r.last == 0 && !now.Before(r.readyBy)
}

// 下行流已不可继续。恢复组须在移除授权前封住真实连接；未启用的组仍只发 RouteClosed。
func (g *Gate) retireLocked(c *gateConnection, st *routeGroupState, reason string) {
	if !g.fenceStateRouteLocked(c, st, reason) {
		g.removeRouteLocked(c, st, reason)
	}
}

// 控制面撤销、替换或拒绝上行通知不是下行丢包，不能借此断开大厅连接。
func (g *Gate) removeRouteLocked(c *gateConnection, st *routeGroupState, reason string) {
	r := st.stream
	if r == nil {
		return
	}
	observeResult("gate", "route_retired_"+reason, Completed)
	delete(c.routes.tags, r.tag)
	st.stream = nil
	if r.fence != "" {
		return
	}
	p, err := sessroute.EncodeClosed(r.grant.Group, r.tag, r.grant.AdmissionID, reason)
	if err == nil {
		err = g.queueRouteLocked(g.ctx, c, c.session.(*tcpSession), g.routes.ids.RouteClosed, p, nil)
	}
	if err != nil {
		observeFailure("gate", "route_closed")
	}
}

// RevokeRoute 精确撤销；没有见过安装时也可记录版本，挡住在途的旧安装。已断开的完整绑定不再准入任何数据。
func (g *Gate) RevokeRoute(ctx context.Context, source ProcessIdentity, binding Binding, group, grantID string, version uint64) error {
	if g.routes == nil {
		return ErrRouteUnsupported
	}
	if _, ok := g.routes.Group(group); !ok || ctx == nil || version == 0 || !routeText(grantID) || source != binding.Game || binding.Validate() != nil || binding.Gate != g.identity {
		return ErrInvalidRequest
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	c := g.connections[binding.ConnectionNonce]
	if c == nil {
		return nil
	}
	if c.binding != binding {
		if c.binding.BindID == "" {
			return ErrBindingStale
		}
		return nil
	}
	st := c.routeGroup(group)
	if version == st.version && !st.install && st.revoked == grantID {
		return nil
	}
	current := st.stream != nil && st.stream.grant.GrantID == grantID
	if version < st.version && !current {
		return nil
	} // 更新的控制高水位已挡住旧安装，目标确已退役。
	if version <= st.version {
		return ErrBindingStale
	}
	if current {
		g.removeRouteLocked(c, st, "revoked")
	}
	// 撤销也可能先于对应安装抵达；记住高水位，不碰别的健康流。
	*st = routeGroupState{version: version, revoked: grantID, stream: st.stream}
	return nil
}
