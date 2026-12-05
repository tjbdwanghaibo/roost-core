import { RelayProtocolError, type Welcome } from "./codec.js";
import { DeliveryKind as K, encodeDelivery, type DeliveryMessage, type DeliveryMeta } from "./delivery-codec.js";
import type { CompletedChunks } from "./delivery-chunks.js";
import type { DeliveryIdentity, DeliveryPolicy } from "./lobby.js";

export interface DeliverySeat extends DeliveryIdentity { readonly room: string; readonly slot: number }
/** Return only after the gameplay change AND its cursor/version are applied. A rejection is not an ACK.
 * Do not emit new requests from an invalidated async callback: check signal.aborted first.
 * 换主或断线之前已经收到、还在排队的帧仍按到达顺序交给回调，这时 signal 一开始就是中止的：照常应用，不要据此发新请求。 */
export type DeliveryHandler = (message: DeliveryMessage, signal: AbortSignal) => void | boolean | Promise<void | boolean>;
export interface DeliveryOptions {
  policy: DeliveryPolicy;
  /**
   * 整份 Latest / Checkpoint（编码后的 DL1 正文，分片的是重组之后）的上限。协议硬上限 384 KiB；还不超过
   * snapshotMaxBytes + 8192，这是 relay 组装一份基线的上限。检查点的玩法字节另外不超过 snapshotMaxBytes。
   */
  maxBaselineBytes?: number;
  /**
   * DL1 单帧的载荷上限，缺省 64 KiB，要与 relay 的 max_payload_bytes 一致；同时不超过 maxPayloadBytes。
   * 编码后超过它的 Latest / Checkpoint 自动分片；其他消息不能分片，本地抛错。
   */
  maxFrameBytes?: number;
  /** Loaded together with this seat's gameplay state (never use a server ACK or a legacy snapshot sequence).
   * Include streams at cursor 0 if offline events on those streams must be recovered before the first live frame. */
  loadCursors?: (seat: Readonly<DeliverySeat>) => Iterable<readonly [string, bigint]>;
  applyEvent?: DeliveryHandler;
  applyState?: DeliveryHandler;
  restoreCheckpoint?: DeliveryHandler;
  replayHostEvent?: DeliveryHandler;
  onIntent?: DeliveryHandler;
  onNeedFull?: DeliveryHandler;
  onReceipt?: DeliveryHandler;
  onTransient?: DeliveryHandler;
  /** Includes missing handlers, an application failure or a requested catch-up beyond retained history. */
  onError?: (error: Error, message?: DeliveryMessage) => void;
}
export interface DeliveryAudience { target?: number; group?: string }
export interface EventRequest extends DeliveryAudience { request: string; msg: number; stream?: string; ref?: string; from?: number }
/** after：收到的席位先在 stream 上应用到这个游标才应用这份状态。只能配具名的 stream 和单席 target，见 validAfter。 */
export interface StateRequest extends DeliveryAudience { key: string; msg: number; version: bigint; after?: bigint; stream?: string }

