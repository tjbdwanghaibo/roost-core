import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { test, type TestContext } from "node:test";
import { LobbyClient, RelayChannel, RelayClient, RelayOp, RelayProtocolError, RelayReason,
  decodeFrame, encodeFrame, encodeWelcome, type Disconnect, type RelayClientOptions, type RelayConnectTicket,
  type RelayFrame, type WebSocketLike } from "../src/index.js";
import { REPO_ROOT } from "./peer.js";
import { control, TICKET } from "./fake.js";

interface Vector { name: string; flags: number; msg_id: number; slot: number; body_hex: string; frame_hex: string }
const spec: { version: number; offer_hex: string; accept_hex: string; valid: Vector[]; invalid_hex: string[] } =
  JSON.parse(readFileSync(join(REPO_ROOT, "client/spec/relay-short-v1.json"), "utf8"));
const bytes = (s: string) => Uint8Array.from(Buffer.from(s, "hex"));
const hex = (a: Uint8Array) => Buffer.from(a).toString("hex");
const accept = bytes(spec.accept_hex), offer = bytes(spec.offer_hex);
const tiny = bytes("08000100");
const welcome = encodeFrame(control(RelayOp.Welcome, 1, encodeWelcome({ slot: 1, host: true, hostSlot: 1, epoch: 1n })));
const capable = { ...TICKET, shortHeader: true };
const logical = (v: Vector): RelayFrame => ({ channel: v.flags >> 3, flags: v.flags & 7, msgId: v.msg_id, slot: v.slot, payload: bytes(v.body_hex) });

// A byte tap, not a second implementation of the codec. drive() can split/combine binary messages at any byte.
class Socket implements WebSocketLike {
  binaryType = "arraybuffer";
  readyState = 0;
  readonly writes: Uint8Array[] = [];
  onopen: WebSocketLike["onopen"] = null;
  onclose: WebSocketLike["onclose"] = null;
  onerror: WebSocketLike["onerror"] = null;
  onmessage: WebSocketLike["onmessage"] = null;
  open(): void { this.readyState = 1; this.onopen?.({}); }
  drive(data: Uint8Array): void { this.onmessage?.({data}); }
  send(data: Uint8Array): void { this.writes.push(data.slice()); }
  close(): void { this.readyState = 3; queueMicrotask(() => this.onclose?.({})); }
  drop(): void { this.readyState = 3; this.onclose?.({}); }
}
function sdk(t: TestContext, opts: Partial<RelayClientOptions> = {}, lobby?: LobbyClient) {
  const sockets: Socket[] = [], got: RelayFrame[] = [], ends: Disconnect[] = [];
  const newSocket = () => { const s = new Socket(); sockets.push(s); return s; };
  const c = new RelayClient(lobby, {game:"party", webSocket:newSocket, ...opts});
  c.onGame(f => got.push(f)); c.onRoom(f => got.push(f)); c.onDisconnected(d => ends.push(d));
  t.after(() => c.close());
  return {c, got, ends, sockets};
}
async function connect(t: TestContext, opts: Partial<RelayClientOptions> = {shortHeader:true}, ticket: RelayConnectTicket = capable) {
  const h = sdk(t, opts);
  const pending = h.c.connect(ticket);
  const ws = h.sockets[0]; ws.open();
  assert.equal(ws.writes.length, 1, "only the token before Welcome");
  assert.equal(decodeFrame(ws.writes[0]).channel, RelayChannel.None);
  ws.drive(welcome); await pending;
  return {...h, ws};
}

