package entitysync

import (
	"github.com/tjbdwanghaibo/roost-core/framework/entity"
	"github.com/tjbdwanghaibo/roost-core/infra/observe/metrics"
)

// ---- sessions ----

// OpenSession admits a receiver. It is idempotent: an already open session
// stays as it is.
//
// 传输实现 SessionLifecycle 时，先由 SessionOpened 建立传输资源，成功后才发布会话；
// 在此之前 Subscribe/Flush 看不到它，不会向未注册的传输 Push 或报告 SessionLost。
// 返回 nil 表示会话此刻已打开；返回错误表示本次调用没有创建会话。可重试的错误：
//   - ErrSessionClosing：同 ID 上一个 lifetime 的旧发送仍在退出（如 CloseSession 或
//     传输失败后立即重连）。旧发送结束后重试，或为新连接分配新 SessionID。
//   - ErrSessionOpening：同 ID 的另一次 OpenSession 正在等待传输确认。重试即可得到
//     与那次结果一致的状态。
//
// 本方法不等待旧发送退出，也不等待另一次打开完成，可在业务池内调用；需要等待的重试
// 由调用方安排在 I/O 准备阶段或下一次调度。
func (m *Manager) OpenSession(id SessionID) error {
	if m == nil {
		return ErrManagerClosed
	}
	if id == 0 {
		return ErrSessionInvalid
	}
	lifecycle, managed := m.config.Transport.(SessionLifecycle)
	m.mu.Lock()
	if m.closed || m.closing {
		m.mu.Unlock()
		return ErrManagerClosed
	}
	if _, exists := m.sessions[id]; exists {
		m.mu.Unlock()
		return nil
	}
	if _, busy := m.opening[id]; busy {
		m.mu.Unlock()
		return ErrSessionOpening
	}
	if len(m.sessions)+len(m.opening) >= m.config.MaxSessions {
		m.mu.Unlock()
		return ErrSessionLimit
	}
	if !managed {
		m.publishSessionLocked(id)
		m.mu.Unlock()
		return nil
	}
	m.opening[id] = struct{}{}
	m.mu.Unlock()

	err := lifecycle.SessionOpened(id)
	m.mu.Lock()
	delete(m.opening, id)
	if err != nil {
		m.mu.Unlock()
		return err
	}
	if m.closed || m.closing {
		// 传输确认期间 Manager 开始关闭：Close 不会再看到这个 ID，由这里归还传输资源。
		m.mu.Unlock()
		lifecycle.SessionClosed(id)
		return ErrManagerClosed
	}
	m.publishSessionLocked(id)
	m.mu.Unlock()
	return nil
}

// publishSessionLocked 让新 lifetime 对订阅与 Flush 可见；调用方持有 m.mu。
func (m *Manager) publishSessionLocked(id SessionID) {
	opened := newSession(id)
	opened.lifetime.traceID = m.nextLifetime.Add(1)
	opened.epoch = m.nextEpochLocked()
	m.sessions[id] = opened
}

// nextEpochLocked 发出下一个线协议 epoch；调用方持有 m.mu。epoch 在本 Manager 内单调递增、跨会话 ID 共享，
// 而不是每个 lifetime 从 1 开始：接收端丢弃 epoch 更小、或 epoch 相同且 tick 不更大的帧，同一会话 ID 在
// 同一条连接上重开时只有更大的 epoch 能让新全量被接受。uint32 回绕要发出 2^32 个 epoch，跳过 0。
func (m *Manager) nextEpochLocked() uint32 {
	m.lastEpoch++
	if m.lastEpoch == 0 {
		m.lastEpoch = 1
	}
	return m.lastEpoch
}

// SessionEpoch identifies the current receiver reset. Zero means not open. A
// caller that serializes Hold/Open with installation can pin an external target
// to this epoch without decoding frames or disturbing the held/ready state.
func (m *Manager) SessionEpoch(id SessionID) uint32 {
	if m == nil {
		return 0
	}
	if s := m.session(id); s != nil {
		return s.epoch
	}
	return 0
}

