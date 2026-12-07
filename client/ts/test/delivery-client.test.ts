import {test, type TestContext} from "node:test";
import assert from "node:assert/strict";
import {DeliveryKind as K, decodeDelivery, encodeDelivery, encodeDeliveryChunks, DeliveryChunkReader, RelayClient, RelayOp, RelayChannel, RelayReason,
  encodeEpoch, encodeHostChanged, encodeYouAreHost, StateSource, LobbyClient, LocalRunner, WebHost, RelayProtocolError,
  type DeliveryOptions, type DeliveryMeta, type Disconnect, type RelayConnectTicket, type RelayClientOptions} from "../src/index.js";
import {DeliveryConnection} from "../src/relay/delivery.js";
import {DeliveryOutbox} from "../src/relay/delivery-outbox.js";
import {control,FakeRelay,sleep} from "./fake.js";

const high = 9007199254740993n;
const ticket: RelayConnectTicket = {room:{id:"dx",delivery:"recoverable"}, token:"rt2.signed",relayAddr:"ws://fake/relay",delivery:"recoverable",incarnation:"A",generation:high};
const empty = new Uint8Array(0);
function deferred() { let resolve!: () => void; const promise = new Promise<void>(r=>resolve=r); return {resolve,promise}; }
const drain = () => sleep(0);
function lobbyFake() {
  const requests: {url:string; body: Record<string,unknown>}[] = [];
  const json = {room:{id:"dx",delivery:"recoverable"},token:ticket.token,relay_addr:ticket.relayAddr,
    delivery:"recoverable",incarnation:"A",generation:String(high),expires_at:0};
  const lobby = new LobbyClient("http://lobby","gt2.test",async (url,opt) => {
    requests.push({url:String(url),body:JSON.parse(String(opt?.body))}); return new Response(JSON.stringify(json));
  }); return {lobby,json,requests};
}
async function setup(t: TestContext, opts: Partial<DeliveryOptions> = {}, host=false, extra:Partial<RelayClientOptions> = {}) {
  const http = lobbyFake(); const sockets: FakeRelay[]=[];
  const welcome = {epoch:0n}; // the term the fake relay announces to the next connection; a real room never goes back
  const client = new RelayClient(http.lobby, {game:"party", autoHostReady:true, ...extra,
    delivery:{policy:"recoverable",...opts},webSocket:()=>{const ws = new FakeRelay({slot:host?1:2,host,hostSlot:1,epoch:welcome.epoch}); sockets.push(ws); return ws;} });
  t.after(()=>client.close()); await client.connect(ticket); return {client,ws:sockets[0],sockets,welcome,...http};
}
const uplinks = (ws:FakeRelay,k:K) => ws.controls(RelayOp.DeliveryUp).map(f=>{assert.equal(f.slot,0);return decodeDelivery(f.payload);}).filter(m=>m.kind===k);
function down(ws:FakeRelay,k:K,meta:DeliveryMeta,body = empty) {
  ws.push(control(RelayOp.DeliveryDown,0,encodeDelivery({kind:k,meta:{generation:high,...meta},body})));
}
function candidate(ws:FakeRelay,epoch:bigint) {
  ws.push(control(RelayOp.YouAreHost,2,encodeYouAreHost({epoch,source:StateSource.None,snapshotSeq:111n,snapshotAgeMs:0,members:[],state:empty})));
}

test("create/join explicitly negotiate, parse a lossless ticket, and refuse downgrade before WS construction",async t=>{
  const {lobby,requests,json}=lobbyFake();
  assert.equal((await lobby.createRoom({game:"g",mode:"m",delivery:"recoverable"})).generation,high);
  assert.equal((await lobby.joinRoom("dx",{game:"g",delivery:"recoverable"})).incarnation,"A");
  assert.deepEqual(requests.map(r=>[r.url,r.body.delivery,r.body.transport]),[["http://lobby/rooms","recoverable","ws"],["http://lobby/rooms/dx/join","recoverable","ws"]]);
  await assert.rejects(lobby.joinRoom("dx",{game:"g"}));
  json.generation="01"; await assert.rejects(lobby.joinRoom("dx",{game:"g",delivery:"recoverable"}));
  const count={opens:0};const client = new RelayClient(undefined,{game:"g",delivery:{policy:"recoverable"},webSocket:()=>{count.opens++;throw Error();}});
  for (const patch of [{token:"rt1.bad"},{generation:0n},{generation:1 as unknown as bigint},{incarnation:""},{delivery:undefined}, {room:{id:"dx",generation:1n}}])
    await assert.rejects(client.connect({...ticket,...patch}));
  const legacy = new RelayClient(undefined,{game:"g",webSocket:()=>{count.opens++;throw Error();}});await assert.rejects(legacy.connect(ticket));assert.equal(count.opens,0);
  const {client:c,ws}=await setup(t);assert.equal(ws.token,"DL1\nrt2.signed");
  assert.equal(c.sendGame(0,1,empty),false); assert.equal(c.sendControl(RelayOp.DeliveryUp,0,empty),false);
  assert.equal(c.sendRoom(0,22,empty),true);assert.equal(ws.frames.at(-1)?.channel,RelayChannel.Room);
});

test("local state+cursor only: discovery of offline streams, apply before ACK, gap, duplicate and explicit history loss",async t=>{
  const gate=deferred(), started=deferred(), calls:bigint[]=[],errors:Error[]=[],receipt:string[]=[];
  const {ws,client}=await setup(t,{loadCursors:()=>[["play",high]],applyEvent:async m=>{calls.push(m.meta.cursor!);started.resolve();await gate.promise;},
    onError:e=>void errors.push(e),onReceipt:m=>void receipt.push(m.meta.code!)});
  assert.deepEqual(uplinks(ws,K.Resume).map(m=>[m.meta.stream??"",m.meta.cursor??0n]),[["",0n],["play",high]]);
  down(ws,K.Receipt,{code:"resume_required",stream:"offline",cursor:9999n});await drain();assert.deepEqual(uplinks(ws,K.Resume).at(-1)?.meta,{stream:"offline",generation:high});
  assert.equal(client.delivery?.cursor("offline"),0n);
  down(ws,K.Event,{stream:"play",cursor:high+1n});await started.promise;down(ws,K.Event,{stream:"play",cursor:high+1n});down(ws,K.Event,{stream:"play",cursor:high+3n});
  assert.equal(uplinks(ws,K.Applied).length,0);gate.resolve();await drain();
  assert.deepEqual(calls,[high+1n]);assert.deepEqual(uplinks(ws,K.Applied).map(m=>m.meta.cursor),[high+1n,high+1n]);assert.equal(uplinks(ws,K.Resume).at(-1)?.meta.cursor,high+1n);
  down(ws,K.Receipt,{code:"gap",stream:"play",cursor:high+100n});down(ws,K.Receipt,{code:"caught_up",stream:"play",cursor:high+100n});await drain();
  assert.equal(client.delivery?.cursor("play"),high+1n);assert.ok(errors.length>=2);assert.ok(!receipt.includes("caught_up"));
});

test("eager, discovery and reached page hints share one in-flight Resume per stream and local cursor",async t=>{
  const {ws,client}=await setup(t,{loadCursors:()=>[["arena",2n],["team",1n]],applyEvent:()=>true});
  const trail=()=>uplinks(ws,K.Resume).map(m=>[m.meta.stream??"",m.meta.cursor??0n]);
  const eager=[["",0n],["arena",2n],["team",1n]];
  assert.deepEqual(trail(),eager); // known streams do not wait for the discovery response
  const hint=(stream:string)=>down(ws,K.Receipt,{code:"resume_required",stream,cursor:high});
  hint("arena");hint("overtime");hint("team");hint("overtime");
  for(let cursor=3n;cursor<=18n;cursor++) down(ws,K.Event,{stream:"arena",cursor});
  const page=()=>down(ws,K.Receipt,{code:"resume_page",stream:"arena",cursor:18n});
  page();page();down(ws,K.Receipt,{code:"caught_up",stream:"arena",cursor:2n}); // older boundary cannot settle Resume(18)
  hint("arena");await drain();
  assert.deepEqual(trail(),[...eager,["overtime",0n],["arena",18n]]);
  assert.equal(client.delivery!.cursor("overtime"),0n);assert.equal(client.delivery!.cursor("arena"),18n);
  assert.deepEqual(uplinks(ws,K.Applied).map(m=>m.meta.cursor),Array.from({length:16},(_,i)=>BigInt(i+3)));
});

