import assert from "node:assert/strict";
import { test, type TestContext } from "node:test";
import { ALL, FrameTicketError, LobbyClient, RejectCode, RelayChannel, RelayClient, RelayOp as O, RelayProtocolError, RelayReason,
  DeliveryKind as K, DeliveryTicketError, StateSource, decodeDelivery, encodeDelivery, encodeHostChanged, encodeYouAreHost,
  decodeFrame, encodeFrame, encodeRejected, encodeWelcome, type ClockFrame, type DeliveryMeta, type Disconnect, type RelayClientOptions,
  type RelayConnectTicket, type WebSocketLike } from "../src/index.js";
import { control, TICKET } from "./fake.js";

const name = "clock-60", digest = "a5".repeat(32);
const fc = {framePolicy:name, frameHz:60 as const, frameDigest:digest};
const wire = {frame_policy:name, frame_hz:60, frame_digest:digest};
const ticket = {...TICKET,...fc,token:"rt3.test"};
const tl = 0xfedcba9876543210n;
const u32 = (n: number) => { const b = Buffer.alloc(4); b.writeUInt32BE(n); return b; };
const u64 = (n: bigint) => { const b = Buffer.alloc(8); b.writeBigUInt64BE(n); return b; };
const u16 = (n: number) => { const b = Buffer.alloc(2); b.writeUInt16BE(n); return b; };
const pair = (t: bigint,n: bigint) => Buffer.concat([u64(t),u64(n)]);
const ctrl = (id: number, p: Uint8Array, slot = 0) => encodeFrame(control(id,slot,p));
const begin = (base=0n, next=1, hz=60, timeline=tl) => ctrl(74,Buffer.concat([pair(timeline,base),Uint8Array.of(hz),u32(next)]));
const item = (slot: number, seq: number, msg: number, ...bytes: number[]) => Buffer.concat([u32(slot),u32(seq),u32(msg),u16(bytes.length),Uint8Array.from(bytes)]);
const cut = (n: bigint, entries: Uint8Array[] = [], t=tl) => ctrl(75,Buffer.concat([pair(t,n),u16(entries.length),...entries]));
const key = (n: bigint, bytes: number[], t=tl) => ctrl(76,Buffer.concat([pair(t,n),Uint8Array.from(bytes)]));
const reject = (op: number, code: RejectCode, seq: bigint) => ctrl(69,encodeRejected({op,code,seq}));
const welcome = (slot=1, epoch=5n) => ctrl(1,encodeWelcome({slot,host:slot===1,hostSlot:1,epoch}),slot);
const join = (...parts: Uint8Array[]) => Buffer.concat(parts);
const hex = (b: Uint8Array) => Buffer.from(b).toString("hex");

class Sock implements WebSocketLike {
  binaryType = "arraybuffer"; readyState = 0;
  onopen: WebSocketLike["onopen"] = null; onmessage: WebSocketLike["onmessage"] = null;
  onerror: WebSocketLike["onerror"] = null; onclose: WebSocketLike["onclose"] = null;
  writes: Uint8Array[] = [];
  open() { this.readyState = 1; this.onopen?.({}); }
  recv(data: Uint8Array) { this.onmessage?.({data}); }
  send(data: Uint8Array) { this.writes.push(data.slice()); }
  close() { this.readyState = 3; queueMicrotask(() => this.onclose?.({})); }
}
function client(t: TestContext, opts: Partial<RelayClientOptions> = {}, lobby?: LobbyClient) {
  const sockets: Sock[] = [], ends: Disconnect[] = [];
  const c = new RelayClient(lobby,{game:"party",framePolicy:name,webSocket:() => { const s = new Sock(); sockets.push(s); return s; },...opts});
  c.onDisconnected(d => ends.push(d)); t.after(() => c.close());
  return {c,sockets,ends};
}
function fakeLobby(reply: () => object, requests: {body: Record<string,unknown>; url: string}[] = []) {
  return new LobbyClient("https://lobby.invalid","gt2.fake", async (input,init) => {
    requests.push({url:String(input),body:JSON.parse(String(init?.body ?? "{}"))}); return Response.json(reply());
  });
}