// OpenHeldSession admits a receiver that is not ready to receive yet: it can
// be subscribed, but no frame is encoded for it until ReadySession. A client
// that installs its decoder only after the login answer wants this — the
// first snapshot must not race the decoder.
func (m *Manager) OpenHeldSession(id SessionID) error {
	if err := m.OpenSession(id); err != nil {
		return err
	}
	return m.HoldSession(id)
}

// HoldSession stops frames to an open session and starts it over: every
// subscription it holds goes back to "needs a snapshot" and the next frame it
// gets (after ReadySession) opens a new epoch with a FrameFull. Use it when
// the receiver has lost its state — a reconnect, a client-side reset.
//
// 契约：Ready 之后接收端的对象表等于那时仍在的订阅——新 epoch 的 Full 让上一 epoch 的对象全部作废，
// held 期间撤掉的订阅因此不欠 remove。撤到一个订阅都不剩时，这一 lifetime 交付过帧的会话会收到一个
// 不含对象的 Full（owesEmptyFull），接收端照样清空；从未收过帧的会话不发。所以“暂停发布、读权限、
// Apply、Ready”也可以用它，代价是 Ready 后全部对象按全量重发。`frame.Receiver` 的接入方在收到 Full 时
// 先清空旧对象（Receiver 文档的约定）。
func (m *Manager) HoldSession(id SessionID) error {
	if m == nil {
		return ErrManagerClosed
	}
	m.mu.Lock()
	sess, ok := m.sessions[id]
	if !ok {
		m.mu.Unlock()
		return ErrSessionUnknown
	}
	fresh := newSession(id)
	fresh.lifetime = sess.lifetime
	fresh.epoch = m.nextEpochLocked()
	fresh.framesSent = sess.framesSent
	fresh.held = true
	m.sessions[id] = fresh
	if !sess.held {
		m.heldSessions++
	}
	if m.config.Trace != nil {
		m.config.Trace.Record(SyncTraceEvent{Stage: "session_reset", Session: id, Lifetime: fresh.lifetime.traceID, Epoch: fresh.epoch})
	}
	subjects := sessionSubjectsLocked(sess)
	// 新 epoch 从零计持有数：超额暂缓的订阅全部回到普通的待快照，Ready 后按优先级重新准入。
	clear(sess.lifetime.overLimit)
	m.mu.Unlock()
	for _, subj := range subjects {
		subj.mu.Lock()
		if sub, subscribed := subj.subscribers[id]; subscribed && sub.lifetime == sess.lifetime {
			switch sub.kind {
			case kindLeaving:
				// It was owed a remove; with its state gone there is nothing to remove.
				m.removeSubscriptionLocked(subj, id)
			default:
				if sub.overLimit {
					m.unmarkOverLimitLocked(subj, id, sub)
				}
				sub.baseVersion = 0
				sub.snapshotClass = snapshotRecovery
				m.changeSubscriptionKindLocked(subj, id, sub, kindSnapshot)
				sub.revision++
				subj.profilesValid = false
				m.traceSnapshotRequest(subj, fresh)
			}
		}
		m.clearSnapshotWaitLocked(subj)
		subj.mu.Unlock()
	}
	return nil
}

// ReadySession lets frames flow to a held session. Every subject it is
// subscribed to is scheduled so the snapshots go out on the next tick.
func (m *Manager) ReadySession(id SessionID) error {
	if m == nil {
		return ErrManagerClosed
	}
	m.mu.Lock()
	sess, ok := m.sessions[id]
	if !ok {
		m.mu.Unlock()
		return ErrSessionUnknown
	}
	if !sess.held {
		m.mu.Unlock()
		return nil
	}
	next := sess.clone()
	next.held = false
	m.sessions[id] = next
	m.heldSessions--
	subjects := sessionSubjectsLocked(sess)
	owes := next.owesEmptyFull()
	m.mu.Unlock()
	for _, subj := range subjects {
		// 并发退订最多产生一次空检查；并发新增由 Subscribe 自行调度。
		m.markPending(subj.id)
	}
	if owes {
		// 有订阅时 Full 由它们的快照兼任，Flush 复核后丢掉这条登记。
		m.markReset(id)
	}
	m.WakeSync()
	return nil
}