test("explicit same-point retries bypass coalescing; a new term and a new connection start fresh",async t=>{
  const {ws,client,sockets,welcome}=await setup(t,{loadCursors:()=>[["match",high]]});
  const hint=(socket:FakeRelay,epoch:bigint)=>down(socket,K.Receipt,{code:"resume_required",stream:"match",epoch});
  const epochs=(socket:FakeRelay)=>uplinks(socket,K.Resume).filter(m=>m.meta.stream==="match").map(m=>[m.meta.epoch??0n,m.meta.cursor]);
  const d=client.delivery!;assert.equal(d.resume("match"),true);assert.equal(d.resume("match"),true);
  hint(ws,0n);await drain();assert.deepEqual(epochs(ws),[[0n,high],[0n,high],[0n,high]]);
  ws.push(control(RelayOp.YouAreMember,0,encodeEpoch(1n)));assert.equal(d.resume("match"),false);
  hint(ws,0n);hint(ws,1n);hint(ws,1n);await drain();
  assert.deepEqual(epochs(ws),[[0n,high],[0n,high],[0n,high],[1n,high]]);
  welcome.epoch=1n;ws.close();await client.done;await client.rejoin();hint(sockets[1],1n);await drain();
  assert.deepEqual(epochs(sockets[1]),[[1n,high]]);
});

test("gameplay failure releases discovery without a gap replay loop; terminal receipts allow a fresh hint",async t=>{
  const stream="score",errors:Error[]=[];
  const {ws,client}=await setup(t,{loadCursors:()=>[[stream,5n]],applyEvent:()=>false,onError:e=>void errors.push(e)});
  const receipt=(code:string,cursor?:bigint)=>down(ws,K.Receipt,{stream,code,cursor});
  const hints=()=>{receipt("resume_required");receipt("resume_required");};
  const writes=()=>uplinks(ws,K.Resume).filter(m=>m.meta.stream===stream).map(m=>m.meta.cursor);
  down(ws,K.Event,{stream,cursor:6n});down(ws,K.Event,{stream,cursor:7n});down(ws,K.Event,{stream,cursor:8n});
  await drain();assert.equal(errors.length,1);assert.deepEqual(writes(),[5n]);
  hints();await drain();assert.deepEqual(writes(),[5n,5n]); // no terminal receipt needed to recover a failed apply
  // Neither an unreached page nor an unproven caught_up may advance gameplay or loop at the gap.
  for(const code of ["resume_page","caught_up"]) {
    const before=writes();receipt(code,8n);await drain();assert.deepEqual(writes(),before);
    hints();await drain();assert.deepEqual(writes(),[...before,5n]);
  }
  for(const [code,cursor] of [["caught_up",5n],["gap",99n]] as const) {
    const before=writes();receipt(code,cursor);hints();await drain();assert.deepEqual(writes(),[...before,5n]);
  }
  assert.equal(client.delivery!.cursor(stream),5n);assert.equal(uplinks(ws,K.Applied).length,0);
});

test("refused writes and throwing queue admissions neither reserve a cursor nor cancel an earlier request",async()=>{
  const stream="offline",attempts:bigint[]=[],errors:Error[]=[];
  let outcome:"refuse"|"throw"|"accept"="refuse";
  const d=new DeliveryConnection({policy:"recoverable",onError:e=>void errors.push(e)},
    ()=>({host:false,candidate:false,changing:false,epoch:0n}),m=>{
      if(m.kind!==K.Resume || m.meta.stream!==stream) return true;
      attempts.push(m.meta.cursor!);
      if(outcome==="throw") throw new Error("queue full");
      return outcome==="accept";
    });
  const hint=()=>d.receive({kind:K.Receipt,meta:{generation:high,stream,code:"resume_required"},body:empty},0);
  d.attach({delivery:"recoverable",generation:high,incarnation:"A"},"dx",{slot:2,host:false,hostSlot:1,epoch:0n});
  hint();await drain();outcome="throw";hint();await drain();outcome="accept";hint();hint();await drain();
  assert.deepEqual(attempts,[0n,0n,0n]);assert.deepEqual(errors.map(e=>e.message),["queue full"]);
  // The third write is still in flight: neither form of failed explicit retry settles it.
  outcome="refuse";assert.equal(d.resume(stream),false);outcome="accept";hint();await drain();
  assert.deepEqual(attempts,[0n,0n,0n,0n]);
  outcome="throw";assert.throws(()=>d.resume(stream),/queue full/);outcome="accept";hint();await drain();
  assert.deepEqual(attempts,[0n,0n,0n,0n,0n]);
});

test("private subscription floor: unapplied 1, revoke/rejoin, only 2 is ACKed; gap is not a floor",async t=>{
  const stream="tactics", group="red", events:bigint[]=[], resets:bigint[]=[], caught:bigint[]=[];
  const {client,ws,sockets}=await setup(t,{applyEvent:m=>{events.push(m.meta.cursor!);return m.meta.cursor===2n;},
    onReceipt:m=>{if(m.meta.stream===stream && m.meta.code==="reset")resets.push(m.meta.cursor!);
      if(m.meta.code==="caught_up")caught.push(m.meta.cursor!);}});
  const d=client.delivery!, acl=()=>{down(ws,K.Receipt,{code:"reset",group});down(ws,K.Receipt,{code:"reset",group,stream,cursor:1n});};
  down(ws,K.Event,{group,stream,cursor:1n});acl();acl();await drain(); // removal, then reauthorization (same floor)
  assert.deepEqual(resets,[1n,1n]);assert.equal(d.cursor(stream),0n);assert.equal(d.applied(stream),false);
  assert.equal(uplinks(ws,K.Resume).length,1); // only initial discovery; no private Resume on ACL notifications
  down(ws,K.Receipt,{code:"gap",stream,cursor:8n});down(ws,K.Receipt,{code:"caught_up",group,stream,cursor:1n});
  down(ws,K.Event,{group,stream,cursor:1n});await drain(); // ended prefix is not a gameplay duplicate to ACK
  assert.deepEqual(caught,[1n]);assert.deepEqual(events,[1n]);assert.equal(uplinks(ws,K.Applied).length,0);
  assert.equal(d.resume("other"),true);assert.equal(uplinks(ws,K.Resume).at(-1)?.meta.cursor??0n,0n); // floor is per stream
  assert.equal(d.resume(stream),true);assert.equal(uplinks(ws,K.Resume).at(-1)?.meta.cursor,1n);
  down(ws,K.Event,{group,stream,cursor:2n});await drain();assert.deepEqual(events,[1n,2n]);
  assert.deepEqual(uplinks(ws,K.Applied).map(x=>x.meta.cursor),[2n]);assert.equal(d.cursor(stream),2n);
  ws.close();await client.done;await client.connect({...ticket,incarnation:"B"});
  client.delivery!.resume(stream);assert.equal(uplinks(sockets[1],K.Resume).at(-1)?.meta.cursor??0n,0n); // different identity
});

test("paged subscription waits for gameplay, then explicit recovery can reach and continue the page",async t=>{
  const stream="pages";let recovered=false;
  const {client,ws}=await setup(t,{applyEvent:m=>m.meta.cursor===1n || recovered});
  const page=(cursor:bigint)=>down(ws,K.Receipt,{stream,code:cursor===0n?"resume_required":"resume_page",cursor});
  const event=(cursor:bigint)=>down(ws,K.Event,{stream,cursor});
  const writes=(k:K)=>uplinks(ws,k).filter(m=>m.meta.stream===stream).map(m=>m.meta.cursor??0n);
  page(0n);await drain();assert.deepEqual(writes(K.Resume),[0n]);
  event(1n);event(2n);event(3n);await drain();assert.deepEqual(writes(K.Resume),[0n,1n]); // gap after 2 failed
  page(3n);event(2n);event(3n);event(4n);page(4n);await drain();
  assert.deepEqual(writes(K.Resume),[0n,1n]);assert.deepEqual(writes(K.Applied),[1n]);assert.equal(client.delivery!.cursor(stream),1n);
  recovered=true;assert.equal(client.delivery!.resume(stream),true);event(2n);event(3n);event(4n);page(4n);await drain();
  assert.deepEqual(writes(K.Applied),[1n,2n,3n,4n]);assert.deepEqual(writes(K.Resume),[0n,1n,1n,4n]);
});

