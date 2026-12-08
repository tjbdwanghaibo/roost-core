// Gate 与 relay 共用的 RS v2 帧层：16 字节大端包头 [R][S][版本 2][flags][msgId 4B][seq 4B][载荷长度 4B]，后接载荷。
// 两边的 flags 规则不同（Gate：client/wire Header.Validate；relay：Header.ValidateRelay），由调用方传入校验函数；
// 这里只管包头读写与按字节流拼帧。

export const HEADER_SIZE = 16;
export const VERSION = 2;
/** 单帧载荷上限的缺省值，与服务端 max_payload_bytes 缺省（1 MiB）一致。 */
export const DEFAULT_MAX_PAYLOAD = 1 << 20;

/** 拆开的一帧：包头字段原样，载荷是独立副本（不与接收缓冲共用内存）。 */
export interface RawFrame {
  flags: number;
  msgId: number;
  seq: number;
  payload: Uint8Array;
}

/**
 * 包头校验：在等载荷之前调用（坏包头不会让读者先申请或等待一个巨大的载荷）。不合规时抛错，错误原样交给 push 的调用者。
 * size 是包头里写的载荷长度。
 */
export type HeaderCheck = (flags: number, msgId: number, size: number) => void;

/** 写一帧：包头 + 载荷。调用方先做自己的规则校验。 */
export function encodeRaw(flags: number, msgId: number, seq: number, payload: Uint8Array): Uint8Array {
  const data = new Uint8Array(HEADER_SIZE + payload.length);
  const view = new DataView(data.buffer);
  data[0] = 0x52; // R
  data[1] = 0x53; // S
  data[2] = VERSION;
  data[3] = flags;
  view.setUint32(4, msgId >>> 0);
  view.setUint32(8, seq >>> 0);
  view.setUint32(12, payload.length);
  data.set(payload, HEADER_SIZE);
  return data;
}

export interface RawHeader {
  flags: number; msgId: number; seq: number; size: number; headerSize: number;
}

/** 字节流 → 帧，不依赖消息边界。push 抛错后读者不再可用（调用方应断开连接）。 */
export class RawFrameReader {
  private readonly scratch = new Uint8Array(HEADER_SIZE);
  private used = 0;
  private partial?: { frame: RawFrame; headerSize: number; written: number };

  constructor(
    private readonly check: HeaderCheck,
    private readonly badMagic: () => Error,
    // Only called at a frame boundary, for a non-RS prefix. The connection owns mode selection.
    private readonly otherHeader?: (bytes: Uint8Array) => RawHeader | undefined,
  ) {}

  get buffered(): number {
    return this.partial ? this.partial.headerSize + this.partial.written : this.used;
  }

  private header(data: Uint8Array): RawHeader | undefined {
    if (!this.otherHeader && data.length < HEADER_SIZE) return undefined; // fixed-header Gate contract
    if (data[0] !== 0x52) {
      if (this.otherHeader) return this.otherHeader(data);
      throw this.badMagic();
    }
    if ((data.length >= 2 && data[1] !== 0x53) || (data.length >= 3 && data[2] !== VERSION)) throw this.badMagic();
    if (data.length < HEADER_SIZE) return undefined;
    const view = new DataView(data.buffer, data.byteOffset, HEADER_SIZE);
    return { flags: data[3], msgId: view.getUint32(4), seq: view.getUint32(8), size: view.getUint32(12), headerSize: HEADER_SIZE };
  }

  /** Deliver each complete frame before interpreting the next header (including within a single chunk). */
  pushEach(chunk: Uint8Array, receive: (frame: RawFrame) => void, keepReading?: () => boolean): void {
    let at = 0;
    while (at < chunk.length) {
      if (!this.partial) {
        let h: RawHeader | undefined;
        if (this.used) {
          // Only fragmented headers take this path. Never consume payload or the next frame into scratch.
          this.scratch[this.used++] = chunk[at++];
          h = this.header(this.scratch.subarray(0, this.used));
          if (!h) continue;
          this.used = 0;
        } else {
          const rest = chunk.subarray(at);
          h = this.header(rest);
          if (!h) { this.scratch.set(rest); this.used = rest.length; break; }
          at += h.headerSize;
        }
        this.check(h.flags, h.msgId, h.size); // validate before waiting for or allocating the body
        const payload = new Uint8Array(h.size);
        this.partial = { frame: { flags: h.flags, msgId: h.msgId, seq: h.seq, payload }, headerSize: h.headerSize, written: 0 };
      }
      const p = this.partial;
      const n = Math.min(chunk.length - at, p.frame.payload.length - p.written);
      p.frame.payload.set(chunk.subarray(at, at + n), p.written);
      at += n;
      p.written += n;
      if (p.written === p.frame.payload.length) {
        this.partial = undefined;
        receive(p.frame);
        if (keepReading && !keepReading()) return;
      }
    }
  }

  push(chunk: Uint8Array): RawFrame[] {
    const frames: RawFrame[] = [];
    this.pushEach(chunk, f => frames.push(f));
    return frames;
  }
}

/**
 * UTF-8 编码，有意不依赖 TextEncoder（小游戏环境不一定提供全局 TextEncoder）。孤立的代理项按
 * U+FFFD 编码，与 TextEncoder 相同。
 */
export function utf8Encode(text: string): Uint8Array {
  const out: number[] = [];
  for (let i = 0; i < text.length; i++) {
    let code = text.charCodeAt(i);
    if (code >= 0xd800 && code <= 0xdbff && i + 1 < text.length) {
      const low = text.charCodeAt(i + 1);
      if (low >= 0xdc00 && low <= 0xdfff) {
        code = 0x10000 + ((code - 0xd800) << 10) + (low - 0xdc00);
        i++;
      }
    }
    if (code >= 0xd800 && code <= 0xdfff) code = 0xfffd;
    if (code < 0x80) {
      out.push(code);
    } else if (code < 0x800) {
      out.push(0xc0 | (code >> 6), 0x80 | (code & 0x3f));
    } else if (code < 0x10000) {
      out.push(0xe0 | (code >> 12), 0x80 | ((code >> 6) & 0x3f), 0x80 | (code & 0x3f));
    } else {
      out.push(0xf0 | (code >> 18), 0x80 | ((code >> 12) & 0x3f), 0x80 | ((code >> 6) & 0x3f), 0x80 | (code & 0x3f));
    }
  }
  return Uint8Array.from(out);
}