interface Baseline { version: bigint; stream: string; group?: string; key: string }
interface SeatState { cursors: Map<string, bigint>; floors: Map<string, bigint>; versions: Map<string, Baseline> }
// A reset ends old subscription obligations, not gameplay. Never persist or ACK its floor as applied.
function resumeCursor(state: SeatState, stream: string): bigint {
  const applied = state.cursors.get(stream) ?? 0n, floor = state.floors.get(stream) ?? 0n;
  return applied > floor ? applied : floor;
}
// Keep the last accepted cursor even after a failed apply: repeated gaps at that point must
// not spin, but a fresh discovery/page hint may retry once the request is no longer in flight.
interface ResumeRequest { cursor: bigint; inFlight: boolean }
// unacked：这条连接上已应用、relay 还没用 applied 回执确认的游标（流 → 游标）。换任期时旧任期发出的确认可能
// 已被 relay 按 stale 拒收，进入新任期后要重发。
// 已应用和已确认都是席位的进度，同一席位重连时与 state 一起带到新连接。
// abandoned：这条连接上还没开始应用的帧不再交给玩法（接收队列溢出、应用关闭客户端）。
// drained：断线后等这条连接的帧交付完的一方（见 detach）。
interface Connection {
  seat: DeliverySeat; state: SeatState; requests: Map<string,ResumeRequest>; chunkBarriers: number; unacked: Map<string,bigint>;
  abandoned?: boolean; drained?: () => void;
}
// 接收队列的一项。m 是到达的帧；key 只有还能被同键新值替换的 Latest 才有。
// recovery：候选恢复用的帧，按 MAX_RECOVERY_FRAMES 计，不占席位实时流的 MAX_QUEUE_FRAMES。
interface Job { c: Connection; size: number; m?: DeliveryMessage; key?: string; recovery?: boolean; run: () => Promise<void> }
// boundary：relay 给出了追平边界，而且本地恢复游标正好到那里。answered：这个边界上已经发过 Ready。
// sent：这次候选期发过 Ready（relay 把房主授给本席时核对用）。
interface Recovery {
  epoch: bigint; stream?: string; cursor?: bigint; life: AbortController; broken?: boolean; pending: number;
  boundary?: boolean; answered?: boolean; sent?: boolean;
}
interface Role { epoch: bigint; host: boolean; candidate: boolean; changing: boolean }
const empty = new Uint8Array(0);
const MAX_KEYS = 4096;
const MAX_QUEUE_FRAMES = 1024, MAX_QUEUE_BYTES = 16 * 1024 * 1024;
// 候选恢复用的帧（检查点和它之后的权威尾部）单独计数。relay 按自己的发送进度把尾部连续发完，中间不等候选确认，
// 回放慢一点整段尾部就都排在这里；它的长度由 relay 的权威日志封顶（4096 条事件），再加一份检查点。
// 字节仍与其他帧共用 MAX_QUEUE_BYTES。
const MAX_RECOVERY_FRAMES = 4096 + 1;
// 可覆盖状态的身份：任期、生产者、流、对象键、消息号与受众都相同才是同一个值的新旧版本。
function stateKey(m: DeliveryMeta): string {
  return JSON.stringify([String(m.epoch ?? 0n), m.from ?? 0, m.stream ?? "", m.key, m.msg ?? 0, m.group ?? "", m.target ?? 0]);
}
/**
 * 玩法处理跟不上：等待应用的帧超过 1024 帧或 16 MiB（候选恢复用的检查点和权威尾部另计，最多 4097 帧）。连接按 Disconnected 结束（不是协议错误），配置了自动重连就重连，
 * 没配置的由业务调 rejoin；已应用的游标留在本地，重连后从它续读。这条连接上还没应用的帧不再交给玩法：
 * Event 由续读补回，其中的回执不会重发，要用 query 按原请求 ID 查询。
 */
export class DeliveryBacklogError extends Error {
  constructor() {
    super("relay: DL1 application queue exhausted");
    this.name = "DeliveryBacklogError";
  }
}
function checkCounter(n: bigint) {
  if (typeof n !== "bigint" || n < 0n || n > 0xffffffffffffffffn) throw new RelayProtocolError("invalid DL1 cursor");
}
function limit<K,V>(m: Map<K,V>, k: K) {
  if (m.size >= MAX_KEYS && !m.has(k)) throw new RelayProtocolError("DL1 local state limit reached");
}
// 不看本地状态就能判定的协议违例，在帧入队之前同步检查：这里抛出的 RelayProtocolError 由连接层按 Protocol
// 断开。放进排队的应用里就只会走到 onError，连接还留着，对端的错误被当成了玩法没应用。
function checkDownlink(m: DeliveryMessage) {
  switch (m.kind) {
    case K.Event:
      if (!m.meta.cursor) throw new RelayProtocolError("DL1 event without a recipient cursor");
      return;
    case K.Latest: case K.Delta:
      if (!m.meta.key || !m.meta.version) throw new RelayProtocolError("DL1 state without key/version");
      return;
    case K.Receipt:
      if (m.meta.code === "resume_required" && !m.meta.stream) throw new RelayProtocolError("resume_required missing stream");
  }
}
// 状态的 after 是“这个席位在该流上先应用到第几条”。各席的流序号从自己获得读权时起算，互不相同，所以它只能配
// 一条具名的流和单席 target：广播或组发布带上它，序号较小的席位永远等不到。relay 准入时同样拒收。
export function validAfter(m: Pick<DeliveryMeta,"after"|"stream"|"target">): boolean {
  return !m.after || (!!m.stream && !!m.target);
}
// 发送方自己负责的字段在写出之前先查（与 Go 客户端相同）：请求 ID、裁决引用成对、状态的键与版本、增量基线、
// 前置游标的受众、提示的寿命、组名。这些写法 relay 一律拒收，回执里还可能没有能对上的请求 ID。角色与消息策略仍由 relay 裁定。
function checkPublication(kind: K, m: DeliveryMeta) {
  let ok = true;
  switch (kind) {
    case K.Intent: case K.Query: ok = !!m.request; break;
    case K.Event: ok = !!m.request && !m.from === !m.ref; break;
    case K.Latest: ok = !!m.key && !!m.version && validAfter(m); break;
    case K.Delta: ok = !!m.key && !!m.version && (m.base ?? 0n) < m.version && validAfter(m); break;
    case K.Transient: ok = !!m.ttl && validAfter(m); break;
    case K.Group: ok = !!m.group; break;
    case K.RejectIntent: ok = !!m.ref && !!m.from; break;
  }
  if (!ok) throw new RelayProtocolError(`invalid DL1 ${K[kind]} publication`);
}
// 句柄 → 它对一条发布的本地结论（DeliveryConnection.admits）。不放进 RelayDelivery：那是给玩法的接口，
// 这个问题只有 DeliveryOutbox 在入队前问。
const admissions = new WeakMap<object, (kind: K, meta: DeliveryMeta, body: number) => boolean>();
/**
 * 句柄此刻会不会在本地拒绝这条发布（body 是玩法字节数，不需要内容）。true：会交给连接去写；false：角色不允许
 * 或句柄已过期；抛错：大小或字段不合法，抛的就是句柄发送时会抛的那个错误。不是本 SDK 发出的句柄（测试替身）
 * 不查，返回 true。
 */