test("same seat missing ACL resets while offline retries a stale Resume once at the authenticated floor",async t=>{
  const stream="tactics",group="red",calls:bigint[]=[];
  const {client,ws,sockets}=await setup(t,{applyEvent:m=>{calls.push(m.meta.cursor!);return m.meta.cursor===2n;}});
  down(ws,K.Event,{group,stream,cursor:1n});await drain();ws.close();await client.done;await client.rejoin();
  const next=sockets[1],requests=()=>uplinks(next,K.Resume).filter(m=>m.meta.stream===stream).map(m=>m.meta.cursor??0n);
  assert.deepEqual(requests(),[0n]); // group changed twice offline; first Resume knows only real gameplay
  down(next,K.Receipt,{code:"reset",stream,group,cursor:1n});down(next,K.Receipt,{code:"reset",stream,group,cursor:1n});await drain();
  assert.deepEqual(requests(),[0n,1n]);assert.equal(client.delivery!.cursor(stream),0n);assert.equal(uplinks(next,K.Applied).length,0);
  down(next,K.Event,{stream,group,cursor:2n});down(next,K.Receipt,{code:"caught_up",stream,group,cursor:2n});await drain();
  assert.deepEqual(calls,[1n,2n]);assert.deepEqual(uplinks(next,K.Applied).map(m=>m.meta.cursor),[2n]);assert.deepEqual(requests(),[0n,1n]);
});

test("disconnect while apply is pending: old ACK fenced, same seat resumes from applied state; no repeat side effect",async t=>{
  const gate=deferred(), started=deferred();let calls=0;
  const {client,ws,json,sockets,requests}=await setup(t,{applyEvent:async()=>{calls++;started.resolve();await gate.promise;}});
  const old=client.delivery!; down(ws,K.Event,{stream:"s",cursor:1n});await started.promise;ws.close();await sleep(5);
  // The drop is reported once gameplay has finished the frame it was applying; its ACK cannot use the dead connection.
  gate.resolve();await client.done;assert.equal(uplinks(ws,K.Applied).length,0);
  json.generation=String(high+1n);await client.rejoin();assert.equal(old.submitIntent("old",1,empty),false);assert.equal(sockets[1].token,"DL1\nrt2.signed");
  down(sockets[1],K.Event,{stream:"s",cursor:1n,generation:high+1n});await drain();assert.equal(calls,1);
  assert.deepEqual(uplinks(sockets[1],K.Resume).map(m=>[m.meta.stream??"",m.meta.cursor??0n]),[["",0n],["s",1n]]);
  assert.equal(uplinks(sockets[1],K.Applied)[0].meta.generation,high+1n);assert.equal(requests[0].body.delivery,"recoverable");
  sockets[1].close();await client.done; json.generation=String(high);await assert.rejects(client.rejoin());json.incarnation="B";await assert.rejects(client.rejoin());assert.equal(sockets.length,2);
});

test("rejected/absent gameplay does not ACK, reset or wrong baseline demands Full, prerequisite cannot be skipped",async t=>{
  const states:bigint[]=[],errors:Error[]=[];const {client,ws}=await setup(t,{applyState:m=>void states.push(m.meta.version!),onError:e=>void errors.push(e)});
  down(ws,K.Event,{stream:"s",cursor:1n});await drain();assert.equal(uplinks(ws,K.Applied).length,0);assert.equal(client.delivery?.cursor("s"),0n);assert.equal(errors.length,1);
  const push=(k:K,v:bigint,b?:bigint,after?:bigint)=>down(ws,k,{stream:"s",msg:3,key:"ball:7",version:v,base:b,after});
  push(K.Delta,2n,1n);push(K.Latest,3n);push(K.Delta,4n,3n);push(K.Latest,3n);push(K.Delta,6n,5n);push(K.Latest,7n,undefined,4n);
  down(ws,K.Receipt,{code:"reset",key:"ball:7"});push(K.Delta,5n,4n);await drain();assert.deepEqual(states,[3n,4n]);assert.equal(uplinks(ws,K.NeedFull).length,4);
});

test("all application sends and delivery callbacks use actual relay control frames; stable IDs, roles, no invented terminal status",async t=>{
  const seen:K[]=[];const notice=(m:{kind:K})=>void seen.push(m.kind);
  const {ws,client}=await setup(t,{onIntent:notice,onTransient:notice,onNeedFull:notice,onReceipt:notice},true);
  const d=client.delivery!,state={key:"x",msg:2,version:5n};
  assert.equal(d.commitEvent({request:"e",ref:"i",from:2,msg:1,group:"g",stream:"play"},Uint8Array.of(255)),true);
  assert.equal(d.publishLatest(state,empty),true);assert.equal(d.publishDelta({...state,base:4n},empty),true);assert.equal(d.emitTransient({target:2,msg:4,ttl:3},empty),true);
  assert.equal(d.setGroup("g",[2]),true);assert.equal(d.checkpoint(high,Uint8Array.of(1)),true);assert.equal(d.rejectIntent(2,"id"),true);assert.equal(d.query("e"),true);
  assert.equal(d.submitIntent("bad",1,empty),false);assert.equal(d.ready(0n,0n),false);assert.deepEqual(seen,[]);
  assert.deepEqual(ws.controls(RelayOp.DeliveryUp).slice(1).map(f=>decodeDelivery(f.payload).kind),[K.Event,K.Latest,K.Delta,K.Transient,K.Group,K.Checkpoint,K.RejectIntent,K.Query]);
  assert.deepEqual(uplinks(ws,K.Event)[0].meta,{request:"e",stream:"play",ref:"i",from:2,msg:1,group:"g",generation:high});
  for(const k of [K.Intent,K.Transient,K.NeedFull,K.Receipt])down(ws,k,{request:"i",code:k===K.Receipt?"admitted":undefined});await drain();assert.deepEqual(seen,[K.Intent,K.Transient,K.NeedFull,K.Receipt]);
  const m=await setup(t);const md=m.client.delivery!;assert.equal(md.submitIntent("id",1,empty),true);md.submitIntent("id",1,empty);assert.deepEqual(uplinks(m.ws,K.Intent).map(v=>v.meta.request),["id","id"]);
  assert.equal(md.commitEvent({request:"x",msg:1,stream:"play"},empty),false);
});

test("WebHost never starts legacy runner nor sends HostReady during DL1 recovery; wait for applied checkpoint, tail and caught_up",async t=>{
  const {lobby,requests}=lobbyFake(), starts:unknown[]=[];const runner=new LocalRunner({restore:s=>void starts.push(s),input:()=>{},step:()=>{},snapshot:()=>empty});
  const gate=deferred(),started=deferred(), history:string[]=[];let ws!:FakeRelay;
  const web = new WebHost({lobby,account:"member",runner,storage:null,relay:{game:"g",delivery:{policy:"recoverable",restoreCheckpoint:async()=>{history.push("checkpoint");started.resolve();await gate.promise;},
    replayHostEvent:m=>void history.push(`tail:${m.meta.cursor}`),onReceipt:m=>void history.push(m.meta.code!)},webSocket:()=>ws=new FakeRelay({slot:2,host:false,hostSlot:1})}});
  t.after(()=>web.close()); await web.join("dx");assert.equal(requests[0].body.delivery,"recoverable");const c=web.client;
  const old=c.delivery!;candidate(ws,high);assert.equal(old.query("stale"),false);const d=c.delivery!;
  assert.equal(c.hostReady(high),false);assert.equal(c.sendControl(RelayOp.HostReady,0,encodeEpoch(high)),false);assert.equal(d.ready(high,40n),false);
  const meta={epoch:high,stream:"authority"};down(ws,K.Checkpoint,{...meta,cursor:40n},Uint8Array.of(1));await started.promise;
  down(ws,K.Event,{...meta,cursor:41n});down(ws,K.Receipt,{...meta,code:"caught_up",cursor:41n});assert.equal(d.ready(high,41n),false);
  gate.resolve();await drain();assert.deepEqual(history,["checkpoint","tail:41","caught_up"]);assert.deepEqual(starts,[]);assert.equal(ws.controls(RelayOp.HostReady).length,0);
  assert.equal(d.recoveredCursor,41n);assert.equal(uplinks(ws,K.Applied).length,0);assert.equal(d.ready(high,40n),false);assert.equal(d.ready(high,41n),true);assert.equal(uplinks(ws,K.Ready).length,1);assert.equal(c.isHost,false);
  ws.push(control(RelayOp.HostChanged,2,encodeHostChanged(high,"member")));assert.equal(c.isHost,true);assert.equal(web.input(1,empty),false);assert.deepEqual(starts,[]);
});

