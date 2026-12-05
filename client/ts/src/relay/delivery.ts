import { RelayProtocolError, type Welcome } from "./codec.js";
import { DeliveryKind as K, type DeliveryMessage, type DeliveryMeta } from "./delivery-codec.js";
import type { CompletedChunks } from "./delivery-chunks.js";
import type { DeliveryIdentity, DeliveryPolicy } from "./lobby.js";

export interface DeliverySeat extends DeliveryIdentity { readonly room: string; readonly slot: number }
/** Return only after the gameplay change AND its cursor/version are applied. A rejection is not an ACK.
 * Do not emit new requests from an invalidated async callback: check signal.aborted first. */
export type DeliveryHandler = (message: DeliveryMessage, signal: AbortSignal) => void | boolean | Promise<void | boolean>;
export interface DeliveryOptions {
  policy: DeliveryPolicy;
  /** Maximum reassembled DL1 envelope; hard limit 384 KiB. Checkpoints also obey snapshotMaxBytes. */
  maxBaselineBytes?: number;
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
interface Connection { seat: DeliverySeat; state: SeatState; requests: Map<string,ResumeRequest>; chunkBarriers: number }
interface Recovery { epoch: bigint; stream?: string; cursor?: bigint; life: AbortController; broken?: boolean; boundary?: boolean; sent?: boolean; pending: number }
interface Role { epoch: bigint; host: boolean; candidate: boolean; changing: boolean }
const empty = new Uint8Array(0);
const MAX_KEYS = 4096;
function checkCounter(n: bigint) {
  if (typeof n !== "bigint" || n < 0n || n > 0xffffffffffffffffn) throw new RelayProtocolError("invalid DL1 cursor");
}
function limit<K,V>(m: Map<K,V>, k: K) {
  if (m.size >= MAX_KEYS && !m.has(k)) throw new RelayProtocolError("DL1 local state limit reached");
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
  private tail: Promise<void> = Promise.resolve();
  private pending = 0;
  private bytes = 0;
  lastError: Error | undefined;
  constructor(private readonly opts: DeliveryOptions, private readonly role: () => Role,
    private readonly write: (m: DeliveryMessage) => boolean) {}

  handle(): RelayDelivery | undefined {
    const c = this.current, term = this.term, self = this;
    if (!c) return undefined;
    const live = () => this.current === c && this.term === term;
    return {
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
  }
  get termSignal() { return this.term.signal; }
  get seat() { return this.current?.seat; }
  get recoveredCursor() { return this.recovery?.broken ? undefined : this.recovery?.cursor; }
  cursor(stream: string) { return (this.current ?? this.previous)?.state.cursors.get(stream) ?? 0n; }
  private send(kind: K, meta: DeliveryMeta, body: Uint8Array = empty): boolean {
    const c = this.current;
    if (!c) return false;
    return this.write({kind, meta: {...meta, epoch: this.role().epoch, generation: c.seat.generation}, body});
  }
  private writer() { const r = this.role(); return !!this.current && r.host && !r.candidate && !r.changing; }
  submitIntent(request: string, msg: number, body: Uint8Array) {
    const r = this.role(); return !r.host && !r.candidate && !r.changing && this.send(K.Intent, {request, msg}, body);
  }
  commitEvent(m: EventRequest, body: Uint8Array) {
    const {request, msg, stream, ref, from, target, group} = m;
    return this.writer() && this.send(K.Event, {request, msg, stream, ref, from, target, group}, body);
  }
  publishLatest(m: StateRequest, body: Uint8Array) {
    const {key, msg, version, after, stream, group, target} = m;
    return !this.role().candidate && !this.role().changing && this.send(K.Latest, {key, msg, version, after, stream, group, target}, body);
  }
  publishDelta(m: StateRequest & {base: bigint}, body: Uint8Array) {
    const {key, msg, version, base, after, stream, group, target} = m;
    return !this.role().candidate && !this.role().changing && this.send(K.Delta, {key, msg, version, base, after, stream, group, target}, body);
  }
  emitTransient(m: DeliveryAudience & {msg: number; ttl: number}, body: Uint8Array) {
    const {msg, ttl, group, target} = m; return !this.role().candidate && !this.role().changing && this.send(K.Transient, {msg, ttl, group, target}, body);
  }
  setGroup(group: string, slots: number[]) { return this.writer() && this.send(K.Group, {group, slots}); }
  checkpoint(cursor: bigint, body: Uint8Array, stream?: string) { return this.writer() && this.send(K.Checkpoint, {cursor, stream}, body); }
  rejectIntent(from: number, ref: string) { return this.writer() && this.send(K.RejectIntent, {from, ref}); }
  query(request: string) { return this.send(K.Query, {request}); }
  resume(stream: string) { return this.resumeLocal(stream, false); }
  private resumeLocal(stream: string, automatic: boolean) {
    const c = this.current; if (!c) return false;
    const cursor = resumeCursor(c.state,stream), last = c.requests.get(stream);
    if (automatic && last?.inFlight && last.cursor === cursor) return true;
    limit(c.state.cursors, stream); if (!c.state.cursors.has(stream)) c.state.cursors.set(stream,0n);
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
    if (!r.sent) r.sent = this.send(K.Ready, {cursor});
    return r.sent;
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
    const c: Connection = {seat, state, requests: new Map(), chunkBarriers: 0};
    this.previous = this.current = c;
    this.enqueue(c, 0, async () => {
      this.send(K.Resume, {stream: "", cursor: 0n}); // discovery, NOT a seat stream or an applied cursor
      for (const s of state.cursors.keys()) if (s !== "") this.resumeLocal(s, true);
    });
  }
  detach() { this.current = undefined; this.roleControl(); }
  roleControl() {
    this.term.abort(); this.term = new AbortController(); this.endRecovery();
    if (this.current) { this.current.state.versions = new Map(); this.current.requests = new Map(); }
  }
  beginRecovery(epoch: bigint) { this.roleControl(); this.recovery = {epoch, life: new AbortController(), pending: 0}; }
  endRecovery() { this.recovery?.life.abort(); this.recovery = undefined; }
  private error(e: unknown, m?: DeliveryMessage) {
    const err = this.lastError = e instanceof Error ? e : new Error(String(e));
    this.opts.onError?.(err, m);
  }
  private enqueue(c: Connection, size: number, job: () => Promise<void>, m?: DeliveryMessage) {
    if (this.pending >= 1024 || this.bytes + size > 16 * 1024 * 1024) throw new RelayProtocolError("DL1 application queue exhausted");
    this.pending++; this.bytes += size;
    this.tail = this.tail.then(async () => {
      try { if (this.current === c) await job(); }
      catch (e) { this.error(e,m); }
      finally { this.pending--; this.bytes -= size; }
    }).catch(() => {}); // an error observer cannot poison the subsequent queue
  }
  beginChunks() { if (this.current) this.current.chunkBarriers++; }
  // Shares exactly the same ordered gameplay queue as subsequent Events, receipts and Ready boundaries.
  receiveChunks(chunks: CompletedChunks, invalid: (e: Error) => void) {
    const c = this.current, r = this.recovery, term = this.term;
    if (!c) throw new RelayProtocolError("chunk outside DL1");
    if (r && chunks.kind === K.Checkpoint) r.boundary = false;
    this.enqueue(c,chunks.size,async () => {
      try {
        let m: DeliveryMessage;
        try { m = await chunks.verify(); } catch (e) { if (this.current === c) invalid(e as Error); return; }
        if (this.current !== c || term !== this.term || (m.meta.epoch ?? 0n) !== this.role().epoch || m.meta.generation !== c.seat.generation) return;
        await this.apply(c,r,m,term.signal);
      } finally { c.chunkBarriers--; }
    });
  }
  receive(m: DeliveryMessage, size: number) {
    const c = this.current, r = this.recovery;
    if (!c || ![K.Intent,K.Event,K.Latest,K.Delta,K.Transient,K.Checkpoint,K.Receipt,K.NeedFull].includes(m.kind)) {
      throw new RelayProtocolError("unexpected DL1 downlink kind");
    }
    if (m.meta.generation !== c.seat.generation || (m.meta.epoch ?? 0n) !== this.role().epoch) return;
    // Remember owed streams even if another application blocks this frame until after disconnect.
    if (m.kind === K.Event && !r) { const s = m.meta.stream ?? ""; limit(c.state.cursors,s); if (!c.state.cursors.has(s)) c.state.cursors.set(s,0n); }
    const term = this.term;
    const barrier = r && (m.kind === K.Checkpoint || m.kind === K.Event);
    if (barrier) r.pending++;
    this.enqueue(c, size, async () => {
      if (this.term !== term) {
        if (m.kind === K.Event && !r) this.resume(m.meta.stream ?? "");
        return;
      }
      try { await this.apply(c,r,m,term.signal); }
      finally { if (barrier) r.pending--; }
    }, m);
  }
  private async call(handler: DeliveryHandler | undefined, m: DeliveryMessage, signal: AbortSignal) {
    if (!handler) throw new Error(`relay: DL1 ${K[m.kind]} needs a gameplay handler`);
    if (await handler(m,signal) === false) throw new Error(`relay: DL1 ${K[m.kind]} was not applied`);
  }
  private async apply(c: Connection, r: Recovery | undefined, m: DeliveryMessage, signal: AbortSignal) {
    const {stream = "", cursor = 0n, version = 0n, base = 0n} = m.meta;
    const requested = c.requests.get(stream);
    const gap = () => { if (requested?.cursor !== resumeCursor(c.state,stream)) this.resume(stream); };
    switch (m.kind) {
      case K.Checkpoint:
        if (!r || r !== this.recovery) return;
        r.cursor = undefined; r.stream = stream; r.boundary = r.sent = false;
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
        if (cursor === 0n) throw new RelayProtocolError("DL1 event without a recipient cursor");
        if (cursor <= (c.state.floors.get(stream) ?? 0n)) return; // ended subscription; not an ACK
        const seen = resumeCursor(c.state,stream);
        limit(c.state.cursors,stream); if (!c.state.cursors.has(stream)) c.state.cursors.set(stream,0n);
        if (cursor > seen + 1n) { gap(); return; }
        if (cursor > seen) {
          try { await this.call(this.opts.applyEvent,m,signal); }
          catch (e) { if (requested) requested.inFlight = false; throw e; } // permit a new hint, not a gap replay loop
          c.state.cursors.set(stream,cursor); // even if the socket died during application: never apply twice
        }
        if (!signal.aborted) this.applied(stream);
        return;
      }
      case K.Latest: case K.Delta: {
        if (!m.meta.key || !version) throw new RelayProtocolError("DL1 state without key/version");
        const key = JSON.stringify([String(m.meta.epoch ?? 0n), m.meta.from ?? 0, stream, m.meta.key, m.meta.msg ?? 0, m.meta.group ?? "", m.meta.target ?? 0]);
        const versions = c.state.versions, seen = versions.get(key)?.version;
        const scope = {version, stream, group:m.meta.group, key:m.meta.key};
        if (seen !== undefined && version <= seen) return;
        if ((m.meta.after ?? 0n) > this.cursor(stream)) { gap(); this.needFull(m.meta); return; }
        if (m.kind === K.Delta && seen !== base) { this.needFull(m.meta); return; }
        limit(versions,key);
        try { await this.call(this.opts.applyState,m,signal); if (!signal.aborted) versions.set(key,scope); }
        catch (e) { if (!signal.aborted) this.needFull(m.meta); throw e; }
        return;
      }
      case K.Receipt: {
        if (m.meta.code === "resume_required") {
          if (!stream) throw new RelayProtocolError("resume_required missing stream");
          this.resumeLocal(stream, true); // discovery ignores the advertised watermark
        } else if (m.meta.code === "resume_page" && stream && cursor > 0n) {
          if (resumeCursor(c.state,stream) >= cursor) this.resumeLocal(stream, true);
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
        if (m.meta.code === "gap") { c.requests.delete(stream); if (r?.stream === stream) r.boundary = false; this.error(new Error(`relay: DL1 history gap on ${stream}`),m); }
        if (m.meta.code === "caught_up") {
          // A terminal boundary below a newer request's start cannot settle that request.
          if (requested && requested.cursor <= cursor) requested.inFlight = false;
          if (r && r.stream === stream) {
            r.boundary = !r.broken && r.cursor === cursor;
            if (!r.boundary) throw new Error("relay: DL1 recovery boundary not applied");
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
