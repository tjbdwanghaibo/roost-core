import {test} from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {join} from "node:path";
import {DeliveryChunkReader, DELIVERY_BASELINE_MAX, encodeDeliveryChunks, decodeDelivery, DeliveryKind as K, RelayProtocolError} from "../src/relay/index.js";
import {REPO_ROOT} from "./peer.js";
const rows=JSON.parse(readFileSync(join(REPO_ROOT,"client/spec/relay-delivery-chunks.json"),"utf8")) as
  {name:string;max_frame_payload:number;envelope_hex:string;chunks_hex:string[]}[];
const bytes=(s:string)=>Uint8Array.from(Buffer.from(s,"hex"));
const hex=(b:Uint8Array)=>Buffer.from(b).toString("hex");
test("large baseline shared cross-language vectors: both header, segments and digest match",async()=>{
  assert.deepEqual(rows.map(r=>r.name).sort(),["checkpoint","latest"]);
  for(const r of rows){
    const env=bytes(r.envelope_hex), chunks=Array.from(await encodeDeliveryChunks(env,r.max_frame_payload));
    assert.deepEqual(chunks.map(hex),r.chunks_hex);
    const reader=new DeliveryChunkReader();for(const p of r.chunks_hex.slice(0,-1))assert.equal(reader.push(bytes(p)),undefined);
    const m=await reader.push(bytes(r.chunks_hex.at(-1)!))!.verify();assert.equal(m.kind,r.name==="latest"?K.Latest:K.Checkpoint);
    assert.deepEqual(m,decodeDelivery(env));
  }
});
test("partial baseline is discarded on deadline, offset/length/digest changes, inner/outer discrepancy and corruption",async()=>{
  const r=rows.find(v=>v.name==="latest")!;const wire=r.chunks_hex.map(bytes);let now=100;
  const reader=new DeliveryChunkReader(DELIVERY_BASELINE_MAX,()=>now);
  reader.push(wire[0]);now+=4500;reader.push(wire[1]);now+=500;assert.throws(()=>reader.push(wire[2]),RelayProtocolError);assert.equal(reader.incomplete,false);
  const changes: ((p:Uint8Array) => void)[] = [p=>p[0]++,p=>p[1]=K.Event,p=>p[1]=K.Checkpoint,p=>p[3]++,p=>p[8]++,p=>p[30]++];
  for(const bad of changes) {
    reader.push(wire[0]);const p=wire[1].slice();bad(p);assert.throws(()=>reader.push(p),RelayProtocolError);assert.equal(reader.incomplete,false);
  }
  assert.throws(()=>reader.push(wire[1]));assert.throws(()=>reader.push(wire[0].subarray(0,42)));
  assert.throws(()=>new DeliveryChunkReader(80).push(wire[0]));
  const tooBig=wire[0].slice();new DataView(tooBig.buffer).setUint32(2,DELIVERY_BASELINE_MAX+1);assert.throws(()=>reader.push(tooBig));
  for(const swapKind of [true,false]) {
    const parts=wire.map(p=>p.slice());if(swapKind)for(const p of parts)p[1]=K.Checkpoint;else parts.at(-1)![42]^=8;
    for(const p of parts.slice(0,-1))assert.equal(reader.push(p),undefined);await assert.rejects(reader.push(parts.at(-1)!)!.verify(),RelayProtocolError);
  }
  await assert.rejects(encodeDeliveryChunks(new Uint8Array(DELIVERY_BASELINE_MAX+1),100));
  await assert.rejects(encodeDeliveryChunks(Uint8Array.of(1,K.Event,0,2,123,125),100));
  await assert.rejects(encodeDeliveryChunks(bytes(r.envelope_hex),42));
});
