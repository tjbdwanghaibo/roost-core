import { decodeDelivery, encodeDelivery, DeliveryKind as K, type DeliveryMessage, type DeliveryMeta } from "./delivery-codec.js";
import type { EventRequest, RelayDelivery, StateRequest } from "./delivery.js";

export interface DeliveryOutboxOptions {
  /** Defaults: 128 queued frames, 4 MiB of DL1 data and 128 unsettled business IDs. */
  maxFrames?: number;
  /** Encoded DL1 header/metadata (before epoch/generation) plus body; includes the writing head. */
  maxBytes?: number;
  maxRequests?: number;
  /** 0 (default): call flush() from your game tick. Otherwise one deadline from the FIRST sample. */
  intervalMs?: number;
}

type Writer = Pick<RelayDelivery, "publishLatest"|"publishDelta"|"commitEvent"|"submitIntent"|"setGroup">;
interface Entry { message: DeliveryMessage; size: number }
const empty = new Uint8Array(0);

/** Optional, bounded publisher for ONE captured connection/term. Construct with `const d = client.delivery;
 * if (!d) throw Error('DL1 required'); const q = new DeliveryOutbox(d, {intervalMs: 16});`.
 * Use one queue for ordered gameplay publications, including group changes; flush before unrelated
 * direct writes if their order matters. For an external revocation, abandon the old scope, don't
 * flush private samples under a fresh grant. An accepted enqueue isn't a write, and a write isn't a commit.
 * Keep original IDs/commands in a game ledger for reconciliation across reconnect/process loss. */
export class DeliveryOutbox {
  private readonly items: Entry[] = [];
  private readonly requests = new Map<string, boolean>(); // false: not attempted (cannot settle yet)
  private readonly maxFrames: number;
  private readonly maxBytes: number;
  private readonly maxRequests: number;
  private readonly interval: number;
  private used = 0;
  private stopped = false;
  private writing = false;
  private fault?: Error;
  private timer?: ReturnType<typeof setTimeout>;

  constructor(private readonly handle: Writer, o: DeliveryOutboxOptions = {}) {
    const limit = (n: number) => { if (!Number.isSafeInteger(n) || n < 1) throw new RangeError("invalid DL1 outbox limit"); return n; };
    this.maxFrames = limit(o.maxFrames ?? 128); this.maxBytes = limit(o.maxBytes ?? 4*1024*1024);
    this.maxRequests = limit(o.maxRequests ?? 128); this.interval = o.intervalMs ?? 0;
    if (!Number.isInteger(this.interval) || this.interval < 0 || this.interval > 0x7fffffff) throw new RangeError("invalid DL1 outbox clock");
  }
  get pendingFrames() { return this.items.length; }
  get pendingBytes() { return this.used; }
  get unsettledRequests() { return this.requests.size; }
  /** Also reports timer-driven failures. Neither flush nor the clock retries a failed head. */
  get failure() { return this.fault; }
  /** Original ID of the uncertain head, if it is a business request. */
  get failedRequest() { return this.fault ? this.items[0]?.message.meta.request : undefined; }

  private arm() {
    if (this.interval && this.items.length && !this.stopped && !this.fault && this.timer === undefined) {
      this.timer = setTimeout(() => { this.timer = undefined; this.flush(); }, this.interval);
    }
  }
  private stopTimer() { if (this.timer !== undefined) { clearTimeout(this.timer); this.timer = undefined; } }
  private remove(i: number) { this.used -= this.items[i].size; this.items.splice(i, 1); }

