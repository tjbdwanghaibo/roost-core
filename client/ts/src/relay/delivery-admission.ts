// DL1 上行准入：relay 按这份规则受理上行消息，SDK 在写出或入队之前先按同一份规则判一遍。
// 规则与 Go 的 client/wire 相同，跨语言样例是 client/spec/relay-delivery-admission.json。
import { DELIVERY_BASELINE_MAX } from "./delivery-chunks.js";
import { DeliveryKind as K, type DeliveryMeta } from "./delivery-codec.js";

/** request、stream、key、group、ref 各自的 UTF-8 字节数上限。 */
export const DELIVERY_MAX_TEXT = 128;
/** Transient 的 TTL 上限，毫秒。 */
export const DELIVERY_MAX_TTL = 60000;
/** 一条消息里 slots 的个数上限。 */
export const DELIVERY_MAX_SLOTS = 1024;
/** relay 保留的恢复流，业务发布和 Applied 不能用。 */
export const DELIVERY_AUTHORITY_STREAM = "authority";

// 元数据里由发送方填写的字段，一位一个。epoch、generation 由 SDK 按句柄填，code 只出现在下行，都不在这里。
const REQUEST = 1 << 0, STREAM = 1 << 1, KEY = 1 << 2, GROUP = 1 << 3, REF = 1 << 4, MSG = 1 << 5, TARGET = 1 << 6,
  FROM = 1 << 7, SLOTS = 1 << 8, CURSOR = 1 << 9, VERSION = 1 << 10, BASE = 1 << 11, AFTER = 1 << 12, TTL = 1 << 13;

// 每类上行消息可以带的字段。表里没有的类型（如 Receipt）只能由 relay 下发。
const allowed = new Map<number, number>([
  [K.Intent, REQUEST | MSG],
  [K.Event, REQUEST | STREAM | GROUP | REF | MSG | TARGET | FROM],
  [K.Latest, KEY | STREAM | GROUP | MSG | TARGET | AFTER | VERSION],
  [K.Delta, KEY | STREAM | GROUP | MSG | TARGET | AFTER | VERSION | BASE],
  [K.Transient, STREAM | GROUP | MSG | TARGET | AFTER | TTL],
  [K.Applied, CURSOR | STREAM],
  [K.Resume, CURSOR | STREAM],
  [K.Group, GROUP | SLOTS],
  [K.Checkpoint, CURSOR | STREAM],
  [K.Ready, CURSOR | STREAM],
  [K.Query, REQUEST],
  [K.RejectIntent, FROM | REF],
  [K.NeedFull, STREAM | GROUP | KEY | VERSION | MSG | TARGET | FROM],
]);

// 没给和给了零值是一回事：undefined、空串、0、0n、空数组都算没给，与编码时省略零值的口径相同。
function fields(m: DeliveryMeta): number {
  return (m.request ? REQUEST : 0) | (m.stream ? STREAM : 0) | (m.key ? KEY : 0) | (m.group ? GROUP : 0) | (m.ref ? REF : 0) |
    (m.msg ? MSG : 0) | (m.target ? TARGET : 0) | (m.from ? FROM : 0) | (m.slots?.length ? SLOTS : 0) |
    (m.cursor ? CURSOR : 0) | (m.version ? VERSION : 0) | (m.base ? BASE : 0) | (m.after ? AFTER : 0) | (m.ttl ? TTL : 0);
}

// 名字类文本：UTF-8 编码后不超过 128 字节（按字节数，不是 UTF-16 长度），没有 C0 控制字符和 DEL（C1 允许），
// 没有不成对的代理项（它没有合法的 UTF-8 编码）。
function text(s: string | undefined): boolean {
  if (!s) return s === undefined || s === "";
  if (typeof s !== "string" || s.length > DELIVERY_MAX_TEXT) return false; // 每个 UTF-16 单元至少占 1 字节
  let bytes = 0;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c < 0x20 || c === 0x7f) return false;
    if (c < 0x80) bytes += 1;
    else if (c < 0x800) bytes += 2;
    else if (c < 0xd800 || c > 0xdfff) bytes += 3;
    else {
      const low = s.charCodeAt(i + 1); // 越界时是 NaN，下面的比较不成立
      if (c > 0xdbff || !(low >= 0xdc00 && low <= 0xdfff)) return false;
      bytes += 4; i++;
    }
  }
  return bytes <= DELIVERY_MAX_TEXT;
}

/**
 * relay 会不会受理这样一条上行 DL1 消息：kind 是消息类型，m 是发送方填的元数据，body 是正文字节数。
 * 与 relay 的准入规则逐条一致，只看消息本身，不看角色、任期和房间状态；SDK 在写出或入队之前调用它，
 * 不合规则的发布当场报错，不必等 relay 回 rejected。
 *
 * 规则分三层：所有类型共用的上限与文本要求；每类消息必填的字段和取值关系；每类消息之外的字段必须为零。
 * epoch、generation 不参与判断。
 */
export function deliveryAdmissible(kind: K, m: DeliveryMeta, body: number): boolean {
  const may = allowed.get(kind);
  if (may === undefined || body > DELIVERY_BASELINE_MAX || (m.slots?.length ?? 0) > DELIVERY_MAX_SLOTS || m.code) return false;
  if (!text(m.request) || !text(m.stream) || !text(m.key) || !text(m.group) || !text(m.ref)) return false;
  // 单席和组是两种收件范围，不能同时给。
  if (m.target && m.group) return false;
  // 保留流只出现在检查点、Ready，以及候选对恢复流的 Resume。
  if (m.stream === DELIVERY_AUTHORITY_STREAM && kind !== K.Checkpoint && kind !== K.Ready && kind !== K.Resume) return false;
  // after 是“这个席位在该流上先应用到第几条”。各席的流序号从自己获得读权时起算，互不相同，所以它只能配一条
  // 具名的流和单席 target：广播或组发布带上它，序号较小的席位永远等不到。
  if (m.after && (!m.stream || !m.target)) return false;
  // 正文只属于业务发布和检查点；检查点必须有正文。
  if (kind >= K.Applied && (kind === K.Checkpoint) !== (body !== 0)) return false;
  if (fields(m) & ~may) return false;
  switch (kind) {
    case K.Intent: return !!m.request && !!m.msg;
    // ref 与 from 一起给，表示这条事件了结哪个席位的哪条意图。
    case K.Event: return !!m.request && !!m.stream && !!m.msg && !m.from === !m.ref;
    case K.Latest: return !!m.key && !!m.version && !!m.msg;
    case K.Delta: return !!m.key && !!m.version && !!m.msg && !!m.base && m.base < m.version;
    case K.Transient: return !!m.msg && !!m.ttl && m.ttl <= DELIVERY_MAX_TTL;
    case K.Applied: return !!m.stream;
    // 不带流名的 Resume 是全局发现，不能带游标。
    case K.Resume: return !!m.stream || !m.cursor;
    case K.Group: return !!m.group;
    case K.Checkpoint: case K.Ready: return !m.stream || m.stream === DELIVERY_AUTHORITY_STREAM;
    case K.Query: return !!m.request;
    case K.RejectIntent: return !!m.from && !!m.ref;
    case K.NeedFull: return !!m.key && !!m.msg;
  }
  return false;
}