// CloseSession forgets a receiver: its frame state goes, and every subject
// drops its subscription without owing it a remove — there is nobody to send
// one to. The policy that subscribed it is expected to have forgotten it
// already; this is the safety net for the entries it missed.
func (m *Manager) CloseSession(id SessionID) {
	m.dropSession(id, nil, nil, false)
}

// loseSession is CloseSession for a session the manager gave up on — the
// transport refused a frame, or the frame could not be encoded: counted, and
// reported through SessionLost with the classified cause.
func (m *Manager) loseSession(expected *session, cause *SessionLoss) {
	m.dropSession(expected.id, expected, cause, true)
}

// dropSession 删除会话及其全部订阅（不欠 remove），通知传输与政策；expected 非 nil 时只删除仍是该状态的会话。
func (m *Manager) dropSession(id SessionID, expected *session, cause error, lost bool) {
	if m == nil || id == 0 {
		return
	}
	m.mu.Lock()
	removed, existed := m.sessions[id]
	if !existed {
		m.mu.Unlock()
		return
	}
	if expected != nil && removed != expected {
		m.mu.Unlock()
		return
	}
	delete(m.sessions, id)
	// 释放戳在删除会话的同一把 m.mu 内取：这一次打开里的订阅都在 m.mu 内确认生命期并取戳，所以都更小；
	// 同 ID 重开要等 m.mu 放开，新生命期里的订阅戳都更大。政策据此只删除本通知所指那一次打开里的绑定。
	stamp := m.nextStamp()
	if removed.held {
		m.heldSessions--
	}
	subjects := sessionSubjectsLocked(removed)
	m.mu.Unlock()
	if lifecycle, ok := m.config.Transport.(SessionLifecycle); ok {
		lifecycle.SessionClosed(id)
	}
	// 丢掉的来源订阅通知政策：订阅在这里逐条移除，卸载撤销后尚待重新提交的记录没有订阅可遍历，另行查找。
	var released []queuedRelease
	for _, subj := range subjects {
		subj.mu.Lock()
		if sub, subscribed := subj.subscribers[id]; subscribed && sub.lifetime == removed.lifetime {
			released = releasedLocked(released, sub.sources, id, subj.id, stamp)
			m.removeSubscriptionLocked(subj, id)
			if subj.retiring && len(subj.subscribers) == 0 {
				// Its last subscriber left before the remove could go out.
				defer m.forget(subj)
			}
		}
		subj.mu.Unlock()
	}
	m.queueReleases(m.releasedRecordsOfSession(released, id, stamp))
	if lost {
		m.sessionsLost.Add(1)
		metrics.IncCounter("entitysync_sessions_lost_total", nil, 1)
		if target, ok := m.config.Transport.(EpochTransport); ok {
			target.SessionLostEpoch(id, removed.epoch, cause)
		}
		if m.config.SessionLost != nil {
			m.config.SessionLost(id, cause)
		}
	}
}

// adoptSession 只采纳仍属于同一会话状态的交付，Hold/重开不能被旧 Push 覆盖。
func (m *Manager) adoptSession(expected, next *session) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[next.id] != expected {
		return false
	}
	m.sessions[next.id] = next
	return true
}

func (m *Manager) session(id SessionID) *session {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sessions[id]
}

// sessionHoldsSubject 以成功准入后采纳的引用表判断客户端是否持有对象。
// kindSnapshot 只表示下一次要发全量，不能证明旧视图从未交付。
func (m *Manager) sessionHoldsSubject(id SessionID, subjectID int64) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	sess := m.sessions[id]
	if sess == nil || sess.held {
		return false
	}
	_, held := sess.objects[subjectID]
	return held
}

// ---- subscriptions ----

