import { createInterface } from 'node:readline';
import { stdin, stdout, argv } from 'node:process';
import { LobbyClient, RelayClient, type DeliveryMessage } from './ts/relay/index.js';
const [url, room, incarnation] = argv.slice(2), who='ts';
const emit = (v: object) => stdout.write(JSON.stringify(v, (_,x) => typeof x === 'bigint' ? x.toString() : x)+'\n');
const game='dl1interop', lobby = new LobbyClient(url,who);
const book = new Map<string,number>(); let position=0;
const message = (m: DeliveryMessage) => {
  const stream=m.meta.stream??'';
  if(m.kind===2)book.set(stream,(book.get(stream)??0)+1);
  if(m.kind===3 && m.body.length===3)position=m.body[2];
  emit({type:'message',who,kind:m.kind,meta:m.meta,body:Buffer.from(m.body).toString('hex'),book:book.get(stream)??0,position});
};
const client = new RelayClient(lobby,{game,delivery:{policy:'session',applyEvent:message,applyState:message,onReceipt:message,
  onError:(e)=>emit({type:'error',reason:String(e)})}});
client.onDisconnected((d)=>emit({type:'disconnected',who,reason:d.reason}));
const ticket=await lobby.joinRoom(room,{game,transport:'ws',delivery:'session'});
if (ticket.delivery!=='session' || ticket.generation!==1n || ticket.incarnation!==incarnation || !ticket.token.startsWith('rt2.') || !ticket.relayAddr.startsWith('ws://')) throw Error('TS did not negotiate the fixture identity');
const joined=await client.connect(ticket);
if(joined.host || !client.delivery || client.delivery.seat?.room!==room) throw Error('TS delivery seat not installed');
emit({type:'ready',who,slot:joined.slot,incarnation,transport:'ws'});
for await(const cmd of createInterface({input:stdin})){
  if(cmd==='rejoin'){await client.done;const next=await client.rejoin();if(next.slot!==joined.slot || client.delivery?.seat?.incarnation!==incarnation)throw Error('TS seat changed');}
  else if(cmd==='intent'){if(!client.delivery?.submitIntent('request-ts',4103,Uint8Array.of(0,170,1)))throw Error('TS intent not sent');}
  else if(cmd==='quit'){client.close();await client.done;break;} else throw Error(cmd);
  emit({type:'done',cmd});
}