export function admissible(handle: object, kind: K, meta: DeliveryMeta, body: number): boolean {
  const admits = admissions.get(handle);
  return admits ? admits(kind, meta, body) : true;
}
// 记下一条欠着本席事件的流（游标从 0 起），断线或换任期后的续读才会带上它。
function know(state: SeatState, stream: string) {
  limit(state.cursors, stream); if (!state.cursors.has(stream)) state.cursors.set(stream, 0n);
}

/** A true send result means accepted locally (possibly waiting behind a baseline hash), never a receipt. */
export interface RelayDelivery {
  readonly seat: Readonly<DeliverySeat> | undefined;
  readonly lastError: Error | undefined;
  readonly recoveredCursor: bigint | undefined;
  cursor(stream: string): bigint;
  submitIntent(request: string, msg: number, body: Uint8Array): boolean;
  commitEvent(meta: EventRequest, body: Uint8Array): boolean;
  publishLatest(meta: StateRequest, body: Uint8Array): boolean;
  publishDelta(meta: StateRequest & {base: bigint}, body: Uint8Array): boolean;
  emitTransient(meta: DeliveryAudience & {msg: number; ttl: number}, body: Uint8Array): boolean;
  setGroup(group: string, slots: number[]): boolean;
  checkpoint(cursor: bigint, body: Uint8Array, stream?: string): boolean;
  rejectIntent(from: number, ref: string): boolean;
  query(request: string): boolean;
  /** Force a retry from trusted local progress, even if a request at that point is in flight. */
  resume(stream: string): boolean;
  /** Repeat the ACK for the trusted local cursor; cannot advance it. */
  applied(stream: string): boolean;
  needFull(meta: Pick<DeliveryMeta,"key"|"msg"|"version"|"group"|"target"|"stream">): boolean;
  /** Only after successful checkpoint restore and contiguous authoritative tail replay, for this candidacy. */
  ready(epoch: bigint, cursor: bigint): boolean;
}

/** Internal per-RelayClient session binding. WS receive stays synchronous; gameplay dispatch is serialized
 * (also across reconnects) so a replay never races an already-started application of the same event. */
export class DeliveryConnection implements RelayDelivery {
  private current?: Connection;
  private previous?: Connection;
  private recovery?: Recovery;
  private term = new AbortController();
  // 收到还没应用的帧，按到达顺序排队，一次只应用一帧（跨重连也是）。active 是正在应用的那一帧，仍计入两项上限。
  private queue: Job[] = [];
  private active?: Job;
  private draining = false;
  private bytes = 0;
  private recovering = 0; // 队列里（含正在应用的）候选恢复用的帧数
  // 队尾“同一顺序区间”里还没开始应用的 Latest：状态身份 → 队列项。排进 Event、回执、检查点、分片、发现等任何
  // 别的帧或角色变化都是边界，清空它；Transient 不是边界；Delta 只隔断它自己那个状态（它依赖前面那份完整值）。
  private latest = new Map<string, Job>();
  lastError: Error | undefined;
  // fits：一条发布按大小能否发出（正文字节数、编码后的信封字节数），不能就抛错；写出时和入队前问的是同一个。
  constructor(private readonly opts: DeliveryOptions, private readonly role: () => Role,
    private readonly write: (m: DeliveryMessage) => boolean,
    private readonly fits: (kind: K, body: number, envelope: number) => void = () => {}) {}