// SubscriptionSource 表示一个独立的订阅来源。重复订阅替换本来源的 profile，
// 不增加计数；释放只影响本来源。来源令牌必须复用，不能每次调用都新建。
// 它只能合并业务已授权的视图，不承担权限校验。
type SubscriptionSource struct {
	manager *Manager
	// resubmit 非 nil 时，本来源被框架撤销的订阅在同 ID 重新登记后交还给它（NewSubscriptionSourceWithResubmit）。
	resubmit func([]RetractedSubscription)
	// released 非 nil 时，框架因会话关闭或业务注销丢掉本来源的订阅后通知它（NewSubscriptionSourceWithHooks）。
	released func([]ReleasedSubscription)
	// deferred 非 nil 时，本来源的订阅因会话这一类已满被暂缓后通知它（SubscriptionSourceHooks.Deferred）。
	deferred func([]DeferredSubscription)
}

// NewSubscriptionSource 为一个独立所有者创建可复用的来源令牌。
func (m *Manager) NewSubscriptionSource() *SubscriptionSource {
	return &SubscriptionSource{manager: m}
}

// Subscribe 以本来源让 session 订阅 subject 的 profile 视图；见 Manager.Subscribe。
func (s *SubscriptionSource) Subscribe(session SessionID, subjectID int64, profile entity.SyncProfile) error {
	_, err := s.SubscribeStamped(session, subjectID, profile)
	return err
}

// SubscribeStamped 与 Subscribe 相同，成功时另外返回这次订阅的戳：戳在确认会话生命期与 subject 登记的
// 同一临界区内取得，与 ReleasedSubscription.Stamp 同一时钟。政策把它记在自己的簿记上，收到释放通知时只删除戳小于
// 通知的那些——那是通知所指那一次会话打开 / 那一次登记里做的；更大的是通知途中在重开的会话或重新登记的 subject 上
// 重新做的，与这次释放无关，即使它此刻已被卸载撤销、正等待重新提交。重复订阅（同视图的空操作）也返回新的戳。
func (s *SubscriptionSource) SubscribeStamped(session SessionID, subjectID int64, profile entity.SyncProfile) (SubscriptionStamp, error) {
	if s == nil {
		return 0, ErrManagerClosed
	}
	return s.manager.subscribe(s, session, subjectID, profile, false)
}

// SubscribePinned 与 SubscribeStamped 相同，另外把这对订阅“钉住”：会话里这一类对象已满时它永不暂缓，必要时挤掉
// 同类里优先级最低的未钉住对象（超额降级，见 over_limit.go）。只给玩家看自己这类必须永远在客户端的视图用（SelfView、
// Interest 的 self）；同一来源之后用 Subscribe / SubscribeStamped 再说一次就取消钉住，Unsubscribe 一并取消。
func (s *SubscriptionSource) SubscribePinned(session SessionID, subjectID int64, profile entity.SyncProfile) (SubscriptionStamp, error) {
	if s == nil {
		return 0, ErrManagerClosed
	}
	return s.manager.subscribe(s, session, subjectID, profile, true)
}

// Unsubscribe 释放本来源对 (session, subject) 的订阅；其他来源仍持有时不发 remove。
func (s *SubscriptionSource) Unsubscribe(session SessionID, subjectID int64) error {
	if s == nil {
		return ErrManagerClosed
	}
	return s.manager.unsubscribe(s, session, subjectID)
}

// Holds 报告本来源此刻是否让 session（当前这一次打开）订阅着 subject：subject 已登记、未退役，订阅的来源里有本来源。
// 被框架撤销、尚待重新提交的 pair 不算。它只是当前值：通知途中重新订阅、随即又被撤销的 pair 此刻为假，
// 不能据此判断释放通知是否过期——那要比较 SubscribeStamped 的戳与 ReleasedSubscription.Stamp。
func (s *SubscriptionSource) Holds(session SessionID, subjectID int64) bool {
	if s == nil || s.manager == nil {
		return false
	}
	m := s.manager
	sess := m.session(session)
	subj := m.subject(subjectID)
	if sess == nil || subj == nil {
		return false
	}
	subj.mu.Lock()
	defer subj.mu.Unlock()
	if subj.retiring {
		return false
	}
	sub := subj.subscribers[session]
	if sub == nil || sub.lifetime != sess.lifetime {
		return false
	}
	_, held := sub.sources[s]
	return held
}