const valid = {room:{id:"r1",...wire},token:"rt3.test",relay_addr:TICKET.relayAddr,...wire};
test("FC1 lobby negotiates by explicit policy only on create and join; parses immutable room/ticket identity", async () => {
  const requests: {url: string; body: Record<string,unknown>}[] = [];
  const lobby = fakeLobby(() => ({...valid,short_header:true}),requests);
  for (const t of [await lobby.createRoom({game:"party",mode:"fc",framePolicy:name}),await lobby.joinRoom("r1",{game:"party",framePolicy:name})]) {
    assert.equal(t.frameDigest,digest); assert.equal(t.framePolicy,name); assert.equal(t.frameHz,60); assert.equal(t.shortHeader,undefined);
    assert.equal(t.room.framePolicy,name); assert.equal(t.room.frameDigest,digest);
  }
  assert.deepEqual(requests.map(r=>r.body),[{game:"party",mode:"fc",frame_policy:name,transport:"ws"},{game:"party",frame_policy:name,transport:"ws"}]);
  assert.deepEqual(requests.map(r=>new URL(r.url).pathname),["/rooms","/rooms/r1/join"]);
  await assert.rejects(lobby.joinRoom("r1",{game:"party"}),FrameTicketError);
  await assert.rejects(lobby.joinRoom("r1",{game:"party",framePolicy:name,delivery:"session"}),FrameTicketError);
  for (const change of [{token:"rt1.a"},{token:"rt2.a"},{frame_policy:"different"},{frame_hz:50},{frame_digest:"ab"},{frame_digest:"Z".repeat(64)},
    {room:{id:"r1",frame_hz:30}},{room:{id:"r1",frame_digest:"e1".repeat(32)}},{frame_policy:undefined},{frame_hz:undefined},{frame_digest:undefined}]) {
    await assert.rejects(fakeLobby(()=>({...valid,...change})).joinRoom("r1",{game:"party",framePolicy:name}),FrameTicketError);
  }
  const old = fakeLobby(()=>({room:{id:"r1"},token:"rt1.old"}));
  assert.equal((await old.joinRoom("r1",{game:"party"})).token,"rt1.old");
  await assert.rejects(old.joinRoom("r1",{game:"party",framePolicy:name}),FrameTicketError);
});

test("FC1 direct dial checks opt-in, token, pins and room before opening WebSocket; no implicit DL1 upgrade", async t => {
  for (const [opts, raw] of [
    [{framePolicy:undefined},ticket], [{},TICKET], [{},{...ticket,token:"rt2.no"}], [{},{...ticket,token:"rt3.a\nb"}],
    [{},{...ticket,room:{id:"r1",frameDigest:"ed".repeat(32)}}], [{frameHz:30},ticket], [{frameDigest:"00".repeat(32)},ticket],
  ] as [Partial<RelayClientOptions>,RelayConnectTicket][]) {
    const h = client(t,opts); await assert.rejects(h.c.connect(raw),FrameTicketError); assert.equal(h.sockets.length,0);
  }
  assert.throws(()=>client(t,{delivery:{policy:"recoverable"}}),FrameTicketError);
  const h = client(t,{connectTimeoutMs:30}); const p = h.c.connect(ticket); h.sockets[0].open(); h.sockets[0].recv(welcome());
  await assert.rejects(p,/timed out/); assert.equal(h.c.connected,false); // an endpoint that ignores FC1 is not success
});

