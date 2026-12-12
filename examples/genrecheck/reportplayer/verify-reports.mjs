// Verify HTTP/JSON pagination with the same player reducer the UI imports.
// Usage: node verify-reports.mjs http://127.0.0.1:PORT report1.json report2.json
import assert from 'node:assert/strict';
import {readFile} from 'node:fs/promises';
import {Player} from './player.mjs';

const [base,...files]=process.argv.slice(2);
if(!base || !files.length) throw new Error('supply a reportplayer URL and at least one real producer JSON file');
const expected=await Promise.all(files.map(async path=>JSON.parse(await readFile(path,'utf8'))));
async function get(id,op,cursor){const r=await fetch(base+'/api/report?'+new URLSearchParams({id,op,cursor}));assert.equal(r.status,200);return r.json();}
const list=await (await fetch(base+'/api/list')).json();
const projections=r=>{const b=new Map(r.Initial.map(u=>[u.ID,u]));return [new Map(b),...r.Events.map(e=>{for(const u of e.Updates||[])b.set(u.ID,u);return new Map(b);})];};
for(const report of expected){
 const id=report.ID, states=projections(report);assert.ok(list.includes(id),id);assert.ok(report.Events.length>0,'requires a nonempty battle');
 const control=new Player();const gen=control.select(id);const start=await get(id,'checkpoint',0);assert.ok(control.install(gen,start));
 const pages=[];for(let cursor=0;cursor<report.Events.length;){const pg=await get(id,'page',cursor);assert.equal(pg.After,cursor);assert.ok(pg.Events.length>0);pages.push(pg);cursor+=pg.Events.length;}
 // First deliver the tail, then the prefix, duplicating every page. The UI must
 // not declare a result until the last logical step is applied.
 for(const pg of pages.toReversed()){assert.ok(control.accept(gen,pg));assert.ok(control.accept(gen,pg));}assert.equal(control.applied,0);assert.equal(control.result,'');assert.equal(control.received,report.Events.length);
 assert.ok(control.next());assert.deepEqual(control.units,states[control.applied]);const saved=control.applied;control.disconnect();assert.equal(control.accept(gen,pages[0]),false);
 // Drop the whole board; only ID, revision and the actually-applied cursor survive.
 const fresh=new Player(), g=fresh.select(id), cp=await get(id,'checkpoint',saved);assert.ok(fresh.install(g,cp));assert.ok(cp.BaseSeq<=saved);assert.deepEqual(fresh.units,states[cp.BaseSeq]);
 let steps=0;while(!fresh.result){if(fresh.next()){steps++;assert.deepEqual(fresh.units,states[fresh.applied]);continue;}const from=fresh.received;const pg=await get(id,'page',from);assert.ok(pg.Events.length>0,'must make progress');assert.ok(fresh.accept(g,pg));}
 assert.equal(fresh.applied,report.Events.length);assert.deepEqual(fresh.units,states.at(-1));assert.equal(fresh.result,report.Result);
 console.log(JSON.stringify({id,events:report.Events.length,pages:pages.length,reconnectApplied:saved,checkpoint:cp.BaseSeq,checkedLogicalSteps:steps,terminal:fresh.result}));
}
if(expected.length>1){const [a,b]=expected;const p=new Player();const first=p.select(a.ID),lateA=get(a.ID,'checkpoint',0),second=p.select(b.ID),lateB=get(b.ID,'checkpoint',0),third=p.select(a.ID);assert.ok(p.install(third,await get(a.ID,'checkpoint',0)));assert.equal(p.install(second,await lateB),false);assert.equal(p.install(first,await lateA),false);assert.equal(p.id,a.ID);console.log('A/B/A late responses rejected');}