// Subscribe 使用默认来源订阅。重复调用幂等，改变 profile 时替换默认来源的视图。
// 与其他来源重叠时，只发送按 LOD、Key、SchemaVersion 升序选出的一个视图。
func (m *Manager) Subscribe(session SessionID, subjectID int64, profile entity.SyncProfile) error {
	_, err := m.subscribe(nil, session, subjectID, profile, false)
	return err
}

// subscribe 成功时返回订阅戳（SubscribeStamped），在持有 subj.mu 与 m.mu、生命期与退役检查通过之后取得。
// pinned 记下或取消本来源的钉住（SubscribePinned）。
func (m *Manager) subscribe(source *SubscriptionSource, session SessionID, subjectID int64, profile entity.SyncProfile, pinned bool) (SubscriptionStamp, error) {
	if m == nil {
		return 0, ErrManagerClosed
	}
	if session == 0 {
		return 0, ErrSessionInvalid
	}
	sess := m.session(session)
	if sess == nil {
		return 0, ErrSessionUnknown
	}
	subj := m.subject(subjectID)
	if subj == nil {
		return 0, ErrSubjectNotRegistered
	}
	profile = profile.Normalize()
	subj.mu.Lock()
	defer subj.mu.Unlock()
	// 验证生命周期与双向登记在同一临界区完成，Close 不会漏掉新订阅。
	m.mu.Lock()
	defer m.mu.Unlock()
	if current := m.sessions[session]; current == nil || current.lifetime != sess.lifetime {
		return 0, ErrSessionUnknown
	}
	if subj.retiring {
		return 0, ErrSubjectRetiring
	}
	if existing := subj.subscribers[session]; existing != nil && existing.lifetime == sess.lifetime {
		existing.sources[source] = profile
		setPinned(existing, source, pinned)
		if existing.pinned() && existing.waitsForRoom() {
			// 钉住的订阅永不暂缓：放回 pending，下一次准入排在最前、必要时挤掉同类里优先级最低的对象。
			m.unmarkOverLimitLocked(subj, session, existing)
			delete(existing.lifetime.overLimit, subjectID)
			m.markPending(subjectID)
			m.WakeSync()
		}
		active := m.bestProfile(existing.sources)
		if existing.kind != kindLeaving && existing.profile == active {
			return m.nextStamp(), nil
		}
		if existing.kind == kindLeaving {
			existing.snapshotClass = snapshotArrival
		}
		existing.profile, existing.baseVersion = active, 0
		m.changeSubscriptionKindLocked(subj, session, existing, kindSnapshot)
		existing.revision++
		subj.profilesValid = false
		m.traceSnapshotRequest(subj, m.sessions[session])
		m.markPending(subjectID)
		m.WakeSync()
		return m.nextStamp(), nil
	}
	// 每 subject 订阅者上限只拦新会话（同一会话已被别的来源订阅时走上面的分支）。钉住的订阅（玩家看自己）不受上限：
	// 它的契约是永不暂缓，现有钉住来源都是“会话看自己的实体”，所以每个 subject 至多超出钉住订阅的个数。
	if !pinned && subj.subscribers[session] == nil && len(subj.subscribers) >= m.config.MaxSubscribersPerSubject {
		m.subscriberLimitRefused.Add(1)
		metrics.IncCounter(subscriberLimitRefusedMetric, nil, 1)
		return 0, ErrSubscriberLimit
	}
	if old := subj.subscribers[session]; old != nil {
		delete(old.lifetime.subjects, subjectID)
		m.changeSubscriptionKindLocked(subj, session, old, kindLeaving)
		m.subscriptionCount.Add(-1)
	}
	created := &subscription{
		profile: profile, sources: map[*SubscriptionSource]entity.SyncProfile{source: profile},
		kind: kindSnapshot, revision: 1, lifetime: sess.lifetime,
	}
	setPinned(created, source, pinned)
	subj.subscribers[session] = created
	subj.profilesValid = false
	m.lanes[subj.class].snapshotRequests.update(subj, session, subj.subscribers[session])
	m.subscriptionCount.Add(1)
	sess.lifetime.subjects[subjectID] = subj
	m.traceSnapshotRequest(subj, m.sessions[session])
	m.markPending(subjectID)
	m.WakeSync()
	subj.lastSlotAdded = m.nextStamp()
	return subj.lastSlotAdded, nil
}

