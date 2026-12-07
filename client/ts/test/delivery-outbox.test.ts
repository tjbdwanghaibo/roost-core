import {test} from "node:test";
import assert from "node:assert/strict";
import {DeliveryOutbox, type DeliveryOutboxOptions} from "../src/relay/delivery-outbox.js";
import {decodeDelivery, encodeDelivery, DeliveryKind as K, type DeliveryMessage, type DeliveryMeta} from "../src/relay/delivery-codec.js";
import {RelayClient, RelayOp, RelayProtocolError, RelayReason, type RelayConnectTicket} from "../src/relay/index.js";
import {FakeRelay} from "./fake.js";

const pose = (version: bigint) => ({key:"ball:7:1/pose",stream:"play",msg:203,version});
const empty = new Uint8Array(0);
function queue(write: (m:DeliveryMessage)=>boolean, opts?:DeliveryOutboxOptions) {
  const emit = (kind:K,meta:DeliveryMeta,body=empty as Uint8Array) => write({kind,meta,body});
  return new DeliveryOutbox({ publishLatest:(m,b)=>emit(K.Latest,m,b), publishDelta:(m,b)=>emit(K.Delta,m,b),
    commitEvent:(m,b)=>emit(K.Event,m,b),submitIntent:(request,msg,b)=>emit(K.Intent,{request,msg},b),
    setGroup:(group,slots)=>emit(K.Group,{group,slots}) },opts);
}

test("one actual DL1 uplink for 12 samples, both events in order; old queue never reaches a new socket",async t=>{
  const sockets: FakeRelay[]=[];
  const c = new RelayClient(undefined,{game:"party",delivery:{policy:"session"},webSocket:()=>{
    const ws=new FakeRelay({slot:1,host:true,hostSlot:1,epoch:4n});sockets.push(ws);return ws;
  }});
  t.after(()=>c.close());
  const ticket:RelayConnectTicket={room:{id:"r",delivery:"session"},relayAddr:"ws://fake",token:"rt2.test",delivery:"session",incarnation:"r-1",generation:1n};
  await c.connect(ticket);
  const d=c.delivery!; const q=new DeliveryOutbox(d); t.after(()=>q.close());
  const writes=(s: FakeRelay)=>s.controls(RelayOp.DeliveryUp).map(f=>decodeDelivery(f.payload)).filter(m=>m.kind!==K.Resume);
  for(let i=1;i<=12;i++){const b=Buffer.from([i]);assert.ok(q.publishLatest(pose(BigInt(i)),b));b.fill(0);}
  for(const id of ["e1","e2"])assert.ok(q.commitEvent({request:id,msg:202,from:2,ref:"intent-"+id,stream:"play"},Buffer.from(id)));
  assert.deepEqual(writes(sockets[0]),[]);assert.ok(q.flush());const sent=writes(sockets[0]);
  assert.deepEqual(sent.map(m=>[m.kind,m.meta.version,m.meta.request,m.meta.epoch,m.meta.generation]),[[K.Latest,12n,undefined,4n,1n],[K.Event,undefined,"e1",4n,1n],[K.Event,undefined,"e2",4n,1n]]);
  assert.deepEqual(sent.map(m=>[...m.body]),[[12],[101,49],[101,50]]);assert.equal(q.unsettledRequests,2);
  assert.ok(q.publishLatest(pose(13n),empty));sockets[0].close();await c.done;await c.connect(ticket);
  assert.equal(q.flush(),false);assert.equal(q.pendingFrames,1);assert.deepEqual(writes(sockets[1]),[]);
});