test("large Latest/Checkpoint automatic chunk transport: hash before subsequent strict event; no partial application",async t=>{
  const body=new Uint8Array(404).fill(93);const h=await setup(t,{},true,{maxPayloadBytes:120});
  const tx=h.client.delivery!;assert.equal(tx.publishLatest({key:"k",msg:2,version:high},body),true);
  assert.equal(tx.commitEvent({request:"e",msg:1,stream:"s"},empty),true);body.fill(0);
  await h.ws.waitFor("event written after hashed baseline",()=>uplinks(h.ws,K.Event).length===1);
  const chain=h.ws.frames.slice(1);assert.equal(chain.at(-1)?.msgId,86);assert.ok(chain.slice(0,-1).every(f=>f.msgId===87 && !f.slot && f.payload.length<=120));
  const reader=new DeliveryChunkReader();let restored:Uint8Array|undefined;
  for(const f of chain.slice(0,-1)){const done=reader.push(f.payload);if(done)restored=(await done.verify()).body;}
  assert.equal(restored?.length,404);assert.ok(restored?.every(n=>n===93));
  const calls:string[]=[],gate=deferred(),started=deferred();const rx=await setup(t,{applyState:async()=>{calls.push("baseline");started.resolve();await gate.promise;},applyEvent:()=>void calls.push("event")},false,{maxPayloadBytes:120});
  for(const f of chain.slice(0,-2))rx.ws.push(control(72,0,f.payload));await drain();assert.equal(calls.length,0);
  rx.ws.push(control(72,0,chain.at(-2)!.payload));down(rx.ws,K.Event,{stream:"s",cursor:1n});await started.promise;assert.deepEqual(calls,["baseline"]);assert.equal(uplinks(rx.ws,K.Applied).length,0);
  gate.resolve();await drain();assert.deepEqual(calls,["baseline","event"]);assert.equal(uplinks(rx.ws,K.Applied).length,1);
  assert.throws(()=>tx.commitEvent({request:"too-big",msg:1,stream:"s"},body),/exceeds limit/);
  const r=await setup(t,{restoreCheckpoint:()=>void calls.push("bad")},false,{maxPayloadBytes:120});candidate(r.ws,1n);
  const pieces=Array.from(await encodeDeliveryChunks(encodeDelivery({kind:K.Checkpoint,meta:{generation:high,epoch:1n,stream:"a",cursor:1n},body}),120));
  pieces.at(-1)![43]^=1;for(const p of pieces)r.ws.push(control(72,0,p));await r.client.done;assert.ok(!calls.includes("bad"));
});

test("a new partial or asynchronously restoring Checkpoint fences even an earlier verified Ready boundary",async t=>{
  const gate=deferred(), entered=deferred(), restored:bigint[]=[], replayed:bigint[]=[];
  const {client,ws}=await setup(t,{restoreCheckpoint:async m=>{
    if(m.body.length>100){entered.resolve();await gate.promise;}restored.push(m.meta.cursor!);
  },replayHostEvent:m=>void replayed.push(m.meta.cursor!)},false,{maxPayloadBytes:160});
  candidate(ws,1n);const d=client.delivery!, a={epoch:1n,stream:"authority",generation:high};
  down(ws,K.Checkpoint,{...a,cursor:3n},Uint8Array.of(1));down(ws,K.Receipt,{...a,code:"caught_up",cursor:3n});await drain();
  const parts=Array.from(await encodeDeliveryChunks(encodeDelivery({kind:K.Checkpoint,meta:{...a,cursor:10n},body:new Uint8Array(500).fill(7)}),160));
  ws.push(control(72,0,parts[0]));assert.equal(d.ready(1n,3n),false);
  for(const p of parts.slice(1))ws.push(control(72,0,p));down(ws,K.Event,{...a,cursor:11n});down(ws,K.Receipt,{...a,cursor:11n,code:"caught_up"});
  await entered.promise;assert.equal(d.ready(1n,3n),false);assert.equal(d.ready(1n,11n),false);assert.deepEqual(replayed.slice(),[]);
  gate.resolve();await drain();assert.deepEqual(restored,[3n,10n]);assert.deepEqual(replayed,[11n]);assert.equal(d.ready(1n,11n),true);
  assert.equal(uplinks(ws,K.Ready).length,1);assert.equal(ws.controls(RelayOp.HostReady).length,0);
});

test("failed recovery cannot be skipped by a tail, stale generation, caught_up or legacy HostReady",async t=>{
  const calls:K[]=[];const {client,ws}=await setup(t,{restoreCheckpoint:async()=>{throw Error("incompatible save");},
    applyEvent:m=>void calls.push(m.kind),replayHostEvent:m=>void calls.push(m.kind)});
  candidate(ws,3n);const d=client.delivery!;const meta={epoch:3n,stream:"authority"};
  down(ws,K.Checkpoint,{...meta,cursor:10n},Uint8Array.of(1));down(ws,K.Event,{...meta,cursor:11n});
  down(ws,K.Receipt,{...meta,cursor:11n,code:"caught_up"});down(ws,K.Event,{epoch:2n,stream:"play",cursor:1n});down(ws,K.Event,{epoch:3n,generation:high-1n,stream:"play",cursor:1n});
  await drain();assert.deepEqual(calls,[]);assert.equal(d.ready(3n,11n),false);assert.equal(uplinks(ws,K.Applied).length,0);
  ws.push(control(RelayOp.YouAreMember,0,encodeEpoch(4n)));assert.equal(d.query("old"),false);
});

test("wrong room, direction, outer slot and unsupported DOWN kind never enter gameplay", async t=>{
  for(const [op,slot,k] of [[86,0,K.Event],[71,1,K.Event],[71,0,K.Ready],[87,0,K.Latest]]) {
    const {ws,client}=await setup(t); const reason=deferred();client.onDisconnected(d=>{assert.equal(d.reason,RelayReason.Protocol);reason.resolve();});
    ws.push(control(op,slot,encodeDelivery({kind:k,meta:{generation:high},body:empty})));await reason.promise;
  }
});

// --- queue: coalescing and overflow ---

test("a queued Latest is replaced by a newer value of the same key, never across an Event", async t => {
  const gate=deferred(), started=deferred(), seen:string[]=[];
  const {ws}=await setup(t,{
    applyState:async m=>{seen.push(`${m.meta.key}:${m.meta.version}`);if(seen.length===1){started.resolve();await gate.promise;}},
    applyEvent:m=>void seen.push(`shot:${m.meta.cursor}`)});
  const latest=(key:string,version:bigint)=>down(ws,K.Latest,{key,msg:3,version});
  latest("ball",1n);await started.promise; // already being applied: cannot be withdrawn
  latest("ball",2n);latest("ball",3n);latest("cursor",1n);latest("ball",4n);
  down(ws,K.Event,{stream:"play",cursor:1n}); // order boundary: the position before the shot stays before it
  latest("ball",5n);latest("ball",6n);
  gate.resolve();await drain();
  assert.deepEqual(seen,["ball:1","ball:4","cursor:1","shot:1","ball:6"]);
});

