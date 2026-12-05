import { RelayProtocolError } from "./codec.js";
import { DeliveryKind, decodeDelivery, type DeliveryMessage } from "./delivery-codec.js";

export const DELIVERY_CHUNK_HEADER = 42;
export const DELIVERY_BASELINE_MAX = 384 * 1024;
export const DELIVERY_CHUNK_TIMEOUT_MS = 5000;
export type ChunkKind = DeliveryKind.Latest | DeliveryKind.Checkpoint;
const fail = (why: string): never => { throw new RelayProtocolError(`DL1 chunk: ${why}`); };
function kind(n: number): ChunkKind {
  if (n !== DeliveryKind.Latest && n !== DeliveryKind.Checkpoint) return fail("only Latest/Checkpoint may be chunked");
  return n;
}
const same = (a: Uint8Array,b: Uint8Array) => a.length === b.length && a.every((v,i)=>v === b[i]);
async function digest(bytes: Uint8Array<ArrayBuffer>): Promise<Uint8Array> {
  if (!globalThis.crypto?.subtle) return fail("Web Crypto SHA-256 unavailable (use a secure context)");
  return new Uint8Array(await globalThis.crypto.subtle.digest("SHA-256",bytes));
}
/** `envelope` is the ENTIRE encoded DL1 message, not an RS frame and not just the gameplay payload. */
export async function encodeDeliveryChunks(envelope: Uint8Array, maxPayload: number): Promise<Iterable<Uint8Array>> {
  if (!Number.isInteger(maxPayload) || maxPayload <= DELIVERY_CHUNK_HEADER || envelope.length > DELIVERY_BASELINE_MAX) fail("invalid size");
  const k = kind(envelope[1]);
  const bytes = Uint8Array.from(envelope); // freeze before crossing await, including Buffer callers
  const hash = await digest(bytes);
  return (function*() {
    for (let off = 0; off < bytes.length; off += maxPayload - DELIVERY_CHUNK_HEADER) {
      const n = Math.min(maxPayload - DELIVERY_CHUNK_HEADER, bytes.length-off);
      const out = new Uint8Array(DELIVERY_CHUNK_HEADER+n), dv = new DataView(out.buffer);
      out[0] = 1; out[1] = k; dv.setUint32(2,bytes.length); dv.setUint32(6,off); out.set(hash,10);
      out.set(bytes.subarray(off,off+n),DELIVERY_CHUNK_HEADER); yield out;
    }
  })();
}
export interface CompletedChunks { kind: ChunkKind; size: number; verify(): Promise<DeliveryMessage> }
/** Per socket, one ordered assembly. now is monotonic; timeout is absolute, never renewed by a new piece. */
export class DeliveryChunkReader {
  private part?: {k: ChunkKind; hash: Uint8Array; data: Uint8Array<ArrayBuffer>; offset: number; deadline: number};
  constructor(private readonly limit = DELIVERY_BASELINE_MAX, private readonly now: () => number = () => performance.now()) {}
  get incomplete() { return this.part !== undefined; }
  clear() { this.part = undefined; }
  push(chunk: Uint8Array): CompletedChunks | undefined {
    try { return this.add(chunk); } catch (e) { this.clear(); throw e; }
  }
  private add(chunk: Uint8Array): CompletedChunks | undefined {
    if (chunk.length <= DELIVERY_CHUNK_HEADER || chunk[0] !== 1) return fail("bad header or empty segment");
    const k = kind(chunk[1]), v = new DataView(chunk.buffer,chunk.byteOffset,chunk.byteLength);
    const total = v.getUint32(2), off = v.getUint32(6), n = chunk.length - DELIVERY_CHUNK_HEADER;
    if (total < 6 || total > Math.min(DELIVERY_BASELINE_MAX,this.limit) || off > total || n > total-off) return fail("invalid total/offset");
    const hash = chunk.subarray(10,42);
    let p = this.part;
    if (!p) {
      if (off !== 0) return fail("first offset is not zero");
      p = this.part = {k,hash:Uint8Array.from(hash),data:new Uint8Array(total),offset:0,deadline:this.now()+DELIVERY_CHUNK_TIMEOUT_MS};
    }
    if (p.offset !== off || p.data.length !== total || p.k !== k || !same(hash,p.hash) || this.now() >= p.deadline) return fail("sequence or deadline mismatch");
    p.data.set(chunk.subarray(42),off); p.offset += n;
    if (p.offset !== total) return;
    this.part = undefined;
    const {data, hash: expected} = p;
    return {kind:k, size:total, verify:async () => {
      if (!same(await digest(data),expected)) return fail("SHA-256 mismatch");
      const m = decodeDelivery(data); if (m.kind !== k) return fail("inner kind mismatch"); return m;
    }};
  }
}
