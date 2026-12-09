// FC1 is a transport clock. The SDK orders cuts, not gameplay; calibration bytes remain opaque.
import { RejectCode, RelayOp as O, RelayProtocolError, type Rejected } from "./codec.js";
import type { FrameIdentity, FrameHz } from "./frame-policy.js";

export interface ClockCursor { readonly timeline: bigint; readonly cursor: bigint }
export interface ClockBegin {
  readonly timeline: bigint; readonly baseFrame: bigint; readonly hz: FrameHz; readonly nextOwnSeq: number;
  /** Most recent cursor requested on this socket, not a correlation ID. A new term or a newly available key can also cause Begin. */
  readonly lastRequest: ClockCursor;
}
export interface ClockInput { readonly slot: number; readonly seq: number; readonly msg: number; readonly body: Uint8Array }
export interface ClockFrame { readonly timeline: bigint; readonly frame: bigint; readonly inputs: readonly ClockInput[] }
export interface ClockCheckpoint {
  readonly timeline: bigint; readonly frame: bigint; readonly body: Uint8Array;
  /** Last cut delivered (or Begin.baseFrame). If later than frame, replay intervening cuts before using this world. */
  readonly receivedThrough: bigint;
}
export interface ClockProgress extends FrameIdentity {
  readonly timeline: bigint; readonly baseFrame: bigint; readonly receivedThrough: bigint;
  /** Relay reported that the requested history was unavailable. Wait for Begin + Key or request a known baseline. */
  readonly waitingForBaseline: boolean;
  /** Undefined while awaiting sync, with missing history, or if the uint32 sequence space ran out. */
  readonly nextOwnSeq?: number;
}

const U32 = 0xffffffff, U64 = 0xffffffffffffffffn;
// FC1 wire bounds from the relay, independent of the application's payload schema.
const INPUT_LIMIT = 1024, ITEM_LIMIT = 128, CUT_LIMIT = 16 * 1024, KEY_LIMIT = 64 * 1024;
const isU64 = (n: bigint) => typeof n === "bigint" && n >= 0n && n <= U64;
const isId = (n: number) => Number.isInteger(n) && n > 0 && n <= U32;
function invalid(message: string): never { throw new RelayProtocolError(`FC1: ${message}`); }
function view(p: Uint8Array): DataView { return new DataView(p.buffer, p.byteOffset, p.byteLength); }
function pair(t: bigint, n: bigint, bytes = 0): Uint8Array {
  const p = new Uint8Array(16 + bytes), v = view(p); v.setBigUint64(0, t); v.setBigUint64(8, n); return p;
}

export function clockOp(op: number): boolean { return op >= O.ClockBegin && op <= O.ClockKey || op >= O.ClockInput && op <= O.ClockSync; }

type Send = (op: number, bytes: Uint8Array) => boolean;
/** Per-socket state; a reconnect never implicitly claims the last received frame was applied. */
export class ClockSubscription {
  private lastRequest?: ClockCursor;
  private syncing = false;
  private waiting = false;
  private possibleRacingBegin = false;
  private lastKey?: bigint;
  private timeline = 0n;
  private base = 0n;
  private through = 0n;
  private seq?: number;
  constructor(readonly identity: FrameIdentity, private readonly maxPayload: number, private readonly maxKey: number) {}