  private push(kind: K, meta: DeliveryMeta, body: Uint8Array): boolean {
    if (this.stopped || this.writing || this.fault || body.byteLength > this.maxBytes) return false;
    const header = encodeDelivery({kind,meta,body:empty}); // validate/count before copying a potentially large body
    const size = header.length + body.byteLength;
    if (size > this.maxBytes) return false;
    let replace = -1;
    if (kind === K.Latest) for (let i = this.items.length-1; i>=0; i--) {
      const p = this.items[i].message, a = p.meta;
      if (p.kind !== K.Latest) break;
      if ((a.stream ?? "") !== (meta.stream ?? "") || (a.msg ?? 0) !== (meta.msg ?? 0) || a.key !== meta.key) continue;
      if ((a.target ?? 0) !== (meta.target ?? 0) || (a.group ?? "") !== (meta.group ?? "")) break;
      if (meta.version! <= a.version!) return true;
      if ((a.after ?? 0n) === (meta.after ?? 0n)) replace = i;
      break;
    }
    if (replace < 0 && this.items.length >= this.maxFrames || size > this.maxBytes - this.used + (replace < 0 ? 0 : this.items[replace].size)) return false;
    if (meta.request && (this.requests.has(meta.request) || this.requests.size >= this.maxRequests)) return false;
    const owned = decodeDelivery(header); // own and canonicalize all metadata (including slots arrays)
    owned.body = new Uint8Array(body); // Buffer.slice() would alias a Node Buffer
    if (replace >= 0) this.remove(replace); // retain sample order among surviving frames
    this.items.push({message: owned, size}); this.used += size;
    if (owned.meta.request) this.requests.set(owned.meta.request, false);
    this.arm(); return true;
  }
  /** false: not admitted (full, paused, duplicate request, etc.). Bad metadata throws. */
  publishLatest({msg,key,stream,target,group,version,after}: StateRequest, body: Uint8Array) {
    if (!key || !version) throw new RangeError("DL1 latest requires key/version");
    return this.push(K.Latest,{msg,key,stream,target,group,version,after},body);
  }
  publishDelta({msg,key,stream,target,group,version,after,base}: StateRequest & {base: bigint}, body: Uint8Array) {
    if (!key || !version || base >= version) throw new RangeError("invalid DL1 delta key/version/base");
    return this.push(K.Delta,{msg,key,stream,target,group,version,after,base},body);
  }
  commitEvent({request,msg,stream,target,group,ref,from}: EventRequest, body: Uint8Array) {
    if (!request || !!from !== !!ref) throw new RangeError("invalid DL1 event identity");
    return this.push(K.Event,{request,msg,stream,target,group,ref,from},body);
  }
  submitIntent(request: string, msg: number, body: Uint8Array) {
    if (!request) throw new RangeError("DL1 intent requires request ID");
    return this.push(K.Intent,{request,msg},body);
  }
  setGroup(group: string, slots: number[]) {
    if (!group) throw new RangeError("DL1 group requires name");
    return this.push(K.Group,{group,slots},empty);
  }
  private send({kind,meta:m,body}: DeliveryMessage): boolean {
    // Do not look up client.delivery here. The captured handle fences reconnect, epoch and role.
    switch(kind) {
      case K.Latest: return this.handle.publishLatest({...m,key:m.key!,msg:m.msg ?? 0,version:m.version!},body);
      case K.Delta: return this.handle.publishDelta({...m,key:m.key!,msg:m.msg ?? 0,version:m.version!,base:m.base ?? 0n},body);
      case K.Event: return this.handle.commitEvent({...m,request:m.request!,msg:m.msg ?? 0},body);
      case K.Intent: return this.handle.submitIntent(m.request!,m.msg ?? 0,body);
      case K.Group: return this.handle.setGroup(m.group!,m.slots ?? []);
      default: throw new Error("unexpected DL1 outbox kind");
    }
  }
  /** Synchronous transport acceptance only. On false/throw, retain and freeze the head AND suffix. */
  flush(): boolean {
    this.stopTimer();
    if (this.stopped || this.writing || this.fault) return false;
    this.writing = true;
    try {
      while (this.items.length) {
        const m = this.items[0].message;
        if (m.meta.request) this.requests.set(m.meta.request,true);
        if (!this.send(m)) throw new Error("DL1 outbox writer refused or handle expired");
        this.remove(0);
      }
      return true;
    } catch(e) { this.fault = e instanceof Error ? e : new Error(String(e)); return false; }
    finally { this.writing = false; }
  }
  /** Explicitly retry identical data/ID on this SAME handle. Reconcile an unknown result first. */
  retry(): boolean { if (this.writing) return false; this.fault=undefined; return this.flush(); }
  /** Call only for a verified terminal result in this seat/room, NOT an admitted intent, local
   * write or timeout. A terminal result for the uncertain head unblocks the untouched suffix. */
  settle(request: string): boolean {
    if (this.writing || !this.requests.get(request)) return false;
    this.requests.delete(request);
    if (this.fault && this.items[0]?.message.meta.request === request) { this.remove(0); this.fault=undefined; this.arm(); }
    return true;
  }
  /** Explicitly discard local scheduling, NOT business obligations or a cancellation at Relay. */
  close() {
    if (this.writing) throw new Error("cannot close DL1 outbox during writer callback");
    this.stopTimer(); this.stopped=true; this.items.length=0; this.used=0; this.requests.clear();
  }
}