test("a backlog the application cannot absorb drops the connection recoverably and resumes from the local cursor", async t => {
  const gate=deferred(), started=deferred();let calls=0;
  const {client,ws,sockets}=await setup(t,{applyEvent:async()=>{if(++calls===1){started.resolve();await gate.promise;}}},
    false,{reconnect:{maxAttempts:2,minBackoffMs:1,maxBackoffMs:2}});
  const notices:Disconnect[]=[];client.onDisconnected(d=>void notices.push(d));
  const back=new Promise<void>(resolve=>client.onReconnected(()=>resolve()));
  down(ws,K.Event,{stream:"s",cursor:1n});await started.promise;
  for(let cursor=2n;cursor<=1100n;cursor++) down(ws,K.Event,{stream:"s",cursor});
  assert.deepEqual(notices.map(d=>[RelayReason[d.reason],d.reconnecting,d.error?.name]),[["Disconnected",true,"DeliveryBacklogError"]]);
  // The reconnect does not wait for the stuck handler. The relay offers the event it was applying once more:
  // queued behind it, that copy is recognized as applied.
  await back;down(sockets[1],K.Event,{stream:"s",cursor:1n});gate.resolve();await drain();
  assert.equal(calls,1); // the backlog of the dead connection is not applied behind the caller's back
  assert.deepEqual(uplinks(sockets[1],K.Resume).map(m=>[m.meta.stream??"",m.meta.cursor??0n]),[["",0n],["s",1n]]);
  down(sockets[1],K.Event,{stream:"s",cursor:2n});down(sockets[1],K.Event,{stream:"s",cursor:3n});await drain();
  assert.equal(calls,3);assert.equal(client.delivery!.cursor("s"),3n);
});

// --- host term change ---

test("a host change during paged catch-up restarts discovery, Resume and the unconfirmed ACK under the new term", async t => {
  const {ws,client}=await setup(t,{loadCursors:()=>[["arena",2n]],applyEvent:()=>true});
  const sent=(k:K,epoch:bigint)=>uplinks(ws,k).filter(m=>(m.meta.epoch??0n)===epoch).map(m=>[m.meta.stream??"",m.meta.cursor??0n]);
  const hostChanged=(epoch:bigint)=>ws.push(control(RelayOp.HostChanged,3,encodeHostChanged(epoch,"next-host")));
  for(let cursor=3n;cursor<=18n;cursor++) down(ws,K.Event,{stream:"arena",cursor});
  down(ws,K.Receipt,{code:"resume_page",stream:"arena",cursor:18n});await drain();
  assert.deepEqual(sent(K.Resume,0n),[["",0n],["arena",2n],["arena",18n]]);
  // The relay has already moved to term 1. It refuses that Resume and the last ACKs as stale under a term this
  // seat does not know yet, and keeps the seat in catch-up: no live event will arrive until the seat asks again.
  down(ws,K.Receipt,{code:"stale",epoch:1n});hostChanged(1n);await drain();
  assert.deepEqual(sent(K.Resume,1n),[["",0n],["arena",18n]]);
  assert.deepEqual(sent(K.Applied,1n),[["arena",18n]]);
  for(const cursor of [19n,20n]) down(ws,K.Event,{stream:"arena",cursor,epoch:1n});
  down(ws,K.Receipt,{code:"caught_up",stream:"arena",cursor:20n,epoch:1n});await drain();
  assert.equal(client.delivery!.cursor("arena"),20n);assert.deepEqual(sent(K.Applied,1n).at(-1),["arena",20n]);
  // An ACK the relay has confirmed is not repeated by the next term; the cursor is still announced.
  down(ws,K.Receipt,{code:"applied",stream:"arena",cursor:20n,epoch:1n});await drain();hostChanged(2n);await drain();
  assert.deepEqual(sent(K.Resume,2n),[["",0n],["arena",20n]]);assert.deepEqual(sent(K.Applied,2n),[]);
});

test("frames received before a host change still reach gameplay in arrival order: receipts are kept and one Resume follows", async t => {
  const gate=deferred(), started=deferred(), seen:string[]=[];
  const {ws}=await setup(t,{
    applyEvent:async m=>{seen.push(`event:${m.meta.cursor}`);if(m.meta.cursor===1n){started.resolve();await gate.promise;}},
    applyState:m=>void seen.push(`state:${m.meta.version}`),
    onReceipt:m=>void seen.push(`${m.meta.code}:${m.meta.request??m.meta.stream??""}`)});
  down(ws,K.Event,{stream:"play",cursor:1n});await started.promise;
  down(ws,K.Event,{stream:"play",cursor:2n});down(ws,K.Receipt,{code:"committed",request:"intent-7"});
  down(ws,K.Latest,{key:"ball",msg:3,version:4n});down(ws,K.Event,{stream:"play",cursor:3n});
  ws.push(control(RelayOp.HostChanged,3,encodeHostChanged(1n,"next-host")));
  gate.resolve();await drain();
  assert.deepEqual(seen,["event:1","event:2","committed:intent-7","state:4","event:3"]);
  const term1=(k:K)=>uplinks(ws,k).filter(m=>m.meta.epoch===1n).map(m=>[m.meta.stream??"",m.meta.cursor??0n]);
  assert.deepEqual(term1(K.Resume),[["",0n],["play",3n]]);
  assert.deepEqual(term1(K.Applied),[["play",3n]]);
  assert.equal(uplinks(ws,K.Applied).length,1); // nothing is acknowledged on behalf of the ended term
});

// --- disconnect ---

test("frames received before the connection drops reach gameplay in arrival order before the disconnect is reported; the ACK follows on the seat's next connection", async t => {
  const gate=deferred(), started=deferred(), seen:string[]=[];
  const {ws,client,sockets}=await setup(t,{
    applyEvent:async (m,signal)=>{seen.push(`event:${m.meta.cursor}:${signal.aborted?"ended":"live"}`);if(m.meta.cursor===1n){started.resolve();await gate.promise;}},
    applyState:m=>void seen.push(`state:${m.meta.version}`),
    onReceipt:m=>void seen.push(`${m.meta.code}:${m.meta.request??m.meta.stream??""}`)},
    false,{reconnect:{maxAttempts:2,minBackoffMs:1,maxBackoffMs:2}});
  client.onDisconnected(d=>void seen.push(`disconnect:${RelayReason[d.reason]}`));
  const back=new Promise<void>(resolve=>client.onReconnected(()=>resolve()));
  down(ws,K.Event,{stream:"play",cursor:1n});await started.promise;
  down(ws,K.Event,{stream:"play",cursor:2n});down(ws,K.Receipt,{code:"committed",request:"intent-7"});
  down(ws,K.Latest,{key:"ball",msg:3,version:4n});
  ws.close();await sleep(5);gate.resolve();await back;await drain();
  // A receipt is never sent again: dropping it with the connection would lose it for good.
  assert.deepEqual(seen,["event:1:live","event:2:ended","committed:intent-7","state:4","disconnect:Disconnected"]);
  // Nothing is sent on the dead connection; the next one announces the cursor and repeats the ACK it owes.
  assert.deepEqual(uplinks(ws,K.Applied),[]);
  const next=(k:K)=>uplinks(sockets[1],k).map(m=>[m.meta.stream??"",m.meta.cursor??0n]);
  assert.deepEqual(next(K.Resume),[["",0n],["play",2n]]);assert.deepEqual(next(K.Applied),[["play",2n]]);
});

test("closing the client ends the delivery of frames still queued from a dropped connection", async t => {
  const gate=deferred(), started=deferred(), seen:string[]=[];
  const {ws,client}=await setup(t,{applyEvent:async m=>{seen.push(`event:${m.meta.cursor}`);if(m.meta.cursor===1n){started.resolve();await gate.promise;}}});
  client.onDisconnected(d=>void seen.push(`disconnect:${RelayReason[d.reason]}:${d.error?.name}`));
  down(ws,K.Event,{stream:"play",cursor:1n});await started.promise;
  down(ws,K.Event,{stream:"play",cursor:2n});down(ws,K.Event,{stream:"play",cursor:3n});
  ws.close();await sleep(5);client.close();await client.done; // does not wait for the handler that is still running
  gate.resolve();await drain();
  assert.deepEqual(seen,["event:1","disconnect:None:RelayClientClosedError"]);
});

// --- frame and baseline limits ---

