import {test} from "node:test";
import assert from "node:assert/strict";
import {readFileSync} from "node:fs";
import {join} from "node:path";
import {DeliveryKind as K, decodeDelivery, deliveryAdmissible, encodeDelivery, RelayProtocolError, type DeliveryMeta} from "../src/relay/index.js";
import {REPO_ROOT} from "./peer.js";

const hi = 9007199254740993n, max = 0xffffffffffffffffn;
const vectors: Record<string,[K,DeliveryMeta,number[]]> = {
  intent: [K.Intent,{msg:101,request:"i-1"},[0,255,128]],
  event: [K.Event,{cursor:hi,from:3,msg:202,epoch:7n,request:"e-1",ref:"i-1",stream:"play"},[128,0,1,255]],
  latest: [K.Latest,{key:"球7:1/位置",msg:0xffffffff,target:0xffffffff,version:max,after:hi+2n},[1,82,83]],
  delta: [K.Delta,{key:"ball:7:1/pose",group:"blue",msg:203,version:hi,base:hi-1n},[175]],
  transient: [K.Transient,{msg:204,ttl:0xffffffff},[0]], applied: [K.Applied,{stream:"play",cursor:max},[]],
  resume: [K.Resume,{stream:"play",cursor:hi},[]], group:[K.Group,{group:"blue",slots:[1,3,0xffffffff]},[]],
  checkpoint:[K.Checkpoint,{stream:"play",epoch:hi,cursor:42n,generation:max},[0,123,255,0,125]],
  ready:[K.Ready,{epoch:9n,cursor:42n,generation:2n},[]], query:[K.Query,{request:"e-1"},[]],
  receipt:[K.Receipt,{request:"e-1",stream:"play",code:"committed",cursor:42n},[]],
  reject_intent:[K.RejectIntent,{ref:"i-2",from:3,epoch:9n},[]], need_full:[K.NeedFull,{key:"ball:7:1/pose",msg:203,version:12n},[]],
};
test("all 14 shared DL1 bodies encode and decode independently (no RS header)", () => {
  const rows = JSON.parse(readFileSync(join(REPO_ROOT,"client/spec/relay-delivery.json"),"utf8")) as {name:string;hex:string}[];
  assert.deepEqual(rows.map(r=>r.name).sort(), Object.keys(vectors).sort());
  for (const {name,hex} of rows) {
    const [kind,meta,b] = vectors[name]; const m = {kind,meta,body:Uint8Array.from(b)};
    assert.equal(Buffer.from(encodeDelivery(m)).toString("hex"),hex,name);
    assert.deepEqual(decodeDelivery(Uint8Array.from(Buffer.from(hex,"hex"))),m,name);
  }
});
const env = (json: string | Uint8Array, body: number[] = []) => {
  const a = typeof json === "string" ? new TextEncoder().encode(json) : json;
  return Uint8Array.of(1,K.Event,a.length>>8,a.length & 255,...a,...body);
};
test("DL1 rejects malformed envelope, duplicate/unrecognized members, non-scalar text and number coercion", () => {
  for (const b of [[],[1,2],[0,1,0,2,123,125],[1,15,0,2,123,125],[1,0,0,2,123,125],[1,2,0,3,123,125]])
    assert.throws(()=>decodeDelivery(Uint8Array.from(b)),RelayProtocolError);
  for (const s of ["", "null","[]","{}x","{} {}",'{"unknown":2}', '{"msg":1,"m\\u0073g":1}', '{"Code":"red"}', '{"__proto__":{}}',
    '{"key":"\\ud800x"}','{"group":"blue","target":1}', '{"slot":[]}', '{"slots":[1,]}','{"request":null}', '{"cursor":1}',
    ...["0.0","-0","1e0","4294967296",'"3"',"null","true"].flatMap(v=>[`{"slots":[${v}]}`,`{"ttl":${v}}`]),
    ...["01","+1","-1","1e1"," 1","1\n","１","18446744073709551616"].map(v=>JSON.stringify({epoch:v})),
    '{"key":"'+'球'.repeat(1400)+'"}', '\ufeff{}']) assert.throws(()=>decodeDelivery(env(s)),RelayProtocolError,s);
  assert.throws(()=>decodeDelivery(env(Uint8Array.of(123,34,107,101,121,34,58,34,255,34,125))),RelayProtocolError);
  const body = env(' \n{"cursor":"0","msg":7,"r\\u0065quest":"\\ud83d\\ude80","slots":[],"ttl":0} ',[0,255]);
  const d = decodeDelivery(body); body.fill(0); assert.deepEqual(encodeDelivery(d),env('{"request":"🚀","msg":7}',[0,255]));
  const maxKey = 'x'.repeat(4096-10); assert.equal(decodeDelivery(env(JSON.stringify({key:maxKey}))).meta.key,maxKey);
  for (const meta of [{version:1},{base:-1n},{epoch:max+1n},{request:"\ud800"},{from:1.5},{tag:1},{key:maxKey+"x"},{slots:[null]},{group:"blue",target:2}])
    assert.throws(()=>encodeDelivery({kind:K.Event,meta:meta as DeliveryMeta,body:new Uint8Array()}),RelayProtocolError);
});

// --- 上行准入 ---

test("local admission agrees with the relay on every shared vector", () => {
  type Row = {name:string; kind:number; meta:Record<string,unknown>; body:number; ok:boolean};
  const rows = JSON.parse(readFileSync(join(REPO_ROOT,"client/spec/relay-delivery-admission.json"),"utf8")) as Row[];
  assert.ok(rows.some(r=>r.ok) && rows.some(r=>!r.ok));
  const wide = ["epoch","cursor","version","base","after","generation"]; // 样例里 64 位整数写成十进制字符串
  const wrong:string[] = [];
  for (const {name,kind,meta,body,ok} of rows) {
    const m:Record<string,unknown> = {...meta};
    for (const k of wide) if (k in m) m[k] = BigInt(m[k] as string);
    if (deliveryAdmissible(kind,m as DeliveryMeta,body) !== ok) wrong.push(`${name}: relay admits=${ok}`);
  }
  assert.deepEqual(wrong,[]);
});
test("admission treats an unpaired surrogate as invalid text and every spelling of zero as an absent field", () => {
  const intent = {request:"i-1",msg:101};
  assert.equal(deliveryAdmissible(K.Intent,intent,3),true);
  for (const request of ["\ud83d","\udc00","i\udc00\ud83d","\ud83dx"]) assert.equal(deliveryAdmissible(K.Intent,{...intent,request},3),false,JSON.stringify(request));
  assert.equal(deliveryAdmissible(K.Intent,{...intent,request:"\ud83d\udc00"},3),true); // 成对的代理项是一个字符
  const absent:DeliveryMeta = {stream:"",key:undefined,group:"",ref:"",code:"",target:0,from:0,slots:[],ttl:0,cursor:0n,version:0n,base:0n,after:0n};
  assert.equal(deliveryAdmissible(K.Intent,{...intent,...absent},3),true);
  assert.equal(deliveryAdmissible(K.Intent,{...intent,...absent,request:""},3),false);
});