test("Welcome + Begin + empty/nonempty cuts in one packet, big-endian upstreams, mixed ordinary lanes, old Key rollback+replay", async t => {
  const {c,sockets,ends} = client(t,{shortHeader:true});
  const events: string[] = [], keep = new Map<bigint,ClockFrame>(); let world = 0;
  const apply = (f: ClockFrame) => { world++; for (const e of f.inputs) world += e.body[0] ?? 0; };
  c.onClockBegin(b=>{ events.push(`begin:${b.baseFrame}`); assert.equal(b.hz,60); assert.equal(b.timeline,tl); assert.deepEqual(b.lastRequest,{timeline:0n,cursor:0n}); });
  c.onClockFrame(f=>{ events.push(`cut:${f.frame}`); keep.set(f.frame,f); apply(f); });
  c.onClockCheckpoint(k=>{ events.push(`key:${k.frame}->${k.receivedThrough}`); world=k.body[0];
    for (let n=k.frame+1n; n<=k.receivedThrough; ++n) apply(keep.get(n)!); });
  assert.equal(c.submitFrameInput(101,Uint8Array.of(2)),undefined);
  const p = c.connect(ticket), s = sockets[0]; s.open();
  assert.equal(s.writes.length,1); assert.equal(new TextDecoder().decode(decodeFrame(s.writes[0]).payload),"FC1\nrt3.test");
  const incoming = join(welcome(),begin(0n,11),cut(1n,[item(1,10,101,3),item(2,8,104,8)]),cut(2n),key(1n,[90]));
  s.recv(incoming); await p; incoming.fill(0);
  assert.deepEqual(events,["begin:0","cut:1","cut:2","key:1->2"]); assert.equal(world,91);
  assert.equal(keep.get(1n)!.inputs[1].body[0],8); // retained input bytes outlive the network message
  assert.deepEqual(s.writes.slice(1),[ctrl(91,Buffer.alloc(16))]);
  assert.equal(c.submitFrameInput(101,Uint8Array.of(9)),11);
  assert.equal(hex(decodeFrame(s.writes.at(-1)!).payload),"fedcba98765432100000000b0000006509");
  assert.equal(decodeFrame(s.writes.at(-1)!).msgId,89); assert.equal(c.clockProgress!.nextOwnSeq,12);
  assert.equal(c.submitFrameInput(101,new Uint8Array()),12);
  assert.ok(c.sendRoom(ALL,201,Uint8Array.of(42))); assert.equal(decodeFrame(s.writes.at(-1)!).channel,RelayChannel.Room);
  assert.ok(c.sendGame(2,301,Uint8Array.of(7))); assert.equal(decodeFrame(s.writes.at(-1)!).channel,RelayChannel.Game);
  assert.ok(c.publishClockCheckpoint(tl,2n,Uint8Array.of(91))); assert.deepEqual(s.writes.at(-1),ctrl(90,join(pair(tl,2n),Uint8Array.of(91))));
  assert.equal(c.publishClockCheckpoint(tl+1n,2n,Uint8Array.of(91)),false); assert.equal(c.publishClockCheckpoint(tl,3n,Uint8Array.of(91)),false);
  assert.equal(c.sendControl(2**32+89,0,new Uint8Array()),false); assert.equal(ends.length,0);
});

test("resume uses applied cursor only when explicitly supplied; rejection/awaiting-baseline, key wake-up, new timeline and new socket", async t => {
  let drift = false;
  const requests: {url:string;body:Record<string,unknown>}[] = [];
  const lobby = fakeLobby(()=>drift ? {...valid,frame_hz:30,room:{id:"r1"}} : valid, requests);
  const {c,sockets} = client(t,{},lobby); const events: string[] = [];
  c.onClockBegin(b=>events.push(`b${b.baseFrame}:${b.nextOwnSeq}`)); c.onClockFrame(f=>events.push(`f${f.frame}`)); c.onClockCheckpoint(k=>events.push(`k${k.frame}`));
  c.onRejected(r=>events.push(`reject:${r.op}:${r.code}`));
  const p = c.connect(ticket), first=sockets[0]; first.open(); first.recv(join(welcome(),begin(150n,10),reject(91,RejectCode.StaleSeq,150n))); await p;
  assert.equal(c.clockProgress!.waitingForBaseline,true); assert.equal(c.submitFrameInput(1,new Uint8Array()),undefined);
  assert.ok(c.publishClockCheckpoint(tl,150n,Uint8Array.of(2))); // host can supply its own certified world
  first.recv(join(begin(150n,10),key(150n,[2]),cut(151n))); assert.equal(c.clockProgress!.waitingForBaseline,false);
  assert.ok(c.requestClockSync(tl,150n)); assert.deepEqual(first.writes.at(-1),ctrl(91,pair(tl,150n)));
  assert.equal(c.requestClockSync(),false); assert.equal(c.submitFrameInput(1,new Uint8Array()),undefined);
  first.recv(join(begin(150n,10),key(150n,[2]),cut(151n),cut(152n))); assert.equal(c.submitFrameInput(77,new Uint8Array()),10);
  first.recv(reject(89,RejectCode.StaleSeq,10n)); assert.equal(c.submitFrameInput(1,new Uint8Array()),undefined);
  first.recv(join(begin(0n,1,60,tl+1n),cut(1n,[],tl+1n))); assert.equal(c.clockProgress!.timeline,tl+1n);
  assert.equal(c.submitFrameInput(77,new Uint8Array()),1); assert.equal(c.publishClockCheckpoint(tl,0n,new Uint8Array()),false);
  assert.deepEqual(events,["b150:10","reject:91:3","b150:10","k150","f151","b150:10","k150","f151","f152","reject:89:3","b0:1","f1"]);
  first.close(); await c.done; assert.equal(c.clockProgress,undefined);
  const again=c.rejoin(); await waitFor(()=>sockets.length===2);
  assert.equal(requests[0].body.frame_policy,name); const s=sockets[1]; s.open(); s.recv(join(welcome(3),begin(1n,25,60,tl+1n)));
  await again; assert.deepEqual(s.writes[1],ctrl(91,Buffer.alloc(16))); assert.equal(c.submitFrameInput(3,new Uint8Array()),25);
  assert.equal(c.publishClockCheckpoint(tl+1n,1n,Uint8Array.of(1)),false); // member on this new socket
  first.recv(cut(250n)); assert.equal(c.connected,true); assert.equal(c.clockProgress!.receivedThrough,1n);
  s.close(); await c.done; drift=true; await assert.rejects(c.rejoin(),FrameTicketError); assert.equal(sockets.length,2);
});