test("DL1 frames respect the relay frame limit by default: a larger Latest or Checkpoint is chunked, anything else or anything over the baseline cap is refused locally", async t => {
  const frame=64*1024, h=await setup(t,{},true), tx=h.client.delivery!;
  assert.equal(tx.publishLatest({key:"k",msg:2,version:1n},new Uint8Array(100*1024).fill(7)),true);
  assert.equal(tx.checkpoint(9n,new Uint8Array(200*1024).fill(8)),true);
  assert.equal(tx.commitEvent({request:"after",msg:1,stream:"s"},empty),true);
  await h.ws.waitFor("the event written behind both baselines",()=>uplinks(h.ws,K.Event).length===1);
  assert.equal(Math.max(...h.ws.frames.map(f=>f.payload.length))<=frame,true,"a frame exceeds the 64 KiB relay limit");
  const reader=new DeliveryChunkReader(), bodies:number[]=[];
  for(const f of h.ws.controls(RelayOp.DeliveryChunkUp)){const done=reader.push(f.payload);if(done)bodies.push((await done.verify()).body.length);}
  assert.deepEqual(bodies,[100*1024,200*1024]);
  assert.throws(()=>tx.commitEvent({request:"big",msg:1,stream:"s"},new Uint8Array(frame)),RelayProtocolError); // an Event cannot be chunked
  assert.throws(()=>tx.publishLatest({key:"k",msg:2,version:2n},new Uint8Array(385*1024)),RelayProtocolError); // over the 384 KiB protocol cap
  // A relay configured with another max_payload_bytes: the DL1 frame limit follows maxFrameBytes.
  const small=await setup(t,{maxFrameBytes:200},true), carried=()=>small.ws.controls(RelayOp.DeliveryChunkUp).reduce((n,f)=>n+f.payload.length-42,0);
  assert.equal(small.client.delivery!.publishLatest({key:"k",msg:2,version:1n},new Uint8Array(500)),true);
  await small.ws.waitFor("chunks of at most 200 bytes",()=>carried()>500);
  assert.ok(small.ws.frames.every(f=>f.payload.length<=200));
  assert.throws(()=>new RelayClient(undefined,{game:"g",delivery:{policy:"session",maxFrameBytes:0}}));
});

test("a host may checkpoint a body as large as snapshotMaxBytes: the relay's envelope allowance is not counted against it", async t => {
  const h=await setup(t,{},true,{maxPayloadBytes:200,snapshotMaxBytes:1000}), tx=h.client.delivery!;
  assert.equal(tx.checkpoint(7n,new Uint8Array(1000).fill(5)),true);
  assert.throws(()=>tx.checkpoint(7n,new Uint8Array(1001)),RelayProtocolError);
  const carried=()=>h.ws.controls(RelayOp.DeliveryChunkUp).reduce((n,f)=>n+f.payload.length-42,0);
  await h.ws.waitFor("checkpoint chunks",()=>carried()>1000);
  assert.ok(carried()<=1000+8192);
});

test("a candidate restores a chunked checkpoint whose envelope exceeds snapshotMaxBytes by its metadata", async t => {
  const restored:number[]=[], reasons:string[]=[];
  const {client,ws}=await setup(t,{restoreCheckpoint:m=>void restored.push(m.body.length)},false,{maxPayloadBytes:200,snapshotMaxBytes:1000});
  client.onDisconnected(d=>void reasons.push(RelayReason[d.reason]));candidate(ws,1n);
  const meta={generation:high,epoch:1n,stream:"authority",cursor:7n};
  for(const p of await encodeDeliveryChunks(encodeDelivery({kind:K.Checkpoint,meta,body:new Uint8Array(1000).fill(5)}),200))
    ws.push(control(RelayOp.DeliveryChunkDown,0,p));
  await ws.waitFor("nothing",()=>true);await sleep(20);
  assert.deepEqual(reasons,[]);assert.deepEqual(restored,[1000]);
});

// --- candidate recovery over a paged authority tail ---

test("a candidate asks once, from its recovery cursor, for an authority event it missed and is Ready only at the boundary", async t => {
  const replayed:bigint[]=[];
  const {client,ws}=await setup(t,{restoreCheckpoint:()=>true,replayHostEvent:m=>void replayed.push(m.meta.cursor!),onError:()=>{}});
  candidate(ws,1n);const d=client.delivery!, a={epoch:1n,stream:"authority"};
  const resumes=()=>uplinks(ws,K.Resume).filter(m=>m.meta.stream==="authority").map(m=>m.meta.cursor);
  const event=(cursor:bigint)=>down(ws,K.Event,{...a,cursor});
  down(ws,K.Checkpoint,{...a,cursor:40n},Uint8Array.of(1));event(42n);event(43n);await drain(); // 41 is missing
  assert.deepEqual(resumes(),[40n]);assert.deepEqual(replayed,[]);
  // The relay replays from that cursor page by page; the recovery stream has no page receipts and needs no paging here.
  event(41n);event(42n);await drain();
  assert.deepEqual(replayed,[41n,42n]);assert.deepEqual(resumes(),[40n]);
  assert.equal(d.ready(1n,42n),false); // the end of what has arrived is not the recovery boundary
  event(43n);down(ws,K.Receipt,{...a,code:"caught_up",cursor:43n});await drain();
  assert.deepEqual(resumes(),[40n]);assert.equal(d.ready(1n,43n),true);assert.equal(uplinks(ws,K.Ready).length,1);
  // The new host has just rebuilt its state from the authority log: it does not rediscover seat streams.
  ws.push(control(RelayOp.HostChanged,2,encodeHostChanged(1n,"member")));await drain();
  assert.equal(client.isHost,true);assert.equal(uplinks(ws,K.Resume).filter(m=>!m.meta.stream).length,1);
});

test("a candidate whose replay yields to the event loop absorbs the longest authority tail one room image holds", async t => {
  let replayed=0;const reasons:string[]=[];
  const {client,ws}=await setup(t,{restoreCheckpoint:()=>true,replayHostEvent:async()=>{await new Promise(r=>setImmediate(r));replayed++;}});
  client.onDisconnected(d=>void reasons.push(`${RelayReason[d.reason]}:${d.error?.name}`));
  candidate(ws,1n);const a={epoch:1n,stream:"authority"}, tail=1190n;
  // The relay pages the tail by its own send progress: nothing but the transport paces the frames.
  down(ws,K.Checkpoint,{...a,cursor:40n},Uint8Array.of(1));
  for(let n=1n;n<=tail;n++) down(ws,K.Event,{...a,cursor:40n+n,code:"play"},Uint8Array.of(1,2,3,4));
  down(ws,K.Receipt,{...a,code:"caught_up",cursor:40n+tail});
  while(replayed<Number(tail) && !reasons.length) await sleep(1);
  await drain();assert.deepEqual(reasons,[]);assert.equal(replayed,Number(tail));
  assert.equal(client.delivery!.ready(1n,40n+tail),true);
});

test("the recovery allowance ends at the relay's authority log: a candidate flooded past it is dropped like any backlog", async t => {
  const gate=deferred(), reasons:string[]=[];
  const {client,ws}=await setup(t,{restoreCheckpoint:()=>true,replayHostEvent:()=>gate.promise});
  client.onDisconnected(d=>void reasons.push(`${RelayReason[d.reason]}:${d.error?.name}`));
  candidate(ws,1n);const a={epoch:1n,stream:"authority"};
  down(ws,K.Checkpoint,{...a,cursor:40n},Uint8Array.of(1));
  for(let n=1n;n<=4096n;n++) down(ws,K.Event,{...a,cursor:40n+n});
  assert.deepEqual(reasons,[]);down(ws,K.Event,{...a,cursor:40n+4097n});
  assert.deepEqual(reasons,["Disconnected:DeliveryBacklogError"]);gate.resolve();
});

test("receipts for a refused handover, an invalidated baseline, a full seat and a reset after Ready reach the receipt callback and stall nothing", async t => {
  const seen:string[]=[], errors:Error[]=[], reasons:string[]=[];
  const {client,ws}=await setup(t,{applyEvent:()=>true,onReceipt:m=>void seen.push(`${m.meta.code}:${m.meta.stream??""}:${m.meta.target??0}:${m.meta.cursor??0n}`),
    onError:e=>void errors.push(e)},true);
  client.onDisconnected(d=>void reasons.push(RelayReason[d.reason]));
  down(ws,K.Receipt,{code:"stale"});down(ws,K.Receipt,{code:"not_ready"});down(ws,K.Receipt,{code:"need_checkpoint"});
  down(ws,K.Receipt,{code:"capacity",request:"e9",target:3,stream:"play"});down(ws,K.Receipt,{code:"reset",stream:"play",cursor:7n});
  down(ws,K.Event,{stream:"play",cursor:7n});down(ws,K.Event,{stream:"play",cursor:8n});await drain();
  assert.deepEqual(seen,["stale::0:0","not_ready::0:0","need_checkpoint::0:0","capacity:play:3:0","reset:play:0:7"]);
  assert.deepEqual([errors,reasons],[[],[]]);
  // The reset moved this seat's start on the stream: what lies at or below it is not owed, the next event applies.
  assert.equal(client.delivery!.cursor("play"),8n);
});