  handle(): RelayDelivery | undefined {
    const c = this.current, term = this.term, self = this;
    if (!c) return undefined;
    const live = () => this.current === c && this.term === term;
    const handle: RelayDelivery = {
      seat: c.seat, get lastError() { return self.lastError; },
      get recoveredCursor() { return live() ? self.recoveredCursor : undefined; },
      cursor: s => c.state.cursors.get(s) ?? 0n,
      submitIntent: (id,msg,b) => live() && this.submitIntent(id,msg,b), commitEvent: (m,b) => live() && this.commitEvent(m,b),
      publishLatest: (m,b) => live() && this.publishLatest(m,b), publishDelta: (m,b) => live() && this.publishDelta(m,b),
      emitTransient: (m,b) => live() && this.emitTransient(m,b), setGroup: (g,s) => live() && this.setGroup(g,s),
      checkpoint: (n,b,s) => live() && this.checkpoint(n,b,s), rejectIntent: (s,id) => live() && this.rejectIntent(s,id),
      query: id => live() && this.query(id), resume: s => live() && this.resume(s), applied: s => live() && this.applied(s),
      needFull: m => live() && this.needFull(m), ready: (e,n) => live() && this.ready(e,n),
    };
    admissions.set(handle, (kind,meta,body) => live() && this.admits(c,kind,meta,body));
    return handle;
  }
  get termSignal() { return this.term.signal; }
  get seat() { return this.current?.seat; }
  get recoveredCursor() { return this.recovery?.broken ? undefined : this.recovery?.cursor; }
  cursor(stream: string) { return (this.current ?? this.previous)?.state.cursors.get(stream) ?? 0n; }
  // 此刻的角色能不能发这个 kind：意图只有成员发；裁决、分组、检查点只有就任的房主发；状态和提示房主、成员都能发；
  // 候选期和换主期间这些都不发。续读、确认、查询等不分角色。
  private permits(kind: K): boolean {
    const r = this.role();
    switch (kind) {
      case K.Intent: return !r.host && !r.candidate && !r.changing;
      case K.Event: case K.Group: case K.Checkpoint: case K.RejectIntent: return r.host && !r.candidate && !r.changing;
      case K.Latest: case K.Delta: case K.Transient: return !r.candidate && !r.changing;
      default: return true;
    }
  }
  // 给一条发布带上当前任期和接管代次：发出去的元数据就是这一份。
  private stamp(c: Connection, meta: DeliveryMeta): DeliveryMeta {
    return {...meta, epoch: this.role().epoch, generation: c.seat.generation};
  }
  private send(kind: K, meta: DeliveryMeta, body: Uint8Array = empty): boolean {
    const c = this.current;
    if (!c || !this.permits(kind)) return false;
    checkPublication(kind, meta);
    return this.write({kind, meta: this.stamp(c, meta), body});
  }
  // 不写出、不需要正文内容，给出 send 对同一条发布的本地结论：角色、发送方字段、带上任期后的元数据能否编码、
  // 信封大小（信封就是这段头部后面接正文）。false 与抛错的含义同 send。连接层暂时写不进去（socket 不可写、
  // 等待哈希的写太多）不在这里判断，那不是这条发布本身的问题。
  private admits(c: Connection, kind: K, meta: DeliveryMeta, body: number): boolean {
    if (!this.permits(kind)) return false;
    checkPublication(kind, meta);
    const header = encodeDelivery({kind, meta: this.stamp(c, meta), body: empty});
    this.fits(kind, body, header.length + body);
    return true;
  }
  submitIntent(request: string, msg: number, body: Uint8Array) { return this.send(K.Intent, {request, msg}, body); }
  commitEvent(m: EventRequest, body: Uint8Array) {
    const {request, msg, stream, ref, from, target, group} = m;
    return this.send(K.Event, {request, msg, stream, ref, from, target, group}, body);
  }
  publishLatest(m: StateRequest, body: Uint8Array) {
    const {key, msg, version, after, stream, group, target} = m;
    return this.send(K.Latest, {key, msg, version, after, stream, group, target}, body);
  }
  publishDelta(m: StateRequest & {base: bigint}, body: Uint8Array) {
    const {key, msg, version, base, after, stream, group, target} = m;
    return this.send(K.Delta, {key, msg, version, base, after, stream, group, target}, body);
  }
  emitTransient(m: DeliveryAudience & {msg: number; ttl: number}, body: Uint8Array) {
    const {msg, ttl, group, target} = m; return this.send(K.Transient, {msg, ttl, group, target}, body);
  }
  setGroup(group: string, slots: number[]) { return this.send(K.Group, {group, slots}); }
  checkpoint(cursor: bigint, body: Uint8Array, stream?: string) { return this.send(K.Checkpoint, {cursor, stream}, body); }
  rejectIntent(from: number, ref: string) { return this.send(K.RejectIntent, {from, ref}); }
  query(request: string) { return this.send(K.Query, {request}); }
  resume(stream: string) { return this.resumeLocal(stream, false); }
  private resumeLocal(stream: string, automatic: boolean) {
    const c = this.current; if (!c) return false;
    const cursor = resumeCursor(c.state,stream), last = c.requests.get(stream);
    if (automatic && last?.inFlight && last.cursor === cursor) return true;
    know(c.state, stream);
    return this.sendResume(c,stream,cursor);
  }
  private sendResume(c: Connection, stream: string, cursor: bigint) {
    const requests = c.requests; // belongs to this term even if the writer synchronously invalidates it
    if (!this.send(K.Resume, {stream, cursor})) return false;
    requests.set(stream, {cursor, inFlight:true}); // failed attempts neither reserve a cursor nor retire an accepted request
    return true;
  }
  needFull(m: Pick<DeliveryMeta,"key"|"msg"|"version"|"group"|"target"|"stream">) {
    const {key, msg, version, group, target, stream} = m; return this.send(K.NeedFull, {key, msg, version, group, target, stream});
  }
  applied(stream: string) {
    const c = this.current, cursor = this.cursor(stream);
    return !!c && !!stream && cursor > (c.state.floors.get(stream) ?? 0n) && this.send(K.Applied, {stream, cursor});
  }
  readySent(epoch: bigint) { return this.recovery?.epoch === epoch && this.recovery.sent === true; }
  ready(epoch: bigint, cursor: bigint) {
    const r = this.recovery;
    if (!r || r.broken || r.pending || this.current?.chunkBarriers || !r.boundary || !this.role().candidate || r.epoch !== epoch || r.cursor !== cursor) return false;
    // relay 只认最近一次追平边界上的 Ready：每个证实的边界上发一次，旧边界上发过的不算数。
    if (!r.answered) r.answered = this.send(K.Ready, {cursor});
    if (r.answered) r.sent = true;
    return r.answered;
  }
  attach(identity: DeliveryIdentity, room: string, welcome: Welcome) {
    const seat = Object.freeze({...identity, room, slot: welcome.slot});
    const p = this.previous;
    const same = p?.seat.incarnation === seat.incarnation && p.seat.room === room && p.seat.slot === seat.slot;
    const state = same ? p.state : {cursors: new Map<string,bigint>(), floors: new Map<string,bigint>(), versions: new Map<string,Baseline>()};
    if (!same && this.opts.loadCursors) {
      for (const [s,n] of this.opts.loadCursors(seat)) { checkCounter(n); limit(state.cursors,s); state.cursors.set(s,n); }
    }
    // A new slot/generation, changed authorization or a new producer cannot inherit delta baselines.
    state.versions = new Map();
    if (this.current) this.abandon(this.current); // 连接层总是先 detach；没有的话旧连接的帧不该排到新连接后面
    const c: Connection = {seat, state, requests: new Map(), chunkBarriers: 0, unacked: same ? p.unacked : new Map()};
    this.previous = this.current = c;
    this.announce(c);
  }
  // 向 relay 报告本席从哪里续读：先发现（列出本席有权读的流），再对每条已知的流从本地可信游标 Resume，最后补发
  // 还没被确认的应用确认。新连接和“同一连接上确认进入新任期”走同一条路径；排在接收队列里，所以先到的帧应用完
  // 之后才报告。term 是触发它的那个任期：轮到它时任期又变了就不发，由更新的那一次负责；连接已经断开也不发。
  private announce(c: Connection, term?: AbortController) {
    this.enqueue(c, 0, async () => {
      if (this.current !== c || (term && term !== this.term)) return;
      this.send(K.Resume, {stream: "", cursor: 0n}); // discovery, NOT a seat stream or an applied cursor
      for (const s of c.state.cursors.keys()) if (s !== "") this.resumeLocal(s, true);
      for (const s of c.unacked.keys()) this.applied(s);
    });
  }
  /**
   * 新房主已就绪（HostChanged / HostResumed），本席是成员。换主期间 relay 的任期先变，本席还带着旧任期发出的
   * Resume 和 Applied 会被按 stale 拒收，relay 那边这条流停在追赶状态、不再下发实时事件；roleControl 又清掉了
   * 在途请求的记录。所以确认新任期后重新发现并续读，否则这条流要等到重连才恢复。
   * 新房主自己不做：它的玩法状态刚从检查点和权威尾部重建，不能再按成员身份重放一遍席位流。
   */
  termConfirmed() {
    const c = this.current, role = this.role();
    if (c && !role.host && !role.candidate) this.announce(c, this.term);
  }
  /**
   * 连接结束。
   * deliver 为 true（对端关闭、网络断开、房间关闭等）：这条连接上已经收到的帧仍按到达顺序交给玩法。回执不会重发，
   * 跟着连接丢掉应用就永远收不到。任期此时已中止，回调拿到的 signal 是中止的，不上行；应用确认记在 unacked 里，
   * 同一席位重连后由 announce 补发。返回这些帧交付完的时刻，连接层等到它再向应用报告断开和重连；没有收到而
   * 未交付的帧返回 undefined。正在应用的那一帧也要等：它后面的帧排在它之后。
   * deliver 为 false（接收队列溢出、应用关闭客户端）：还没开始应用的帧丢弃。前者是玩法处理不过来，继续交付
   * 没有意义，Event 由重连后的续读补回；后者是应用不要了。
   */
  detach(deliver: boolean): Promise<void> | undefined {
    const c = this.current;
    this.current = undefined; this.roleControl();
    if (!c) return;
    if (!deliver) { this.abandon(c); return; }
    // 发现与续读这类内部项大小为 0，不是收到的帧：只剩它们时不用等。
    if (!(this.active?.size || this.queue.some(job => job.size > 0))) return;
    // 在这条连接的帧后面排一个空项，轮到它时前面的都交付完了。它不占队列额度：队列满着也要排得进去。
    return new Promise(resolve => { c.drained = resolve; this.queue.push({c, size: 0, run: async () => resolve()}); });
  }
  // 这条连接上还没开始应用的帧不再交给玩法：现在就让出队列额度（重连后的发现与续读才排得进来），等着它们
  // 交付完的断线处理立即继续。正在应用的那一帧照常跑完。
  private abandon(c: Connection) {
    c.abandoned = true;
    this.queue = this.queue.filter(job => { if (job.c === c) this.release(job); return job.c !== c; });
    c.drained?.();
  }
  /** 应用关闭客户端：断线后还在交付的帧到此为止。 */
  discard() {
    const c = this.current ?? this.previous;
    if (c) this.abandon(c);
  }
  roleControl() {
    this.term.abort(); this.term = new AbortController(); this.endRecovery(); this.latest.clear();
    if (this.current) { this.current.state.versions = new Map(); this.current.requests = new Map(); }
  }
  beginRecovery(epoch: bigint) { this.roleControl(); this.recovery = {epoch, life: new AbortController(), pending: 0}; }
  endRecovery() { this.recovery?.life.abort(); this.recovery = undefined; }
  private error(e: unknown, m?: DeliveryMessage) {
    const err = this.lastError = e instanceof Error ? e : new Error(String(e));
    this.opts.onError?.(err, m);
  }
  // boundary 为 false 只用于 Latest / Delta / Transient：它们不隔断前面排着的 Latest 被新值替换。
  // recovery 为 true 的是候选恢复用的帧，帧数单独封顶：普通成员没有这类帧，它的实时流上限不变。
  private enqueue(c: Connection, size: number, run: () => Promise<void>, m?: DeliveryMessage, boundary = true, recovery = false): Job {
    const frames = this.queue.length + (this.active ? 1 : 0) - this.recovering;
    const full = recovery ? this.recovering >= MAX_RECOVERY_FRAMES : frames >= MAX_QUEUE_FRAMES;
    if (full || this.bytes + size > MAX_QUEUE_BYTES) throw new DeliveryBacklogError();
    const job: Job = {c, size, m, run, recovery};
    this.queue.push(job); this.bytes += size; if (recovery) this.recovering++;
    if (boundary) this.latest.clear();
    if (!this.draining) { this.draining = true; void Promise.resolve().then(() => this.drain()); }
    return job;
  }
  private async drain() {
    for (let job = this.queue.shift(); job; job = this.queue.shift()) {
      this.active = job;
      if (job.key !== undefined && this.latest.get(job.key) === job) this.latest.delete(job.key); // 开始应用后不能再替换
      try { if (!job.c.abandoned) await job.run(); }
      catch (e) { try { this.error(e,job.m); } catch { /* an error observer cannot poison the subsequent queue */ } }
      this.release(job); this.active = undefined;
    }
    this.draining = false;
  }
  // 一项离开队列（应用完或被丢弃）：让出它占的额度。
  private release(job: Job) { this.bytes -= job.size; if (job.recovery) this.recovering--; }
  beginChunks() { if (this.current) this.current.chunkBarriers++; }
  // Shares exactly the same ordered gameplay queue as subsequent Events, receipts and Ready boundaries.
  receiveChunks(chunks: CompletedChunks, invalid: (e: Error) => void) {
    const c = this.current, r = this.recovery, term = this.term, epoch = this.role().epoch;
    if (!c) throw new RelayProtocolError("chunk outside DL1");
    if (r && chunks.kind === K.Checkpoint) r.boundary = false;
    this.enqueue(c,chunks.size,async () => {
      try {
        let m: DeliveryMessage;
        try { m = await chunks.verify(); } catch (e) { if (this.current === c) invalid(e as Error); return; }
        // 与不分片的帧一样，按收齐那一刻的任期判断是否过期；之后才换的任期不让它作废（见 receive）。
        if (c.abandoned || (m.meta.epoch ?? 0n) !== epoch || m.meta.generation !== c.seat.generation) return;
        try { checkDownlink(m); } catch (e) { invalid(e as Error); return; }
        await this.apply(c,r,m,term.signal);
      } finally { c.chunkBarriers--; }
    }, undefined, true, !!r && chunks.kind === K.Checkpoint);
  }
  receive(m: DeliveryMessage, size: number) {
    const c = this.current, r = this.recovery;
    if (!c || ![K.Intent,K.Event,K.Latest,K.Delta,K.Transient,K.Checkpoint,K.Receipt,K.NeedFull].includes(m.kind)) {
      throw new RelayProtocolError("unexpected DL1 downlink kind");
    }
    if (m.meta.generation !== c.seat.generation || (m.meta.epoch ?? 0n) !== this.role().epoch) return;
    checkDownlink(m);
    // Remember owed streams even if another application blocks this frame until after disconnect.
    if (m.kind === K.Event && !r) know(c.state, m.meta.stream ?? "");
    // 帧属于到达时的任期。排队期间角色变了，它仍按到达顺序交给玩法（回执不会重发，丢了应用就永远收不到；
    // 已提交的事件与任期无关），只是拿到的 signal 已中止：apply 不再替结束的任期上行，进度由排在后面的
    // 新任期续读（announce）统一报告。属于已结束候选期的检查点和权威尾部在 apply 里按 recovery 身份丢弃。
    const term = this.term;
    const barrier = r && (m.kind === K.Checkpoint || m.kind === K.Event);
    // 同一个状态的新完整值到了，而旧值还排着没开始应用：原位换成新值（允许跳版本，不倒退）。只在队尾没有被
    // Event 等边界隔开的区间里找，旧值之后的事件不会因此先于它依赖的状态。新值的前置游标（after）比旧值高时不换：
    // 旧值此刻可能已经可以应用，新值还不行。
    const key = m.kind === K.Latest ? stateKey(m.meta) : undefined;
    if (m.kind === K.Delta) this.latest.delete(stateKey(m.meta));
    const waiting = key === undefined ? undefined : this.latest.get(key);
    if (waiting && (waiting.m!.meta.version ?? 0n) < (m.meta.version ?? 0n) && (m.meta.after ?? 0n) <= (waiting.m!.meta.after ?? 0n)) {
      if (this.bytes - waiting.size + size > MAX_QUEUE_BYTES) throw new DeliveryBacklogError();
      this.bytes += size - waiting.size; waiting.size = size; waiting.m = m;
      return;
    }
    const job = this.enqueue(c, size, async () => {
      try { await this.apply(c,r,job.m!,term.signal); }
      finally { if (barrier) r.pending--; }
    }, m, m.kind !== K.Latest && m.kind !== K.Delta && m.kind !== K.Transient, !!barrier);
    if (barrier) r.pending++;
    if (key !== undefined) { job.key = key; this.latest.set(key,job); } // 没换成的也以最新排进来的一份为准
  }
  private async call(handler: DeliveryHandler | undefined, m: DeliveryMessage, signal: AbortSignal) {
    if (!handler) throw new Error(`relay: DL1 ${K[m.kind]} needs a gameplay handler`);
    if (await handler(m,signal) === false) throw new Error(`relay: DL1 ${K[m.kind]} was not applied`);
  }
  private async apply(c: Connection, r: Recovery | undefined, m: DeliveryMessage, signal: AbortSignal) {
    const {stream = "", cursor = 0n, version = 0n, base = 0n} = m.meta;
    // live 为 false：这一帧到达之后角色变过，它的任期已经结束。照常更新本地进度、交给玩法，但不发 Resume /
    // NeedFull / Applied，也不动新任期的在途请求记录。
    const live = !signal.aborted;
    const requested = live ? c.requests.get(stream) : undefined;
    const gap = () => { if (live && requested?.cursor !== resumeCursor(c.state,stream)) this.resume(stream); };
    switch (m.kind) {
      case K.Checkpoint:
        if (!r || r !== this.recovery) return;
        r.cursor = undefined; r.stream = stream; r.boundary = r.answered = r.sent = false;
        try {
          await this.call(this.opts.restoreCheckpoint,m,r.life.signal);
          if (!r.life.signal.aborted) { c.state.versions = new Map(); r.cursor = cursor; r.broken = false; }
        } catch (e) { r.broken = true; throw e; }
        return;
      case K.Event: {
        if (r && r === this.recovery && r.stream === stream) {
          if (r.broken || r.cursor === undefined) throw new Error("relay: DL1 recovery lacks a verified checkpoint");
          if (cursor <= r.cursor) return;
          r.boundary = false;
          if (cursor !== r.cursor + 1n) {
            if (requested?.cursor !== r.cursor) this.sendResume(c,stream,r.cursor);
            throw new Error("relay: DL1 recovery tail is not contiguous");
          }
          try { await this.call(this.opts.replayHostEvent,m,r.life.signal); if (!r.life.signal.aborted) r.cursor = cursor; }
          catch (e) { r.broken = true; throw e; }
          return;
        }
        if (r && r !== this.recovery) return;
        if (cursor <= (c.state.floors.get(stream) ?? 0n)) return; // ended subscription; not an ACK
        const seen = resumeCursor(c.state,stream);
        know(c.state, stream);
        if (cursor > seen + 1n) { gap(); return; }
        if (cursor > seen) {
          try { await this.call(this.opts.applyEvent,m,signal); }
          catch (e) { if (requested) requested.inFlight = false; throw e; } // permit a new hint, not a gap replay loop
          c.state.cursors.set(stream,cursor); // even if the socket died during application: never apply twice
        }
        c.unacked.set(stream, c.state.cursors.get(stream) ?? 0n);
        if (!signal.aborted) this.applied(stream);
        return;
      }
      case K.Latest: case K.Delta: {
        const key = stateKey(m.meta);
        const versions = c.state.versions, seen = versions.get(key)?.version;
        const scope = {version, stream, group:m.meta.group, key:m.meta.key ?? ""};
        if (seen !== undefined && version <= seen) return;
        if ((m.meta.after ?? 0n) > this.cursor(stream)) { gap(); if (live) this.needFull(m.meta); return; }
        if (m.kind === K.Delta && seen !== base) { if (live) this.needFull(m.meta); return; }
        limit(versions,key);
        try { await this.call(this.opts.applyState,m,signal); if (!signal.aborted) versions.set(key,scope); }
        catch (e) { if (!signal.aborted) this.needFull(m.meta); throw e; }
        return;
      }
      case K.Receipt: {
        if (m.meta.code === "resume_required") {
          if (live) this.resumeLocal(stream, true); // discovery ignores the advertised watermark
          else know(c.state, stream);
        } else if (m.meta.code === "resume_page" && stream && cursor > 0n) {
          if (r && r === this.recovery && r.stream === stream) {
            // 候选的权威尾部分页下发。这条流的进度是恢复游标，不在席位游标里：检查点校验通过、尾部连续应用到
            // 本页末序，才从恢复游标取下一页；同一点只问一次。没到页末（缺口、回放失败）不翻页。
            if (!r.broken && r.cursor === cursor) { if (!(requested?.inFlight && requested.cursor === cursor)) this.sendResume(c,stream,cursor); }
            else if (requested) requested.inFlight = false;
          } else if (resumeCursor(c.state,stream) >= cursor) { if (live) this.resumeLocal(stream, true); }
          else if (requested) requested.inFlight = false; // page ended without reaching its boundary; wait for a new hint
        }
        if (m.meta.code === "reset") {
          for (const [k,b] of c.state.versions) {
            if ((!stream || b.stream === stream) && (!m.meta.group || b.group === m.meta.group) &&
                (!m.meta.key || b.key === m.meta.key)) c.state.versions.delete(k);
          }
          if (stream && !m.meta.key && cursor > (c.state.floors.get(stream) ?? 0n)) {
            limit(c.state.floors,stream); c.state.floors.set(stream,cursor);
            if (requested && requested.cursor < cursor) this.resume(stream);
          }
        }
        if (m.meta.code === "applied" && (c.unacked.get(stream) ?? cursor + 1n) <= cursor) c.unacked.delete(stream);
        // 恢复流上的 gap 是 relay 对游标越界的 Resume 的回答：它没有重放，此前给出的追平边界照旧有效，也不会
        // 再发 caught_up，所以不动 r.boundary。
        if (m.meta.code === "gap") { if (live) c.requests.delete(stream); this.error(new Error(`relay: DL1 history gap on ${stream}`),m); }
        if (m.meta.code === "caught_up") {
          // A terminal boundary below a newer request's start cannot settle that request.
          if (requested && requested.cursor <= cursor) requested.inFlight = false;
          if (r && r.stream === stream) {
            r.boundary = !r.broken && r.cursor === cursor;
            if (!r.boundary) throw new Error("relay: DL1 recovery boundary not applied");
            // 边界可能是重新给的（候选的 Resume 让 relay 重放过），此前发的 Ready 这时已被 not_ready 拒绝：
            // 在这个边界上要能再发一次。
            r.answered = false;
          } else if (cursor > resumeCursor(c.state,stream)) { gap(); throw new Error("relay: DL1 catch-up boundary not applied"); }
          if (requested && requested.cursor <= cursor) c.requests.delete(stream);
        }
        await this.opts.onReceipt?.(m,signal); return;
      }
      case K.NeedFull: await this.call(this.opts.onNeedFull,m,signal); return;
      case K.Intent: await this.call(this.opts.onIntent,m,signal); return;
      case K.Transient: await this.opts.onTransient?.(m,signal); return;
    }
  }
}