async function waitFor(ok: () => boolean): Promise<void> {
  const until = Date.now()+1000;
  while (!ok()) { assert.ok(Date.now()<until,"timed out waiting for test socket"); await new Promise(r=>setTimeout(r,1)); }
}

test("automatic rejoin pins clock identity and stops permanently when lobby returns a downgraded ticket", async t => {
  const requests: {url:string;body:Record<string,unknown>}[] = []; let fail = false;
  const lobby = fakeLobby(()=>fail ? {room:{id:"r1"},token:"rt1.downgrade"} : valid,requests);
  const {c,sockets,ends}=client(t,{reconnect:{maxAttempts:4,minBackoffMs:1,maxBackoffMs:1}},lobby);
  let notices=0; c.onReconnected(()=>notices++);
  const cp = c.connect(ticket); sockets[0].open(); sockets[0].recv(join(welcome(),begin(0n,10),cut(1n))); await cp;
  sockets[0].close(); await waitFor(()=>sockets.length===2); const s=sockets[1]; s.open();
  s.recv(join(welcome(3),begin(0n,19),cut(1n))); await waitFor(()=>notices===1);
  assert.deepEqual(s.writes[1],ctrl(91,Buffer.alloc(16))); assert.equal(c.submitFrameInput(7,Uint8Array.of(1)),19);
  fail=true; s.close(); await c.done;
  assert.equal(requests.length,2); assert.deepEqual(requests.map(r=>r.body.frame_policy),[name,name]);
  assert.equal(sockets.length,2); assert.equal(ends.at(-1)?.reconnecting,false); assert.ok(ends.at(-1)?.error instanceof FrameTicketError);
});

test("initial sync rate-limit, byte-fragmented frames, raw control observer, sequence exhaustion and stale key", async t => {
  const {c,sockets,ends}=client(t); const order: string[]=[]; c.onRejected(r=>order.push(`reject:${r.code}`));
  c.onClockBegin(b=>order.push(`begin:${b.nextOwnSeq}`)); c.onControl(74,()=>order.push("rawBegin"));
  const cp=c.connect(ticket), s=sockets[0]; s.open(); s.recv(join(welcome(),reject(91,RejectCode.TooSoon,0n))); await cp;
  assert.deepEqual(order,["reject:2"]); assert.equal(c.clockProgress,undefined); assert.ok(c.requestClockSync());
  for (const b of join(begin(0n,0xfffffffe),cut(1n),cut(2n),key(1n,[1]))) s.recv(Uint8Array.of(b));
  assert.deepEqual(order,["reject:2","begin:4294967294","rawBegin"]);
  assert.equal(c.submitFrameInput(10,new Uint8Array()),0xfffffffe); assert.equal(c.submitFrameInput(10,new Uint8Array()),undefined);
  s.recv(key(1n,[1])); await c.done; assert.equal(ends[0].reason,RelayReason.Protocol);
  const h=client(t); const p=h.c.connect(ticket); h.sockets[0].open(); h.sockets[0].recv(join(welcome(),begin(),cut(99n)));
  await assert.rejects(p,RelayProtocolError); assert.equal(h.c.connected,false);
});