  progress(): ClockProgress | undefined {
    if (!this.timeline) return undefined;
    return {...this.identity, timeline:this.timeline, baseFrame:this.base, receivedThrough:this.through, waitingForBaseline:this.waiting, nextOwnSeq:this.syncing || this.waiting ? undefined : this.seq};
  }
  sync(timeline: bigint, cursor: bigint, send: Send): boolean {
    if (!isU64(timeline) || !isU64(cursor) || (!timeline && cursor !== 0n)) invalid("invalid sync cursor");
    if (this.syncing) return false;
    this.lastRequest = {timeline,cursor}; this.syncing = true;
    if (send(O.ClockSync, pair(timeline,cursor))) return true;
    this.syncing = false; return false;
  }
  inspectBegin(p: Uint8Array): ClockBegin {
    if (!this.lastRequest || p.length !== 21) invalid("unexpected or malformed Begin");
    const v = view(p), timeline = v.getBigUint64(0), baseFrame = v.getBigUint64(8), hz = v.getUint8(16), nextOwnSeq = v.getUint32(17);
    if (!timeline || hz !== this.identity.frameHz || !nextOwnSeq) invalid("Begin does not match negotiated clock");
    // Do not require one Begin per sync: the room can start a new term or wake waiting seats from a checkpoint.
    // Those pushes can race an explicit sync; the wire has no request IDs. Outside those cases reject silent skips.
    if (this.timeline === timeline && !this.syncing && !this.waiting && !this.possibleRacingBegin) invalid("unsolicited same-timeline Begin");
    return {timeline, baseFrame, hz, nextOwnSeq, lastRequest:{...this.lastRequest}};
  }
  begin(p: Uint8Array): ClockBegin {
    const b = this.inspectBegin(p);
    this.possibleRacingBegin = this.syncing && (this.waiting || (this.timeline !== 0n && this.timeline !== b.timeline));
    this.lastKey = undefined;
    this.syncing = this.waiting = false;
    this.timeline = b.timeline; this.base = this.through = b.baseFrame; this.seq = b.nextOwnSeq < U32 ? b.nextOwnSeq : undefined;
    return b;
  }
  cut(p: Uint8Array): ClockFrame {
    if (!this.timeline || this.waiting || p.length < 18 || p.length > Math.min(CUT_LIMIT, this.maxPayload)) invalid("unexpected or malformed Cut");
    const v = view(p), timeline = v.getBigUint64(0), frame = v.getBigUint64(8), count = v.getUint16(16);
    if (timeline !== this.timeline || frame !== this.through + 1n) invalid("non-contiguous frame or wrong timeline");
    if (count > ITEM_LIMIT || 18 + 14 * count > p.length) invalid("invalid input count");
    let at = 18;
    const inputs: ClockInput[] = [];
    for (let i = 0; i < count; ++i) {
      if (at + 14 > p.length) invalid("truncated input header");
      const slot = v.getUint32(at), seq = v.getUint32(at+4), msg = v.getUint32(at+8), size = v.getUint16(at+12);
      at += 14;
      const prev = inputs[i-1];
      if (!slot || !seq || !msg || size > INPUT_LIMIT || at + size > p.length ||
          (prev && (slot < prev.slot || (slot === prev.slot && seq <= prev.seq)))) invalid("invalid or unordered input entry");
      inputs.push({slot,seq,msg,body:p.subarray(at,at+size)}); at += size;
    }
    if (at !== p.length) invalid("trailing Cut bytes");
    this.through = frame; return {timeline,frame,inputs};
  }
  key(p: Uint8Array): ClockCheckpoint {
    if (!this.timeline || this.waiting || p.length < 16 || p.length > this.maxPayload || p.length - 16 > KEY_LIMIT) invalid("unexpected or malformed Key");
    const v = view(p), timeline = v.getBigUint64(0), frame = v.getBigUint64(8);
    if (timeline !== this.timeline || frame > this.through || (this.lastKey !== undefined && frame <= this.lastKey)) invalid("stale Key or Key outside the received timeline");
    this.lastKey = frame;
    return {timeline, frame, body:p.subarray(16), receivedThrough:this.through};
  }
  submit(msg: number, body: Uint8Array, send: Send): number | undefined {
    if (!isId(msg) || !(body instanceof Uint8Array) || body.length > INPUT_LIMIT || 16 + body.length > this.maxPayload) invalid("invalid frame input");
    const n = this.seq;
    if (n === undefined || this.syncing || this.waiting) return undefined;
    const p = new Uint8Array(16 + body.length), v = view(p);
    v.setBigUint64(0,this.timeline); v.setUint32(8,n); v.setUint32(12,msg); p.set(body,16);
    // Reserve before send: even a synchronously replying WebSocket adapter cannot reuse this seq.
    this.seq = n + 1 === U32 ? undefined : n + 1;
    return send(O.ClockInput,p) ? n : undefined;
  }
  publish(timeline: bigint, frame: bigint, body: Uint8Array, send: Send): boolean {
    if (!isU64(timeline) || !isU64(frame) || !(body instanceof Uint8Array) || body.length > Math.min(KEY_LIMIT, this.maxKey) || 16 + body.length > this.maxPayload) invalid("invalid checkpoint");
    if (!this.timeline || timeline !== this.timeline || frame > this.through || this.syncing) return false;
    const p = pair(timeline,frame,body.length); p.set(body,16); return send(O.ClockPublish,p);
  }
  rejected(r: Rejected): void {
    // A socket write is not admission. Do not guess the next accepted sequence after a rejection.
    if (r.op === O.ClockInput && (r.code === RejectCode.StaleSeq || r.code === RejectCode.StaleEpoch)) this.seq = undefined;
    if (r.op === O.ClockSync) {
      // Begin + Rejected{StaleSeq} means no complete tail. A later Begin (from a new key) restarts delivery.
      if (!this.syncing && r.code === RejectCode.StaleSeq) this.waiting = true;
      this.possibleRacingBegin = false;
      this.syncing = false;
    }
  }
}