test("scope, prerequisite changes (even switching back), group grants, Delta and Event delimit replacement",()=>{
  const sent:DeliveryMessage[]=[]; const q=queue(m=>{sent.push(m);return true;});
  const add=(v:bigint,x:DeliveryMeta={})=>assert.ok(q.publishLatest({...pose(v),...x},empty));
  // A prerequisite cursor counts one seat's stream, so only a single-seat value may carry it.
  add(1n,{group:"blue"});add(3n,{group:"blue"});add(2n,{group:"blue"});add(4n,{target:3});add(5n,{target:3,after:1n});
  add(6n,{target:3});add(7n,{group:"blue"});const slots=[2];assert.ok(q.setGroup("blue",slots));slots[0]=99;
  add(8n,{group:"blue"});assert.ok(q.publishDelta({...pose(9n),group:"blue",base:8n},empty));add(10n,{group:"blue"});
  assert.ok(q.commitEvent({msg:202,request:"e",stream:"play"},empty));add(11n,{group:"blue"});add(12n,{group:"blue"});assert.ok(q.flush());
  assert.deepEqual(sent.map(m=>m.meta.version??m.kind),[3n,4n,5n,6n,7n,K.Group,8n,9n,10n,K.Event,12n]);
  assert.deepEqual(sent[5].meta.slots,[2]);assert.equal(sent[1].meta.target,3);assert.equal(sent[2].meta.after,1n);assert.equal(sent[3].meta.after,undefined);assert.equal(sent[7].meta.base,8n);
  // A broadcast or group value with a prerequisite would wait forever at seats whose count is lower: never queued.
  for(const x of [{group:"blue"},{},{target:3,stream:""}]) assert.throws(()=>q.publishLatest({...pose(20n),...x,after:1n},empty),RelayProtocolError);
  assert.throws(()=>q.publishDelta({...pose(20n),group:"blue",after:1n,base:19n},empty),RelayProtocolError);assert.equal(q.pendingFrames,0);
  // Distinct streams/messages/object incarnations never replace; surviving full values retain sample order.
  add(13n);add(1n,{stream:"private"});add(1n,{msg:204});add(1n,{key:"ball:7:2/pose"});add(14n);assert.ok(q.flush());
  assert.deepEqual(sent.slice(-4).map(m=>[m.meta.stream,m.meta.msg,m.meta.key,m.meta.version]),[["private",203,"ball:7:1/pose",1n],["play",204,"ball:7:1/pose",1n],["play",203,"ball:7:2/pose",1n],["play",203,"ball:7:1/pose",14n]]);
});

test("frame/byte/receipt bounds; prefix success, uncertain head and untouched suffix; no implicit retry",()=>{
  for(const settle of [false,true]){
    const attempts:string[]=[];let fail=true;
    const q=queue(m=>{attempts.push(`${m.meta.request}:${m.body[0]}`);if(fail && m.meta.request==="b"){if(settle)throw Error("post-write");return false;}return true;},{maxFrames:3,maxRequests:3});
    for(const [i,id] of ["a","b","c"].entries()){const body=Uint8Array.of(i);assert.ok(q.submitIntent(id,1,body));body.fill(99);}
    assert.equal(q.submitIntent("d",1,empty),false);assert.equal(q.settle("c"),false);assert.equal(q.flush(),false);assert.equal(q.failedRequest,"b");
    assert.equal(q.pendingFrames,2);assert.ok(q.pendingBytes>0);assert.equal(q.flush(),false);assert.equal(q.settle("c"),false);assert.deepEqual(attempts,["a:0","b:1"]);
    fail=false;if(settle){assert.ok(q.settle("b"));assert.ok(q.flush());}else{assert.ok(q.retry());}
    assert.deepEqual(attempts,settle?["a:0","b:1","c:2"]:["a:0","b:1","b:1","c:2"]);assert.equal(q.pendingBytes,0);
    assert.equal(q.submitIntent("a",1,empty),false);if(!settle)assert.equal(q.submitIntent("d",1,empty),false);
    assert.ok(q.settle("a"));assert.ok(q.submitIntent("d",1,empty));q.close();assert.equal(q.flush(),false);
  }
  let last: bigint|undefined;
  const q=queue(m=>{last=m.meta.version;return true;},{maxFrames:1,maxBytes:200});assert.ok(q.publishLatest(pose(1n),empty));const n=200-q.pendingBytes;
  assert.ok(q.publishLatest(pose(2n),new Uint8Array(n)));assert.equal(q.pendingBytes,200);assert.equal(q.publishLatest(pose(3n),new Uint8Array(n+1)),false);
  assert.ok(q.flush());assert.equal(last,2n);
});

test("reentrant writer cannot admit work or replace the writing head",()=>{
  let n=0; let q:DeliveryOutbox; q=queue(()=>{assert.equal(q.pendingBytes,n);assert.equal(q.submitIntent("two",1,empty),false);assert.equal(q.flush(),false);return false;},{maxFrames:1});
  assert.ok(q.submitIntent("one",1,Uint8Array.of(1)));n=q.pendingBytes;assert.equal(q.flush(),false);assert.equal(q.pendingBytes,n);assert.equal(q.failedRequest,"one");q.close();
});