// Unsubscribe 只释放默认来源。其他来源仍持有时不会发送 remove。
func (m *Manager) Unsubscribe(session SessionID, subjectID int64) error {
	return m.unsubscribe(nil, session, subjectID)
}

func (m *Manager) unsubscribe(source *SubscriptionSource, session SessionID, subjectID int64) error {
	if m == nil {
		return ErrManagerClosed
	}
	subj := m.subject(subjectID)
	if subj == nil {
		// 政策释放了缺席实体的 pair：框架撤销时记下的这条不再交还。
		m.dropRetracted(source, session, subjectID)
		return ErrSubjectNotRegistered
	}
	subj.mu.Lock()
	// forget 要取 subj.mu，必须在解锁之后执行；直接 defer forget 会按后进先出在持锁时运行。
	forgetAfter := false
	defer func() {
		subj.mu.Unlock()
		if forgetAfter {
			m.forget(subj)
		}
	}()
	existing := subj.subscribers[session]
	if existing == nil {
		m.dropRetracted(source, session, subjectID)
		return ErrSubscriptionNotFound
	}
	if _, held := existing.sources[source]; !held {
		m.dropRetracted(source, session, subjectID)
		return ErrSubscriptionNotFound
	}
	delete(existing.sources, source)
	delete(existing.pinnedBy, source)
	if len(existing.sources) > 0 {
		active := m.bestProfile(existing.sources)
		if active != existing.profile {
			existing.profile, existing.baseVersion = active, 0
			m.changeSubscriptionKindLocked(subj, session, existing, kindSnapshot)
			existing.revision++
			subj.profilesValid = false
			if sess := m.session(session); sess != nil {
				m.traceSnapshotRequest(subj, sess)
			}
			m.markPending(subjectID)
			m.WakeSync()
		}
		return nil
	}
	if m.config.Trace != nil {
		if sess := m.session(session); sess != nil {
			m.config.Trace.Record(SyncTraceEvent{Stage: "baseline_cancelled", SubjectID: subjectID, Session: session, Lifetime: sess.lifetime.traceID, Epoch: sess.epoch})
		}
	}
	if !existing.inFlight && !m.sessionHoldsSubject(session, subjectID) {
		m.removeSubscriptionLocked(subj, session)
		forgetAfter = subj.retiring && len(subj.subscribers) == 0
		return nil
	}
	m.changeSubscriptionKindLocked(subj, session, existing, kindLeaving)
	existing.revision++
	subj.profilesValid = false
	m.markPending(subjectID)
	m.WakeSync()
	return nil
}

// Subscribers reports the sessions subscribed to a subject, in ascending
// order, whatever their standing.
func (m *Manager) Subscribers(subjectID int64) []SessionID {
	subj := m.subject(subjectID)
	if subj == nil {
		return nil
	}
	subj.mu.Lock()
	defer subj.mu.Unlock()
	return subj.sessionsLocked()
}

// subscriberLimitRefusedMetric 是被每 subject 订阅者上限拒绝的订阅次数（ManagerStats.SubscriberLimitRefused 的指标）。
const subscriberLimitRefusedMetric = "entitysync_subscriber_limit_refused_total"

// SubscriberRoom 报告 subject 此刻还能接受几个新会话的非钉住订阅：MaxSubscribersPerSubject 减去已有的订阅项，不小于 0。
// 已退订、remove 还没交付的项（客户端仍持有对象）照样占位，remove 交付后空位才出现；钉住的订阅不受上限，可能让
// 订阅项多于上限，此时为 0。subject 未登记时为 0（重新登记后是新的 subject，空位从上限算起）。
//
// 给被 ErrSubscriberLimit 拒绝的政策判断何时重说（policy.Interest 的等空位队列）：只读，只取 subject.mu，
// 与 Subscribers 相同；结果只是此刻的快照，重说时仍可能被别的来源抢先而再次被拒。
func (m *Manager) SubscriberRoom(subjectID int64) int {
	if m == nil {
		return 0
	}
	subj := m.subject(subjectID)
	if subj == nil {
		return 0
	}
	subj.mu.Lock()
	defer subj.mu.Unlock()
	return max(0, m.config.MaxSubscribersPerSubject-len(subj.subscribers))
}

