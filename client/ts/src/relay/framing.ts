// Internal outer framing for ordinary Relay sockets. Public codec helpers remain RS-only.
import { DEFAULT_MAX_PAYLOAD, RawFrameReader, encodeRaw, type RawHeader } from "../wire/header.js";

/** 数据帧上归游戏的 flags 位（relay 原样带过）。 */
export const FLAG_PUSH = 1, FLAG_SYNC = 2, FLAG_LOCKSTEP = 4;
const GAME_BITS = FLAG_PUSH | FLAG_SYNC | FLAG_LOCKSTEP;
const SHORT_MAX = 65536;

/** 通道：flags 的 bits3..4。 */
export enum RelayChannel {
  /** 不是 relay 帧：只有连接上的第一帧（令牌）。 */
  None = 0,
  /** 游戏通道：成员的帧只到房主，房主的帧按目标转出。 */
  Game = 1,
  /** 房间通道：聊天、表情、语音，按目标直达，房主也是收件人。 */
  Room = 2,
  /** 控制帧：msgId 是操作码。 */
  Control = 3,
}

/**
 * 一帧 relay 帧。slot：收到的数据帧是发送者槽位，要发的数据帧是目标槽位（ALL 为全体；成员的游戏帧只到房主，目标不看）；
 * 控制帧是控制对象的槽位。msgId：数据帧上由游戏自用，控制帧上是操作码。flags：数据帧上归游戏的 bits0..2。
 */
export interface RelayFrame {
  channel: RelayChannel;
  slot: number;
  msgId: number;
  flags: number;
  payload: Uint8Array;
}

export class RelayProtocolError extends Error {
  constructor(message: string) {
    super(`relay protocol: ${message}`);
    this.name = "RelayProtocolError";
  }
}

function validate(flags: number, msgId: number, size: number, max: number): void {
  if ((flags & 0xe0) !== 0 || (flags & (FLAG_SYNC | FLAG_LOCKSTEP)) === (FLAG_SYNC | FLAG_LOCKSTEP)) {
    throw new RelayProtocolError(`invalid flags ${flags}`);
  }
  const ch = (flags >> 3) & 3;
  if (ch === RelayChannel.None && msgId === 0 && flags !== 0) throw new RelayProtocolError("token frame carries flags");
  if (ch === RelayChannel.Control && (msgId === 0 || flags !== RelayChannel.Control << 3)) throw new RelayProtocolError("invalid control frame");
  if (size > (max > 0 ? max : DEFAULT_MAX_PAYLOAD)) throw new RelayProtocolError(`payload ${size} exceeds the limit`);
}

function shortHeader(data: Uint8Array, limit: number): RawHeader | undefined {
  const flags = data[0];
  if (!((flags >= 8 && flags <= 13) || (flags >= 16 && flags <= 21))) throw new RelayProtocolError("invalid short flags");
  let at = 1;
  function uint(max: number, width: number): number | undefined {
    let n = 0;
    for (let i = 0; i < width; ++i) {
      if (at === data.length) return undefined;
      const b = data[at++];
      n += (b & 127) * 2 ** (7 * i);
      if (n > max) throw new RelayProtocolError("short field exceeds limit");
      if (b < 128) {
        if (i > 0 && b === 0) throw new RelayProtocolError("noncanonical short field");
        return n;
      }
      // A canonical continuation must contribute at least one nonzero higher group.
      if (n + 2 ** (7 * (i + 1)) > max) throw new RelayProtocolError("short field exceeds limit");
    }
    throw new RelayProtocolError("overwide short field");
  }
  const msgId = uint(0xffffffff, 5);
  if (msgId === undefined) return;
  const seq = uint(0xffffffff, 5);
  if (seq === undefined) return;
  if (!seq) throw new RelayProtocolError("short frame has slot zero");
  const size = uint(Math.min(limit, SHORT_MAX), 3);
  if (size !== undefined) return { flags, msgId, seq, size, headerSize: at };
  return undefined;
}

function width(n: number): number { return Math.max(1, Math.ceil((32 - Math.clz32(n)) / 7)); }

export function encodeRelay(frame: Omit<RelayFrame, "flags"> & { flags?: number }, max: number, short: boolean): Uint8Array {
  let flags: number;
  const data = frame.channel === RelayChannel.Game || frame.channel === RelayChannel.Room;
  if (data) flags = (frame.channel << 3) | ((frame.flags ?? 0) & GAME_BITS);
  else if (frame.channel === RelayChannel.Control) flags = RelayChannel.Control << 3;
  else throw new RelayProtocolError("frame channel must be game, room or control");
  const size = frame.payload.length;
  validate(flags, frame.msgId, size, max);
  if (!short || !data || frame.slot === 0 || size > SHORT_MAX) return encodeRaw(flags, frame.msgId, frame.slot, frame.payload);
  if ((frame.msgId >>> 0) !== frame.msgId || (frame.slot >>> 0) !== frame.slot) throw new RelayProtocolError("short field outside uint32");
  const out = new Uint8Array(1 + width(frame.msgId) + width(frame.slot) + width(size) + size);
  out[0] = flags;
  let at = 1;
  for (let n of [frame.msgId, frame.slot, size]) {
    while (n >= 128) { out[at++] = (n & 127) | 128; n >>>= 7; }
    out[at++] = n;
  }
  out.set(frame.payload, at);
  return out;
}

/** Both wire formats feed the same validation, stream assembly and logical frame dispatch. */
export class RelayFrameStream {
  private readonly raw: RawFrameReader;
  constructor(controlLimit: number, dataLimit = controlLimit, short: () => boolean = () => false) {
    const badMagic = () => new RelayProtocolError("invalid RS magic or version");
    this.raw = new RawFrameReader((flags, id, size) => {
      const ch = (flags >> 3) & 3;
      validate(flags, id, size, ch === RelayChannel.Game || ch === RelayChannel.Room ? dataLimit : controlLimit);
    }, badMagic, bytes => {
      if (!short()) throw badMagic(); // explicitly negotiated on this socket, never inferred from bytes
      return shortHeader(bytes, dataLimit);
    });
  }
  get buffered(): number { return this.raw.buffered; }
  pushEach(chunk: Uint8Array, receive: (frame: RelayFrame) => void, keepReading?: () => boolean): void {
    this.raw.pushEach(chunk, f => receive({ channel: (f.flags >> 3) & 3, slot: f.seq, msgId: f.msgId, flags: f.flags & GAME_BITS, payload: f.payload }), keepReading);
  }
}