test("FC1 receive fails closed on wrong direction/slot, timeline, gaps/duplicates, malformed entries and oversize; no partial callbacks", async t => {
  const badCut = (p: Uint8Array) => ctrl(75,p);
  for (const bad of [ctrl(89,Buffer.alloc(16)),ctrl(75,join(pair(tl,1n),u16(0)),4),cut(1n,[],tl+1n),cut(2n),cut(0n),
    badCut(pair(tl,1n)),badCut(join(pair(tl,1n),u16(129))),badCut(join(pair(tl,1n),u16(1),u32(0))),badCut(join(pair(tl,1n),u16(0),u16(0))),
    badCut(join(pair(tl,1n),u16(1),u32(1),u32(1),u32(1),u16(2),Uint8Array.of(4))),
    cut(1n,[item(2,4,10),item(1,2,10)]),cut(1n,[item(1,9,10),item(1,9,10)]),cut(1n,[item(1,1,0)]),
    key(1n,[]),key(0n,[],tl+1n),ctrl(76,join(pair(tl,0n),Buffer.alloc(65537)))]) {
    const {c,sockets,ends}=client(t); let frames=0; c.onClockFrame(()=>frames++);
    const p=c.connect(ticket); const s=sockets[0]; s.open(); s.recv(join(welcome(),begin())); await p;
    s.recv(join(bad,cut(1n))); await c.done; assert.equal(frames,0); assert.equal(ends[0].reason,RelayReason.Protocol);
  }
  for (const bad of [cut(1n),ctrl(74,Buffer.alloc(20)),begin(0n,1,30),begin(0n,0),begin(0n,1,60,0n)]) {
    const {c,sockets}=client(t); const p=c.connect(ticket); const s=sockets[0]; s.open(); s.recv(join(welcome(),bad));
    await assert.rejects(p,RelayProtocolError); assert.equal(c.connected,false);
  }
  const {c,sockets}=client(t); const p=c.connect(ticket); sockets[0].open(); sockets[0].recv(join(welcome(),begin())); await p;
  for (const id of [0,-1,1.25,2**32]) assert.throws(()=>c.submitFrameInput(id,new Uint8Array()),RelayProtocolError);
  assert.throws(()=>c.submitFrameInput(1,Buffer.alloc(1025)),RelayProtocolError); assert.throws(()=>c.publishClockCheckpoint(tl,0n,Buffer.alloc(65537)),RelayProtocolError);
  assert.throws(()=>c.requestClockSync(0n,1n),RelayProtocolError); assert.throws(()=>c.requestClockSync(-1n,0n),RelayProtocolError);
  assert.equal(c.submitFrameInput(1,new Uint8Array()),1); // invalid input never consumed a sequence
  assert.equal(c.sendControl(O.ClockSync,0,new Uint8Array()),false);
});

// Joint rooms use the existing DL1 envelopes. Neither FC1 progress nor a successful socket write counts as business application.
const session = {delivery:"session" as const,incarnation:"inc-A",generation:1n};
const joint = {...ticket,...session,room:{...ticket.room,...session,...fc}};
const jsonSeat = {...session,generation:"1"};
const jointJSON = {...valid,...jsonSeat,room:{...valid.room,...jsonSeat}};
const sessionOptions = {delivery:{policy:"session" as const}};
const empty = new Uint8Array();
const down = (kind: K, meta: DeliveryMeta, body: Uint8Array = empty) =>
  ctrl(O.DeliveryDown,encodeDelivery({kind,meta:{epoch:5n,generation:1n,...meta},body}));