test("clock drains trailing value without new input; failure stops future ticks",t=>{
  t.mock.timers.enable({apis:["setTimeout"]}); const seen:bigint[]=[];
  const q=queue(m=>{seen.push(m.meta.version!);return m.meta.version!==3n;},{intervalMs:16});
  assert.ok(q.publishLatest(pose(1n),empty));t.mock.timers.tick(15);assert.ok(q.publishLatest(pose(2n),empty));t.mock.timers.tick(1);assert.deepEqual(seen,[2n]);
  assert.ok(q.publishLatest(pose(3n),empty));t.mock.timers.tick(16);assert.ok(q.failure);t.mock.timers.tick(1000);assert.equal(q.flush(),false);assert.deepEqual(seen,[2n,3n]);q.close();
});

// A host on a live fake relay (term 4, session room): the outbox is built on its real handle.
async function hosted(t: {after(fn:()=>void):void}) {
  const sockets: FakeRelay[]=[];
  const client = new RelayClient(undefined,{game:"party",delivery:{policy:"session"},webSocket:()=>{
    const ws=new FakeRelay({slot:1,host:true,hostSlot:1,epoch:4n});sockets.push(ws);return ws;
  }});
  t.after(()=>client.close());
  await client.connect({room:{id:"r",delivery:"session"},relayAddr:"ws://fake",token:"rt2.test",delivery:"session",incarnation:"r-1",generation:1n});
  const sent=()=>sockets[0].controls(RelayOp.DeliveryUp).map(f=>decodeDelivery(f.payload)).filter(m=>m.kind!==K.Resume);
  return {client,ws:sockets[0],sent};
}

test("a publication the handle can never send is refused when queued, with the handle's own error, and holds nothing",async t=>{
  const {client,ws,sent}=await hosted(t);
  const q=new DeliveryOutbox(client.delivery!); t.after(()=>q.close());
  const idle=()=>assert.deepEqual([q.pendingFrames,q.pendingBytes,q.unsettledRequests],[0,0,0]);
  // An event cannot be chunked: over the 64 KiB frame limit it could only ever freeze the head.
  assert.throws(()=>q.commitEvent({request:"big",msg:202,stream:"play"},new Uint8Array(70_000)),RelayProtocolError);idle();
  // A full value may be chunked, but not past the baseline cap.
  assert.throws(()=>q.publishLatest(pose(1n),new Uint8Array(300_000)),RelayProtocolError);idle();
  // Metadata that fits on its own but not once the handle adds its term and generation: a group of 800 seats.
  const slots=Array.from({length:800},(_,i)=>1000+i);
  const header=(group:string)=>encodeDelivery({kind:K.Group,meta:{group,slots},body:empty}).length;
  const group="g".repeat(1+4096+4-header("g"));assert.equal(header(group),4100);
  assert.throws(()=>q.setGroup(group,slots),/metadata exceeds 4096 bytes/);idle();
  // The host's role cannot submit an intent: not admitted, and the request ID stays free.
  assert.equal(q.submitIntent("mine",1,empty),false);idle();
  // What the handle can send is queued behind none of them and written in order.
  assert.ok(q.publishLatest(pose(2n),new Uint8Array(1000)));assert.ok(q.commitEvent({request:"e1",msg:202,stream:"play"},empty));
  assert.ok(q.flush());assert.equal(q.failure,undefined);
  assert.deepEqual(sent().map(m=>[m.kind,m.meta.version??m.meta.request]),[[K.Latest,2n],[K.Event,"e1"]]);
  // An expired handle admits nothing more.
  ws.close();await client.done;
  assert.equal(q.publishLatest(pose(3n),empty),false);assert.equal(q.pendingFrames,0);
});

test("closing the outbox from the disconnect its own failed write reports abandons the queue",async t=>{
  const {client,ws}=await hosted(t);
  const q=new DeliveryOutbox(client.delivery!);
  const seen:unknown[]=[];
  client.onDisconnected(d=>{try{q.close();seen.push(RelayReason[d.reason]);}catch(e){seen.push((e as Error).message);}});
  assert.ok(q.publishLatest(pose(1n),empty));assert.ok(q.commitEvent({request:"e1",msg:202,stream:"play"},empty));
  ws.send=()=>{throw new Error("socket gone");};
  assert.equal(q.flush(),false);
  assert.deepEqual(seen,["Disconnected"]);assert.deepEqual([q.pendingFrames,q.pendingBytes,q.unsettledRequests],[0,0,0]);
  assert.equal(q.retry(),false);assert.equal(q.publishLatest(pose(2n),empty),false);await client.done;
});
