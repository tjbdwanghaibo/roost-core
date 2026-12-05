// DL1 body, without the outer RS header. uint64 never passes through Number.
import { RelayProtocolError } from "./codec.js";

export enum DeliveryKind {
  Intent = 1, Event, Latest, Delta, Transient, Applied, Resume, Group, Checkpoint, Ready, Query, Receipt, RejectIntent, NeedFull,
}
export interface DeliveryMeta {
  request?: string; stream?: string; key?: string; group?: string; code?: string; ref?: string;
  msg?: number; target?: number; from?: number; slots?: number[]; ttl?: number;
  epoch?: bigint; cursor?: bigint; version?: bigint; base?: bigint; after?: bigint; generation?: bigint;
}
export interface DeliveryMessage { kind: DeliveryKind; meta: DeliveryMeta; body: Uint8Array }

const MAX_META = 4096;
const U64_MAX = 0xffffffffffffffffn;
const text = new TextEncoder();
const utf8 = new TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
const types = {
  request: "s", stream: "s", key: "s", group: "s", code: "s", ref: "s", msg: "u", target: "u", from: "u", slots: "a",
  epoch: "b", cursor: "b", version: "b", base: "b", after: "b", generation: "b", ttl: "u",
} as const;
function invalid(why: string): never { throw new RelayProtocolError(`DL1: ${why}`); }
function checkKind(kind: number): void {
  if (!Number.isInteger(kind) || kind < 1 || kind > 14) invalid("unknown kind");
}
export function parseDeliveryUint64(v: unknown): bigint {
  if (typeof v !== "string" || v.length > 20 || !/^(0|[1-9][0-9]*)$/.test(v)) invalid("expected canonical uint64 string");
  const n = BigInt(v);
  if (n > U64_MAX) invalid("uint64 out of range");
  return n;
}
function u32(v: unknown): number {
  if (typeof v !== "number" || !Number.isInteger(v) || v < 0 || v > 0xffffffff) invalid("expected uint32");
  return v;
}
function field(k: string, v: unknown, encoding: boolean): string | number | number[] | bigint {
  if (!Object.hasOwn(types, k)) invalid(`unknown field ${k}`);
  switch (types[k as keyof DeliveryMeta]) {
    case "s": if (typeof v !== "string" || v.length > MAX_META || /[\ud800-\udfff]/u.test(v)) invalid(`${k} is not a valid metadata string`); return v;
    case "u": return u32(v);
    case "a": if (!Array.isArray(v) || v.length > MAX_META/2) invalid("invalid slots array"); return Array.from(v, u32);
    case "b":
      if (!encoding) return parseDeliveryUint64(v);
      if (typeof v !== "bigint" || v < 0n || v > U64_MAX) invalid(`${k} is not a uint64 bigint`);
      return v.toString();
  }
}
function address(meta: DeliveryMeta): void {
  if (meta.group && meta.target) invalid("group and target are mutually exclusive");
}

export function encodeDelivery({ kind, meta, body }: DeliveryMessage): Uint8Array {
  checkKind(kind);
  if (!meta || typeof meta !== "object" || Array.isArray(meta) || !(body instanceof Uint8Array)) invalid("invalid message");
  const json: Record<string, unknown> = Object.create(null);
  for (const k of Object.keys(meta)) if (!Object.hasOwn(types, k)) invalid(`unknown field ${k}`);
  for (const k of Object.keys(types) as (keyof DeliveryMeta)[]) {
    const v = meta[k];
    if (v === undefined) continue;
    const checked = field(k, v, true);
    if (v !== "" && v !== 0 && v !== 0n && !(Array.isArray(v) && !v.length)) json[k] = checked;
  }
  address(meta);
  const bytes = text.encode(JSON.stringify(json));
  if (bytes.length > MAX_META) invalid("metadata exceeds 4096 bytes");
  const out = new Uint8Array(4 + bytes.length + body.length);
  out.set([1, kind, bytes.length >> 8, bytes.length & 255]);
  out.set(bytes, 4); out.set(body, 4 + bytes.length);
  return out;
}

// Metadata is a flat object of strings, uint32s and uint32 arrays. Tokenize this small grammar
// rather than JSON.parse(object): that silently drops duplicate keys and rounds fractional numbers.
function parseMeta(input: string): DeliveryMeta {
  const string = /"(?:[^"\\\x00-\x1f]|\\(?:["\\/bfnrt]|u[0-9a-fA-F]{4}))*"/y;
  const integer = /0|[1-9][0-9]*/y;
  const space = /[ \n\r\t]*/y;
  let pos = 0;
  const skip = () => { space.lastIndex = pos; space.exec(input); pos = space.lastIndex; };
  const eat = (s: string) => { skip(); if (!input.startsWith(s, pos)) return false; pos += s.length; return true; };
  const need = (s: string) => { if (!eat(s)) invalid(`expected '${s}'`); };
  const token = (re: RegExp): string => {
    skip(); re.lastIndex = pos;
    const match = re.exec(input);
    if (!match) invalid("invalid value");
    pos = re.lastIndex; return match[0];
  };
  const str = (): string => JSON.parse(token(string));
  const num = () => u32(Number(token(integer)));
  const result: Record<string, unknown> = {};
  need("{");
  if (!eat("}")) {
    do {
      const k = str();
      if (!Object.hasOwn(types, k) || Object.hasOwn(result, k)) invalid(`unknown or duplicate field ${k}`);
      need(":");
      switch (types[k as keyof DeliveryMeta]) {
        case "s": result[k] = field(k, str(), false); break;
        case "b": result[k] = parseDeliveryUint64(str()); break;
        case "u": result[k] = num(); break;
        case "a": {
          need("["); const slots: number[] = [];
          if (!eat("]")) { do { slots.push(num()); } while (eat(",")); need("]"); }
          result[k] = slots; break;
        }
      }
    } while (eat(","));
    need("}");
  }
  skip(); if (pos !== input.length) invalid("trailing metadata");
  address(result);
  return result;
}
export function decodeDelivery(data: Uint8Array): DeliveryMessage {
  if (data.length < 4 || data[0] !== 1) invalid("unexpected version or truncated header");
  const kind = data[1]; checkKind(kind);
  const n = (data[2] << 8) | data[3];
  if (n > MAX_META || n > data.length - 4) invalid("invalid metadata length");
  let json: string;
  try { json = utf8.decode(data.subarray(4, 4+n)); } catch { return invalid("invalid metadata UTF-8"); }
  return { kind, meta: parseMeta(json), body: Uint8Array.from(data.subarray(4+n)) };
}