// SubscriberSlotsSince 给等订阅的政策一次一致的快照：新会话的空位数、最近分配槽的戳，以及仅当戳不同于 seen 时
// 按 ID 排列的占位会话（含待 remove 的项，同一会话可以重新使用它）。持有列表是调用方的副本；稳态不复制。
// 戳来自整个 Manager 的时钟，subject 注销再登记不会与旧戳相撞。删除只增加空位，不需要唤醒寻找同会话的等待者。
func (m *Manager) SubscriberSlotsSince(subjectID int64, seen SubscriptionStamp) (free int, stamp SubscriptionStamp, occupied []SessionID) {
	if m == nil {
		return 0, 0, nil
	}
	subj := m.subject(subjectID)
	if subj == nil {
		return 0, 0, nil
	}
	subj.mu.Lock()
	defer subj.mu.Unlock()
	if subj.lastSlotAdded != seen {
		occupied = subj.sessionsLocked()
	}
	return max(0, m.config.MaxSubscribersPerSubject-len(subj.subscribers)), subj.lastSlotAdded, occupied
}

// MaxSubscribersPerSubject 返回实际生效的每 subject 订阅者上限（配置为 0 时是 DefaultMaxSubscribersPerSubject）。
func (m *Manager) MaxSubscribersPerSubject() int { return m.config.MaxSubscribersPerSubject }

// sessionSubjectsLocked 在 Manager.mu 内复制；调用方必须解锁后再访问 subject。
func sessionSubjectsLocked(sess *session) []*subject {
	subjects := make([]*subject, 0, len(sess.lifetime.subjects))
	for _, subj := range sess.lifetime.subjects {
		subjects = append(subjects, subj)
	}
	return subjects
}

// removeSubscriptionLocked 统一清理双向索引，调用方持有 subject.mu。
// 使用订阅自己的 lifetime，旧帧或旧 Close 不能删除重开会话的订阅。
func (m *Manager) removeSubscriptionLocked(subj *subject, sid SessionID) {
	sub := subj.subscribers[sid]
	if sub == nil {
		return
	}
	m.mu.Lock()
	delete(sub.lifetime.subjects, subj.id)
	delete(sub.lifetime.overLimit, subj.id)
	delete(subj.subscribers, sid)
	m.changeSubscriptionKindLocked(subj, sid, sub, kindLeaving)
	m.subscriptionCount.Add(-1)
	// Ready 之后、新 epoch 的 Full 发出之前撤掉了最后一个订阅：再没有快照能兼任 Full，登记空 Full。
	current := m.sessions[sid]
	owes := current != nil && current.lifetime == sub.lifetime && current.owesEmptyFull() && len(sub.lifetime.subjects) == 0
	m.mu.Unlock()
	subj.profilesValid = false
	m.clearSnapshotWaitLocked(subj)
	if owes {
		m.markReset(sid)
		m.WakeSync()
	}
}

// setPinned 记下（pinned）或取消 source 对订阅的钉住；调用方持有 subject.mu。
func setPinned(sub *subscription, source *SubscriptionSource, pinned bool) {
	if pinned {
		if sub.pinnedBy == nil {
			sub.pinnedBy = make(map[*SubscriptionSource]struct{}, 1)
		}
		sub.pinnedBy[source] = struct{}{}
	} else {
		delete(sub.pinnedBy, source)
	}
}

// markReset 登记一个可能欠空 Full 的会话，由下一次 Flush 复核；pendingMu 是最内层锁，持任何锁时都可调用。
func (m *Manager) markReset(id SessionID) {
	m.pendingMu.Lock()
	m.resets[id] = struct{}{}
	m.pendingMu.Unlock()
}