test("short header: RS Offer/Accept and logical frames match every shared vector; public codec remains RS", async t => {
  const {c, got, ws} = await connect(t);
  assert.equal(spec.version, 1);
  assert.deepEqual(ws.writes.slice(1), [offer]);
  assert.deepEqual(decodeFrame(accept), control(RelayOp.ShortHeaderAccept, 0, Uint8Array.of(1)));
  const plain = logical(spec.valid[1]);
  assert.ok(c.send(plain)); assert.deepEqual(ws.writes.at(-1), encodeFrame(plain));
  ws.drive(encodeFrame(plain)); assert.deepEqual(got.splice(0), [plain]);
  const mixed = Buffer.concat([accept, ...spec.valid.map(v => bytes(v.frame_hex)), encodeFrame(plain)]);
  ws.drive(mixed); mixed.fill(0); // saved payloads are owned, not borrowed Buffer slices
  assert.deepEqual(got.splice(0), [...spec.valid.map(logical), plain]);
  for (const v of spec.valid) {
    assert.ok(c.send(logical(v))); assert.equal(hex(ws.writes.at(-1)!), v.frame_hex, v.name);
    assert.throws(() => decodeFrame(bytes(v.frame_hex)), RelayProtocolError);
  }
  ws.drive(welcome); // legacy duplicate Welcome callback must never send a second Offer
  assert.equal(ws.writes.filter(b => hex(b) === spec.offer_hex).length, 1);
});

test("short header: stream boundaries across Accept, body and next header; sender switches only after complete Accept", async t => {
  const data = logical(spec.valid[3]), compact = bytes(spec.valid[3].frame_hex);
  const mixed = Buffer.concat([accept, compact, encodeFrame(data), tiny]);
  for (let cut = 0; cut <= mixed.length; ++cut) {
    const {c, ws, got} = await connect(t);
    ws.drive(mixed.subarray(0,cut));
    assert.ok(c.send(data));
    assert.deepEqual(ws.writes.at(-1), cut < accept.length ? encodeFrame(data) : compact, `cut ${cut}`);
    ws.drive(mixed.subarray(cut));
    assert.deepEqual(got, [data, data, {channel:1, msgId:0, slot:1, flags:0, payload:new Uint8Array()}], `cut ${cut}`);
    c.close();
  }
  const h = await connect(t);
  for (const b of mixed) h.ws.drive(Uint8Array.of(b));
  assert.equal(h.got.length, 3);
});

test("short header: callbacks replying within one receive batch see the mode at that frame, not the mode at the end of the batch", async t => {
  const h = await connect(t), f = logical(spec.valid[2]);
  h.c.onGame(frame => { assert.deepEqual(frame, f); assert.ok(h.c.send(frame)); });
  h.ws.drive(Buffer.concat([encodeFrame(f), accept, bytes(spec.valid[2].frame_hex)]));
  assert.deepEqual(h.ws.writes.slice(-2), [encodeFrame(f), bytes(spec.valid[2].frame_hex)]);
});

test("short header: legacy socket remains RS without both opt-in and literal ticket capability; old server may ignore Offer", async t => {
  for (const [opts, ticket, expectOffer] of [
    [{}, capable, false], [{shortHeader:false}, capable, false], [{shortHeader:true}, TICKET, false],
    [{shortHeader:true}, {...TICKET, shortHeader:false}, false], [{shortHeader:true}, capable, true],
  ] as const) {
    const {c, ws, got} = await connect(t, opts, ticket);
    assert.deepEqual(ws.writes.slice(1), expectOffer ? [offer] : []);
    const f = logical(spec.valid[1]);
    for (let i = 0; i < 3; ++i) { assert.ok(c.send(f)); ws.drive(encodeFrame(f)); }
    assert.deepEqual(ws.writes.slice(expectOffer ? 2 : 1), Array(3).fill(encodeFrame(f)));
    assert.deepEqual(got, Array(3).fill(f));
    c.close();
  }
  for (const value of [undefined, false, 1, "true", true]) {
    const lobby = new LobbyClient("http://lobby.invalid", "unused", async () => Response.json({room:{id:"r1"}, short_header:value, token:"rt1.t"}));
    assert.equal((await lobby.joinRoom("r1", {game:"party"})).shortHeader, value === true ? true : undefined);
    assert.equal((await lobby.createRoom({game:"party", mode:"a"})).shortHeader, value === true ? true : undefined);
  }
});