const up = (s: Sock, kind: K) => s.writes.map(bytes=>decodeFrame(bytes)).filter(f=>f.msgId===O.DeliveryUp).map(f=>decodeDelivery(f.payload)).filter(m=>m.kind===kind);
function latch() { let release!:()=>void; const promise = new Promise<void>(r=>release=r); return {promise,release}; }

test("joint lobby and manual tickets require both identities; refuse recoverable + FC1 without a request or socket", async t => {
  const requests: {url:string;body:Record<string,unknown>}[]=[];
  const lobby=fakeLobby(()=>({...jointJSON,short_header:true}),requests), req={game:"party",framePolicy:name,delivery:"session" as const};
  for (const got of [await lobby.createRoom({...req,mode:"mixed"}),await lobby.joinRoom("r1",req)]) {
    assert.deepEqual([got.delivery,got.incarnation,got.generation,got.framePolicy,got.frameDigest,got.frameHz,got.token,got.shortHeader],
      ["session","inc-A",1n,name,digest,60,"rt3.test",undefined]);
  }
  assert.deepEqual(requests.map(r=>r.body),[{game:"party",mode:"mixed",frame_policy:name,delivery:"session",transport:"ws"},
    {game:"party",frame_policy:name,delivery:"session",transport:"ws"}]);
  await assert.rejects(lobby.createRoom({...req,mode:"mixed",delivery:"recoverable"}),/recoverable\+FC1/);
  await assert.rejects(lobby.joinRoom("r1",{...req,delivery:"recoverable"}),/recoverable\+FC1/); assert.equal(requests.length,2);
  const old=fakeLobby(()=>({room:{id:"r1"},delivery:"recoverable",generation:"2",incarnation:"inc-B",token:"rt2.old"}));
  assert.equal((await old.joinRoom("r1",{game:"party",delivery:"recoverable"})).generation,2n);
  for (const change of [{token:"rt2.a"},{delivery:undefined},{delivery:"recoverable"},{generation:"2"},{generation:"01"},{incarnation:""},
    {frame_policy:undefined},{room:{...jointJSON.room,id:"other"}},{room:{...jointJSON.room,generation:"2"}},
    {room:{id:"r1",incarnation:"other"}},{room:{...jointJSON.room,delivery:""}},{room:{...jointJSON.room,frame_digest:"00".repeat(32)}}]) {
    await assert.rejects(fakeLobby(()=>({...jointJSON,...change})).joinRoom("r1",req),FrameTicketError);
  }
  const both=client(t,sessionOptions);
  for (const raw of [ticket,{...joint,delivery:"recoverable" as const},{...joint,generation:2n},{...joint,incarnation:""},{...joint,token:"rt2.no"},
    {...joint,room:{...joint.room,incarnation:"other"}},{...joint,room:{...joint.room,frameHz:30 as const}}]) {
    await assert.rejects(both.c.connect(raw),RelayProtocolError);
  }
  const onlyDL=client(t,{...sessionOptions,framePolicy:undefined}), onlyFC=client(t);
  await assert.rejects(onlyDL.c.connect(joint),FrameTicketError); await assert.rejects(onlyFC.c.connect(joint),DeliveryTicketError);
  assert.equal(both.sockets.length+onlyDL.sockets.length+onlyFC.sockets.length,0);
});