test("a gap on the recovery stream leaves the proven boundary in place: the relay will not repeat it", async t => {
  const errors:Error[]=[];let asked=false;
  const {client,ws}=await setup(t,{restoreCheckpoint:()=>{asked=client.delivery!.resume("authority");return true;},replayHostEvent:()=>true,onError:e=>void errors.push(e)});
  candidate(ws,1n);const a={epoch:1n,stream:"authority"};
  // Asked before the checkpoint was applied, the Resume carries no authority cursor: it is out of the relay's range.
  down(ws,K.Checkpoint,{...a,cursor:5n},Uint8Array.of(1));await drain();assert.equal(asked,true);
  assert.deepEqual(uplinks(ws,K.Resume).filter(m=>m.meta.stream==="authority").map(m=>m.meta.cursor??0n),[0n]);
  down(ws,K.Event,{...a,cursor:6n});down(ws,K.Receipt,{...a,code:"caught_up",cursor:6n});
  // The relay answers that Resume with gap(checkpoint cursor): it replays nothing and its boundary at 6 stands.
  down(ws,K.Receipt,{...a,code:"gap",cursor:5n});await drain();
  assert.equal(client.delivery!.cursor("authority"),0n); // recovery progress is not a seat cursor
  down(ws,K.Receipt,{...a,code:"reset",cursor:5n});await drain(); // nor does a reset withdraw the boundary
  assert.equal(client.delivery!.ready(1n,6n),true);assert.deepEqual(uplinks(ws,K.Ready).map(m=>m.meta.cursor),[6n]);
  assert.equal(errors.length,1); // the gap itself is still reported
});

test("a candidate readies again on a boundary the relay gives anew; a tail it has not applied is never a boundary", async t => {
  const reasons:string[]=[];
  const start=async()=>{
    const s=await setup(t,{restoreCheckpoint:()=>true,replayHostEvent:()=>true,onError:()=>{}});
    s.client.onDisconnected(d=>void reasons.push(RelayReason[d.reason]));
    candidate(s.ws,1n);down(s.ws,K.Checkpoint,{...a,cursor:40n},Uint8Array.of(1));event(s.ws,41n);boundary(s.ws,41n);await drain();
    assert.equal(s.client.delivery!.ready(1n,41n),true);assert.equal(uplinks(s.ws,K.Ready).length,1);return s;
  };
  const a={epoch:1n,stream:"authority"};
  const event=(ws:FakeRelay,cursor:bigint)=>down(ws,K.Event,{...a,cursor}), boundary=(ws:FakeRelay,cursor:bigint)=>down(ws,K.Receipt,{...a,code:"caught_up",cursor});
  const granted=(ws:FakeRelay)=>ws.push(control(RelayOp.HostChanged,2,encodeHostChanged(1n,"member")));
  // The relay was replaying for an earlier Resume: it refuses that Ready, replays (all duplicates here) and gives
  // the boundary again. It only accepts a Ready on its latest boundary, so the earlier one does not count.
  const {client,ws}=await start();
  down(ws,K.Receipt,{code:"not_ready",epoch:1n});event(ws,41n);boundary(ws,41n);await drain();
  assert.equal(client.delivery!.ready(1n,41n),true);assert.deepEqual(uplinks(ws,K.Ready).map(m=>m.meta.cursor),[41n,41n]);
  // A longer tail moves the boundary: not ready until that tail is applied and its own boundary arrives.
  event(ws,42n);await drain();assert.equal(client.delivery!.ready(1n,42n),false);
  boundary(ws,43n);await drain();assert.equal(client.delivery!.ready(1n,42n),false);assert.equal(client.delivery!.ready(1n,43n),false);
  event(ws,43n);boundary(ws,43n);await drain();assert.equal(client.delivery!.ready(1n,43n),true);
  assert.deepEqual(uplinks(ws,K.Ready).map(m=>m.meta.cursor),[41n,41n,43n]);
  granted(ws);await drain();assert.equal(client.isHost,true);
  // The first Ready may be the one the relay accepted: a boundary repeated before the grant does not undo it.
  const other=await start();
  boundary(other.ws,41n);granted(other.ws);await drain();assert.equal(other.client.isHost,true);assert.deepEqual(reasons,[]);
});

test("a candidate's own Resume on the recovery stream starts at its recovery cursor, withdraws its boundary and leaves no seat cursor", async t => {
  const reasons:string[]=[], a={epoch:1n,stream:"authority"};
  const start=async()=>{
    const s=await setup(t,{restoreCheckpoint:()=>true,replayHostEvent:()=>true,onError:()=>{}});
    s.client.onDisconnected(d=>void reasons.push(RelayReason[d.reason]));
    candidate(s.ws,1n);down(s.ws,K.Checkpoint,{...a,cursor:40n},Uint8Array.of(1));down(s.ws,K.Event,{...a,cursor:41n});
    down(s.ws,K.Receipt,{...a,code:"caught_up",cursor:41n});await drain();
    assert.equal(s.client.delivery!.ready(1n,41n),true);return s;
  };
  const resumes=(ws:FakeRelay)=>uplinks(ws,K.Resume).map(m=>[m.meta.stream??"",m.meta.cursor??0n]);
  const {client,ws,sockets,welcome}=await start();
  assert.equal(client.delivery!.resume("authority"),true);
  assert.deepEqual(resumes(ws),[["",0n],["authority",41n]]);
  // The relay withdraws the boundary it gave when this Resume arrives, and always gives one again.
  assert.equal(client.delivery!.ready(1n,41n),false);
  down(ws,K.Receipt,{...a,code:"caught_up",cursor:41n});await drain();
  assert.equal(client.delivery!.ready(1n,41n),true);assert.deepEqual(uplinks(ws,K.Ready).map(m=>m.meta.cursor),[41n,41n]);
  // The reserved stream is not one of the seat's streams: the next connection does not ask for it.
  ws.close();await client.done;welcome.epoch=1n;await client.rejoin();await drain();
  assert.deepEqual(resumes(sockets[1]),[["",0n]]);
  // The relay may already have accepted the first Ready: the grant that follows is still a valid one.
  const other=await start();reasons.length=0;
  assert.equal(other.client.delivery!.resume("authority"),true);
  other.ws.push(control(RelayOp.HostChanged,2,encodeHostChanged(1n,"member")));await drain();
  assert.equal(other.client.isHost,true);assert.deepEqual(reasons,[]);
});

// --- protocol violations and local checks ---

test("an event without a cursor, a state without key or version and an unnamed resume_required end the session as protocol errors", async t => {
  const cases:[K,DeliveryMeta][]=[[K.Event,{stream:"s"}],[K.Latest,{key:"k",msg:1}],[K.Delta,{msg:1,version:2n,base:1n}],[K.Receipt,{code:"resume_required"}]];
  for(const [kind,meta] of cases) {
    const reasons:string[]=[];
    const {ws,client}=await setup(t,{applyEvent:()=>true,applyState:()=>true,onError:()=>{}});
    client.onDisconnected(d=>void reasons.push(RelayReason[d.reason]));
    down(ws,kind,meta);await drain();
    assert.deepEqual(reasons,["Protocol"],K[kind]);
  }
});

test("a rejoin ticket for another room identity ends the reconnect at once instead of being retried", async t => {
  const {client,ws,json,requests}=await setup(t,{},false,{reconnect:{maxAttempts:3,minBackoffMs:1,maxBackoffMs:2}});
  const last=new Promise<Disconnect>(resolve=>client.onDisconnected(d=>{if(!d.reconnecting)resolve(d);}));
  json.incarnation="B";ws.close();
  const end=await last;
  assert.equal(requests.length,1);assert.ok(end.error instanceof RelayProtocolError,String(end.error));
});