test("short header: unsolicited, wrong-direction, corrupt and repeated accepts cannot negotiate; raw control cannot forge", async t => {
  for (const [opts, input] of [
    [{}, accept], [{shortHeader:true}, offer], [{shortHeader:true}, tiny],
    [{shortHeader:true}, encodeFrame(control(73, 1, Uint8Array.of(1)))],
    [{shortHeader:true}, encodeFrame(control(73, 0))], [{shortHeader:true}, encodeFrame(control(73, 0, Uint8Array.of(2)))],
    [{shortHeader:true}, encodeFrame(control(73, 0, Uint8Array.of(1,0)))], [{shortHeader:true}, Buffer.concat([accept, accept])],
  ] as const) {
    const {c, ws, ends, got} = await connect(t, opts);
    ws.close = () => ws.drop(); // adapter can notify close inline; protocol failure still wins, exactly once
    const n = ws.writes.length;
    for (const op of [73, 88, 88.5, 2**32+73]) {
      assert.equal(c.sendControl(op, 0, Uint8Array.of(1)), false);
      assert.equal(c.send(control(op, 0, Uint8Array.of(1))), false);
    }
    assert.equal(ws.writes.length, n);
    ws.drive(Buffer.concat([input, tiny])); await c.done;
    assert.deepEqual(ends.map(e => e.reason), [RelayReason.Protocol]); assert.equal(got.length, 0);
  }
  const h = sdk(t,{shortHeader:true}); const p = h.c.connect(capable);
  h.sockets[0].open(); h.sockets[0].drive(accept);
  await assert.rejects(p, RelayProtocolError);
  const precoalesced = sdk(t,{shortHeader:true}); const start = precoalesced.c.connect(capable);
  const s = precoalesced.sockets[0]; s.open(); s.drive(Buffer.concat([welcome, accept, tiny]));
  await start; await precoalesced.c.done;
  assert.equal(s.writes.length,1); assert.deepEqual(precoalesced.got,[]); assert.equal(precoalesced.ends[0].reason,RelayReason.Protocol);
});

test("short header: bad/truncated vectors close without resync or callbacks; check declared limits before body", async t => {
  for (const invalid of [...spec.invalid_hex, "0e000100", "0f000100", "16000100", "17000100", "82000100", "525304", "5253021f000000000000000000000001",
      "0801ffffffff1000", "088080808080", "08018080808080", "080101808080"]) {
    const h = await connect(t); h.ws.drive(accept); h.ws.drive(bytes(invalid));
    if (invalid === "08010102ff") { assert.equal(h.c.connected, true); h.ws.drop(); } // truncated body at EOF
    else assert.equal(h.c.connected, false, `${invalid} must fail without waiting for a body or EOF`);
    await h.c.done; assert.equal(h.ends[0].reason, RelayReason.Protocol, invalid); assert.deepEqual(h.got, [], invalid);
    h.ws.drive(tiny); assert.deepEqual(h.got, []);
  }
  for (const data of [bytes("08010105"), bytes("08010180"), encodeFrame({...logical(spec.valid[1]), payload:new Uint8Array(5)}).slice(0,16)]) {
    const h = await connect(t,{shortHeader:true,maxPayloadBytes:4});
    h.ws.drive(accept); h.ws.drive(data); // no body, snapshot allowance must not raise ordinary max
    assert.equal(h.c.connected, false); assert.equal(h.ends[0].reason, RelayReason.Protocol);
  }
  const h = await connect(t); h.ws.drive(Buffer.concat([accept, bytes("080101818004"), tiny]));
  assert.equal(h.ends[0].reason,RelayReason.Protocol); assert.deepEqual(h.got, []);
});

test("short header: dribbling bytes of an unfinished frame cannot renew the read deadline", async t => {
  const h = await connect(t,{shortHeader:true,pingIntervalMs:10,readTimeoutMs:100});
  h.ws.drive(accept);
  h.ws.drive(bytes("080101808004")); // N = 65536
  const stop = Date.now() + 1000;
  while (h.c.connected && Date.now() < stop) {
    await new Promise(r => setTimeout(r, 15));
    h.ws.drive(Uint8Array.of(0x52));
  }
  assert.equal(h.c.connected, false);
  assert.equal(h.ends[0].reason, RelayReason.Disconnected);
  assert.deepEqual(h.got,[]);
});