test("joint socket: only discrete inputs in cuts; asynchronous DL1 Event ACK/state, older Key and explicit refusals remain independent", async t => {
  const gate=latch(), log:string[]=[], rejected:unknown[]=[];
  const {c,sockets}=client(t,{shortHeader:true,delivery:{policy:"session",applyEvent:async m=>{log.push(`event:${m.meta.cursor}`);await gate.promise;},
    applyState:m=>void log.push(`state:${m.meta.version}`)}});
  c.onClockFrame(f=>log.push(`cut:${f.frame}:${f.inputs.map(i=>i.msg).join(",")}`));
  c.onClockCheckpoint(k=>log.push(`key:${k.frame}->${k.receivedThrough}`)); c.onRejected(r=>rejected.push(r));
  const cp=c.connect({...joint,shortHeader:true}),s=sockets[0]; s.open();
  assert.equal(new TextDecoder().decode(decodeFrame(s.writes[0]).payload),"FC1\nDL1\nrt3.test");
  // Event is pipelined before Begin; it must not be lost or acknowledged by the cold subscription.
  s.recv(join(welcome(),down(K.Event,{stream:"score",msg:301,cursor:1n}),begin())); await cp;
  await waitFor(()=>log.includes("event:1")); const d=c.delivery!;
  assert.deepEqual(s.writes[1],ctrl(O.ClockSync,pair(0n,0n)));
  assert.ok(d.commitEvent({request:"point-1",stream:"score",msg:301},Uint8Array.of(3)));
  assert.ok(d.publishLatest({msg:201,key:"pose",version:2n},Uint8Array.of(8)));
  assert.equal(up(s,K.Event)[0].meta.epoch,5n); assert.equal(up(s,K.Latest)[0].body[0],8);
  assert.equal(c.submitFrameInput(101,Uint8Array.of(4)),1);
  s.recv(join(down(K.Latest,{key:"pose",msg:201,version:2n}),cut(1n,[item(1,1,101,4)]),cut(2n),key(1n,[11]),reject(89,RejectCode.StaleSeq,1n)));
  assert.deepEqual(log,["event:1","cut:1:101","cut:2:","key:1->2"]); assert.deepEqual(rejected,[{op:89,code:RejectCode.StaleSeq,seq:1n}]);
  assert.equal(c.connected,true); assert.equal(c.submitFrameInput(101,empty),undefined); assert.equal(d.cursor("score"),0n); assert.equal(up(s,K.Applied).length,0);
  gate.release(); await waitFor(()=>log.includes("state:2")); assert.deepEqual(up(s,K.Applied).map(m=>m.meta.cursor),[1n]);
  const n=s.writes.length;
  assert.equal(c.sendGame(2,301,empty),false); assert.equal(c.sendRoom(ALL,201,empty),false);
  for (const channel of [RelayChannel.Game,RelayChannel.Room]) assert.equal(c.send({channel,slot:2,msgId:101,flags:1,payload:empty}),false);
  for (const op of [O.ClockSync,O.ClockInput,O.ClockPublish,O.DeliveryUp,O.DeliveryChunkUp,O.HostReady,O.Snapshot,O.Transfer,O.ShortHeaderOffer,2**32+O.DeliveryUp,456]) {
    assert.equal(c.sendControl(op,2,empty),false);
  }
  assert.equal(await c.pushSnapshot(empty),undefined); await assert.rejects(c.transfer(2,Uint8Array.of(1)),/DL1 checkpoint/);
  assert.equal(s.writes.length,n); assert.ok(c.setForeground(true)); assert.equal(decodeFrame(s.writes.at(-1)!).msgId,O.Presence);
});

test("joint takeover: new Begin/Key/tail do not restore DL1 or unlock Ready, and a DL1 grant does not reset FC1", async t => {
  const gate=latch(), entered=latch(), order:string[]=[];
  const {c,sockets}=client(t,{autoHostReady:true,delivery:{policy:"session",restoreCheckpoint:async ()=>{entered.release();await gate.promise;order.push("restore");},
    replayHostEvent:m=>void order.push(`tail:${m.meta.cursor}`),onReceipt:m=>void order.push(m.meta.code!)}});
  c.onClockBegin(b=>order.push(`begin:${b.timeline}`)); c.onClockCheckpoint(k=>order.push(`key:${k.frame}->${k.receivedThrough}`));
  const cp=c.connect(joint),s=sockets[0]; s.open();s.recv(join(welcome(2),begin(),cut(1n)));await cp;
  const old=c.delivery!, epoch=6n, next=tl+1n, a={stream:"authority",epoch};
  s.recv(ctrl(O.YouAreHost,encodeYouAreHost({epoch,source:StateSource.None,state:empty,members:[],snapshotSeq:0n,snapshotAgeMs:0}),2));
  assert.equal(old.query("stale"),false); const d=c.delivery!;
  s.recv(down(K.Checkpoint,{...a,cursor:40n}));await entered.promise;
  s.recv(join(down(K.Event,{...a,cursor:41n}),down(K.Receipt,{...a,cursor:41n,code:"caught_up"}),begin(0n,1,60,next),cut(1n,[],next),key(0n,[99],next)));
  assert.deepEqual(order,[`begin:${tl}`,`begin:${next}`,"key:0->1"]); assert.equal(c.epoch,epoch); assert.equal(c.clockProgress!.receivedThrough,1n);
  assert.equal(c.hostReady(),false); assert.equal(d.ready(epoch,41n),false); assert.equal(up(s,K.Ready).length,0); assert.equal(up(s,K.Applied).length,0);
  gate.release();await waitFor(()=>order.includes("caught_up")); assert.deepEqual(order.slice(-3),["restore","tail:41","caught_up"]);
  assert.equal(d.ready(epoch,40n),false); assert.equal(d.ready(epoch,41n),true); assert.equal(up(s,K.Ready)[0].meta.cursor,41n);
  assert.equal(c.isHost,false);s.recv(ctrl(O.HostChanged,encodeHostChanged(epoch,"next"),2));assert.equal(c.isHost,true);
  assert.equal(c.publishClockCheckpoint(tl,1n,empty),false); assert.ok(c.publishClockCheckpoint(next,1n,Uint8Array.of(7)));
  assert.equal(c.clockProgress!.receivedThrough,1n); assert.equal(up(s,K.Applied).length,0);
  assert.equal(s.writes.some(b=>decodeFrame(b).msgId===O.HostReady),false);
});

