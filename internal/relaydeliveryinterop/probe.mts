import { createInterface } from 'node:readline';
import { stdin, stdout, argv } from 'node:process';
import { LobbyClient, RelayClient, type DeliveryMessage } from './ts/relay/index.js';

const [url, room, incarnation] = argv.slice(2), who='ts';
const emit = (v: object) => stdout.write(JSON.stringify(v, (_,x) => typeof x === 'bigint' ? x.toString() : x)+'\n');
const game='dl1interop', lobby = new LobbyClient(url,who);
const book = new Map<string,number>(); let position=0;
let hold=0n, release: (()=>void)|undefined;
let restored=-1n, score=0, wantGap=false, boundary:bigint|undefined, gotGap=false;
const message = (m: DeliveryMessage) => {
  const stream=m.meta.stream??'';
  if(m.kind===2)book.set(stream,(book.get(stream)??0)+1);
  if(m.kind===3 && m.body.length===3)position=m.body[2];
  emit({type:'message',who,kind:m.kind,meta:m.meta,body:Buffer.from(m.body).toString('hex'),book:book.get(stream)??0,position});
};
function recovery(m: DeliveryMessage) {
  emit({type:'authority',who,kind:m.kind,meta:m.meta,body:Buffer.from(m.body).toString('hex'),restored,score});
}
const client: RelayClient = new RelayClient(lobby,{game,delivery:{policy:'session',
  applyEvent:async m=>{
    if (hold && m.meta.cursor===hold && m.meta.stream==='arena') {
      const blocked = new Promise<void>(r=>{release=r});
      emit({type:'held',who,cursor:hold,book:book.get('arena')??0,epoch:m.meta.epoch??0n});
      await blocked;
    }
    message(m);
  },applyState:message,
  restoreCheckpoint:m=>{
    if(m.meta.stream!=='authority' || m.body.length!==4)throw Error('wrong checkpoint');
    if(wantGap && !client.delivery?.resume('authority'))throw Error('pre-restore resume not accepted locally');
    restored=m.meta.cursor??0n;score=Buffer.from(m.body).readUInt32BE();recovery(m);
  },
  replayHostEvent:m=>{
    if(m.meta.stream!=='authority'||m.meta.cursor!==restored+1n||m.body.length!==3)throw Error('noncontiguous authority effect');
    restored=m.meta.cursor;score+=m.body[2];recovery(m);
  },
  onReceipt:m=>{
    message(m);
    if(m.meta.stream!=='authority'||client.hostRole!=='candidate')return;
    if(m.meta.code==='caught_up')boundary=m.meta.cursor??0n;
    else if(m.meta.code==='gap'&&wantGap)gotGap=true;
    else return;
    if(boundary!==undefined && (!wantGap||gotGap)) {
      if(restored!==boundary||!client.delivery?.ready(m.meta.epoch??0n,boundary))throw Error('candidate could not Ready at restored boundary');
      emit({type:'ready-sent',who,epoch:m.meta.epoch??0n,cursor:boundary,score});
    }
  },
  onError:(e,m)=>{
    if(wantGap && m?.kind===12 && m.meta.stream==='authority' && m.meta.code==='gap')
      emit({type:'gap-notice',who,cursor:m.meta.cursor??0n});
    else emit({type:'error',who,reason:String(e)});
  }}});
client.onDisconnected((d)=>emit({type:'disconnected',who,reason:d.reason}));
client.onHostChanged(e=>emit({type:'changed',who,slot:e.slot,epoch:e.epoch,self:e.self}));
const ticket=await lobby.joinRoom(room,{game,transport:'ws',delivery:'session'});
if (ticket.delivery!=='session' || ticket.generation!==1n || ticket.incarnation!==incarnation || !ticket.token.startsWith('rt2.') || !ticket.relayAddr.startsWith('ws://')) throw Error('TS did not negotiate the fixture identity');
const joined=await client.connect(ticket);
if(joined.host || !client.delivery || client.delivery.seat?.room!==room) throw Error('TS delivery seat not installed');
emit({type:'ready',who,slot:joined.slot,incarnation,transport:'ws'});
for await(const cmd of createInterface({input:stdin})){
  if(cmd==='rejoin'){await client.done;const next=await client.rejoin();if(next.slot!==joined.slot || client.delivery?.seat?.incarnation!==incarnation)throw Error('TS seat changed');}
  else if(cmd==='intent'){if(!client.delivery?.submitIntent('request-ts',4103,Uint8Array.of(0,170,1)))throw Error('TS intent not sent');}
  else if(cmd.startsWith('hold '))hold=BigInt(cmd.slice(5));
  else if(cmd==='release') {if(!release)throw Error('no blocked application');hold=0n;release();release=undefined;}
  else if(cmd==='expect-gap')wantGap=true;
  else if(cmd==='commit-next') {
    if(!client.isHost||restored<0n)throw Error('unrestored or ungranted host');
    const n=restored+1n,body=Buffer.alloc(4);body.writeUInt32BE(score+Number(n));
    if(!client.delivery?.commitEvent({request:'goal-'+n,msg:4101,stream:'arena'},body))throw Error('new host did not send');
  }
  else if(cmd==='quit'){client.close();await client.done;break;} else throw Error('unknown command');
  emit({type:'done',cmd});
}