test("short header: canonical width transitions, all flags and 65536 bound; over-cap, control, broadcast and DL1 stay RS", async t => {
  const h = await connect(t); h.ws.drive(accept);
  for (const n of [0, 127, 128, 16383, 16384, 65536, 65537]) {
    const payload = new Uint8Array(n).fill(0x52), f = {channel:RelayChannel.Room, slot:0xffffffff, msgId:0xffffffff, flags:5, payload};
    assert.ok(h.c.send(f)); const wire = h.ws.writes.at(-1)!;
    assert.equal(wire[0], n <= 65536 ? 0x15 : 0x52);
    assert.equal(wire.length - n, n > 65536 ? 16 : n < 128 ? 12 : n < 16384 ? 13 : 14);
    h.ws.drive(wire); assert.deepEqual(h.got.pop(), f);
  }
  for (const ch of [RelayChannel.Game, RelayChannel.Room]) {
    for (let bits=0; bits<6; ++bits) {
      const f = {channel:ch, msgId:128, slot:127, flags:bits, payload:bytes("525308")};
      assert.ok(h.c.send(f)); const wire = h.ws.writes.at(-1)!; assert.equal(wire[0], (ch<<3)+bits);
      h.ws.drive(wire); assert.deepEqual(h.got.pop(), f);
      const bc = {...f,slot:0}; assert.ok(h.c.send(bc)); assert.deepEqual(h.ws.writes.at(-1), encodeFrame(bc));
    }
  }
  assert.ok(h.c.sendControl(RelayOp.Ping, 0, bytes("08")));
  assert.deepEqual(h.ws.writes.at(-1), encodeFrame(control(RelayOp.Ping,0,bytes("08"))));
  const dl = await connect(t, {shortHeader:true, delivery:{policy:"session"}}, { ...capable, delivery:"session", incarnation:"room-inc", generation:1n, token:"rt2.t" });
  assert.equal(dl.ws.writes.some(b => hex(b) === spec.offer_hex), false);
  assert.equal(new TextDecoder().decode(decodeFrame(dl.ws.writes[0]).payload), "DL1\nrt2.t");
  const social = {...logical(spec.valid[1]), channel:RelayChannel.Room};
  assert.ok(dl.c.send(social)); assert.deepEqual(dl.ws.writes.at(-1), encodeFrame(social));
  dl.ws.drive(accept); await dl.c.done; assert.equal(dl.ends[0].reason, RelayReason.Protocol);
});

test("short header: rejoin uses the new ticket, Offer and Accept; stale callbacks and partial frames do not cross sockets", async t => {
  let advertised = true;
  const lobby = new LobbyClient("http://lobby.invalid", "unused", async () => Response.json({room:{id:"r1"}, relay_addr:TICKET.relayAddr, short_header:advertised, token:"rt1.x"}));
  const h = sdk(t,{shortHeader:true},lobby); const p = h.c.connect(capable); const first = h.sockets[0]; first.open(); first.drive(welcome); await p;
  first.drive(accept); first.drive(tiny); first.drive(bytes("0801")); first.drop(); await h.c.done;
  assert.equal(h.ends[0].reason, RelayReason.Protocol); // no half-header carries over to a manual rejoin
  for (let i=1; i<=2; i++) {
    advertised = i === 1;
    const next = h.c.rejoin(); while (h.sockets.length <= i) await new Promise(r => setImmediate(r));
    const s = h.sockets[i]; s.open(); s.drive(welcome); await next;
    assert.deepEqual(s.writes.slice(1), advertised ? [offer] : []);
    const f=logical(spec.valid[2]);
    first.drive(Buffer.concat([accept, tiny, encodeFrame(f)])); first.drop(); // late transport and logical events
    assert.ok(h.c.send(f)); assert.deepEqual(s.writes.at(-1), encodeFrame(f));
    assert.equal(h.got.length,i===1?1:2);
    if (advertised) { s.drive(accept); s.drive(bytes(spec.valid[2].frame_hex)); assert.deepEqual(h.got.at(-1),f); }
    else { s.drive(encodeFrame(f)); assert.deepEqual(h.got.at(-1),f); }
    s.drop(); await h.c.done;
  }
});