for (const automatic of [false,true]) test(`joint ${automatic ? "automatic" : "manual"} rejoin cold-subscribes, fences the old socket, pins both policies and identities`, async t => {
  let reply:object=jointJSON;const requests:{url:string;body:Record<string,unknown>}[]=[];
  const {c,sockets,ends}=client(t,{...sessionOptions,reconnect:{maxAttempts:automatic?4:0,minBackoffMs:1,maxBackoffMs:1}},fakeLobby(()=>reply,requests));
  let notices=0;c.onReconnected(()=>notices++);
  const cp=c.connect(joint),s=sockets[0];s.open();s.recv(join(welcome(2),begin(),cut(1n)));await cp;
  const old=c.delivery!;s.close();let manual:Promise<unknown>|undefined;
  if (!automatic) {await c.done;manual=c.rejoin();} await waitFor(()=>sockets.length===2);
  const s2=sockets[1];s2.open();s2.recv(join(welcome(3,6n),begin(0n,14,60,tl+1n)));if (manual) await manual; else await waitFor(()=>notices===1);
  assert.deepEqual(s2.writes[1],ctrl(O.ClockSync,pair(0n,0n)));assert.equal(old.query("old"),false);
  assert.equal(c.delivery?.seat?.slot,3); assert.equal(c.epoch,6n); assert.equal(c.submitFrameInput(101,empty),14);
  s.recv(join(cut(9n),key(0n,[77])));assert.equal(c.clockProgress!.timeline,tl+1n); assert.equal(c.connected,true);
  reply=automatic?{...jointJSON,incarnation:"inc-B",room:{...jointJSON.room,incarnation:"inc-B"}}:{...jointJSON,frame_hz:30,room:{...jointJSON.room,frame_hz:30}};
  s2.close();await c.done;
  if (automatic) assert.ok(ends.at(-1)?.error instanceof DeliveryTicketError);
  else {
    await assert.rejects(c.rejoin(),FrameTicketError);
    for (const invalid of [{...joint,incarnation:"other",room:{id:"r1"}},{...joint,frameDigest:"00".repeat(32),room:{id:"r1"}}]) {
      await assert.rejects(c.connect(invalid),RelayProtocolError);
    }
    reply=valid; await assert.rejects(c.rejoin(),FrameTicketError); // ordinary FC1 instead of joint
    reply={...jointJSON,token:"rt2.other"};await assert.rejects(c.rejoin(),FrameTicketError); // DL1 instead of joint
    reply=jointJSON;const badEpoch=c.rejoin();await waitFor(()=>sockets.length===3);
    const stale=sockets[2];stale.open();stale.recv(welcome(3,5n));await assert.rejects(badEpoch,DeliveryTicketError);assert.equal(stale.writes.length,1);
  }
  assert.equal(sockets.length,automatic?2:3); assert.equal(requests.length,automatic?2:5);
  for (const r of requests) assert.deepEqual(r.body,{game:"party",delivery:"session",frame_policy:name,transport:"ws"});
});