test("tickets, Welcome and YouAreHost are checked like the Go client: session generation, seat slot, epoch regression", async t => {
  let opens=0;
  const session=new RelayClient(undefined,{game:"g",delivery:{policy:"session"},webSocket:()=>{opens++;throw Error("no socket");}});
  await assert.rejects(session.connect({...ticket,delivery:"session",room:{id:"dx",delivery:"session"},generation:2n}));
  assert.equal(opens,0); // a session room never has a takeover generation
  const welcome={slot:0,host:false,hostSlot:1,epoch:0n};
  const http=lobbyFake(), sockets:FakeRelay[]=[];
  const client=new RelayClient(http.lobby,{game:"g",delivery:{policy:"recoverable"},webSocket:()=>{const ws=new FakeRelay({...welcome});sockets.push(ws);return ws;}});
  t.after(()=>client.close());
  await assert.rejects(client.connect(ticket),RelayProtocolError); // a DL1 seat always has a slot
  welcome.slot=2;await client.connect(ticket);
  sockets[1].push(control(RelayOp.HostChanged,3,encodeHostChanged(5n,"next-host")));assert.equal(client.epoch,5n);
  sockets[1].close();await client.done;
  welcome.epoch=3n;await assert.rejects(client.rejoin(),RelayProtocolError); // the same room cannot go back to an older term
  welcome.epoch=5n;await client.rejoin();
  const reasons:string[]=[];client.onDisconnected(d=>void reasons.push(RelayReason[d.reason]));
  sockets[3].push(control(RelayOp.YouAreHost,7,encodeYouAreHost({epoch:6n,source:StateSource.None,snapshotSeq:0n,snapshotAgeMs:0,members:[],state:empty})));
  assert.deepEqual(reasons,["Protocol"]);assert.equal(client.hostRole,"member"); // an offer addressed to another seat
});

test("a state's prerequisite cursor is valid only for one seat on a named stream: broadcast and group values carrying it are refused locally", async t => {
  const {client,ws}=await setup(t,{},true), d=client.delivery!, state={key:"k",msg:1,version:2n,after:1n};
  const bad:(()=>unknown)[]=[
    ()=>d.publishLatest({...state,stream:"s"},empty), // every reader of the stream
    ()=>d.publishLatest({...state,stream:"s",group:"blue"},empty),
    ()=>d.publishLatest({...state,target:2},empty), // no stream whose events the seat could count
    ()=>d.publishDelta({...state,stream:"s",group:"blue",base:1n},empty),
  ];
  for(const [i,send] of bad.entries()) assert.throws(send,RelayProtocolError,`case ${i}`);
  assert.equal(uplinks(ws,K.Latest).length+uplinks(ws,K.Delta).length,0);
  assert.equal(d.publishLatest({...state,stream:"s",target:2},empty),true);
  assert.equal(d.publishDelta({...state,stream:"s",target:2,version:3n,base:2n},empty),true);
  assert.deepEqual([...uplinks(ws,K.Latest),...uplinks(ws,K.Delta)].map(m=>[m.meta.target,m.meta.after]),[[2,1n],[2,1n]]);
});

test("sender-owned fields are checked before anything is written; an oversized unchunked baseline is a protocol error", async t => {
  const h=await setup(t,{},true), d=h.client.delivery!, before=h.ws.frames.length;
  const bad:(()=>unknown)[]=[
    ()=>d.commitEvent({request:"",msg:1,stream:"s"},empty),
    ()=>d.commitEvent({request:"e",msg:1,stream:"s",from:2},empty), // an intent verdict names both the seat and the intent
    ()=>d.commitEvent({request:"e",msg:1,stream:"s",ref:"i"},empty),
    ()=>d.publishLatest({key:"",msg:1,version:1n},empty),
    ()=>d.publishLatest({key:"k",msg:1,version:0n},empty),
    ()=>d.publishDelta({key:"k",msg:1,version:2n,base:2n},empty),
    ()=>d.emitTransient({msg:1,ttl:0},empty),
    ()=>d.setGroup("",[2]),
    ()=>d.query(""),
    ()=>d.rejectIntent(0,"i"),
    ()=>d.rejectIntent(2,""),
  ];
  for(const [i,send] of bad.entries()) assert.throws(send,RelayProtocolError,`case ${i}`);
  const m=await setup(t);assert.throws(()=>m.client.delivery!.submitIntent("",1,empty),RelayProtocolError);
  assert.equal(h.ws.frames.length,before);assert.equal(uplinks(m.ws,K.Intent).length,0);
  const states:number[]=[], reasons:string[]=[];
  const rx=await setup(t,{maxBaselineBytes:300,applyState:x=>void states.push(x.body.length)});
  rx.client.onDisconnected(x=>void reasons.push(RelayReason[x.reason]));
  down(rx.ws,K.Latest,{key:"k",msg:1,version:1n},new Uint8Array(400));await drain();
  assert.deepEqual(reasons,["Protocol"]);assert.deepEqual(states,[]);
});

test("publications the relay would reject are refused locally, directly and when queued: nothing is written", async t => {
  const h=await setup(t,{},true), d=h.client.delivery!, before=h.ws.frames.length;
  const q=new DeliveryOutbox(d); t.after(()=>q.close());
  const ball={key:"ball",stream:"play",msg:203,version:2n}, event={request:"e-1",stream:"play",msg:201};
  const noStream={...event,stream:undefined}, longKey={...ball,key:"\u7403".repeat(43)}; // 43 个字符，UTF-8 是 129 字节
  const bad:Record<string,()=>unknown>={
    "delta without a base": ()=>d.publishDelta({...ball,base:0n},empty),
    "latest without a message type": ()=>d.publishLatest({...ball,msg:0},empty),
    "latest for a seat and a group": ()=>d.publishLatest({...ball,target:2,group:"g"},empty),
    "latest with a 129-byte key": ()=>d.publishLatest(longKey,empty),
    "event without a stream": ()=>d.commitEvent(noStream,empty),
    "event on the reserved stream": ()=>d.commitEvent({...event,stream:"authority"},empty),
    "event with a control character": ()=>d.commitEvent({...event,request:"e\n1"},empty),
    "transient above the TTL cap": ()=>d.emitTransient({msg:204,ttl:60001},empty),
    "checkpoint without a body": ()=>d.checkpoint(8n,empty),
    "checkpoint on a seat stream": ()=>d.checkpoint(8n,Uint8Array.of(1),"play"),
    "full-value request without a message type": ()=>d.needFull({key:"ball",version:2n}),
    "queued delta without a base": ()=>q.publishDelta({...ball,base:0n},empty),
    "queued latest without a message type": ()=>q.publishLatest({...ball,msg:0},empty),
    "queued latest for a seat and a group": ()=>q.publishLatest({...ball,target:2,group:"g"},empty),
    "queued latest with a 129-byte key": ()=>q.publishLatest(longKey,empty),
    "queued event without a stream": ()=>q.commitEvent(noStream,empty),
    "queued event on the reserved stream": ()=>q.commitEvent({...event,stream:"authority"},empty),
  };
  const passed=Object.entries(bad).filter(([,send])=>{
    try{send();return true;}catch(e){assert.ok(e instanceof RelayProtocolError,String(e));return false;}
  }).map(([what])=>what);
  assert.deepEqual(passed,[]);
  assert.deepEqual([q.pendingFrames,q.pendingBytes,q.unsettledRequests],[0,0,0]);assert.equal(q.flush(),true);
  assert.equal(h.ws.frames.length,before);
  // 同样的发布写对了就照常写出：128 字节的键和正好到上限的 TTL 都在规则之内。
  assert.equal(d.publishLatest({...ball,key:"\u7403".repeat(42)+"ab"},empty),true);
  assert.equal(d.emitTransient({msg:204,ttl:60000},empty),true);
  assert.equal(d.setGroup("g",[2,3]),true);
  assert.ok(q.commitEvent(event,empty));assert.ok(q.publishDelta({...ball,version:3n,base:2n},empty));assert.ok(q.flush());
  assert.deepEqual(h.ws.controls(RelayOp.DeliveryUp).slice(1).map(f=>decodeDelivery(f.payload).kind),[K.Latest,K.Transient,K.Group,K.Event,K.Delta]);
});
