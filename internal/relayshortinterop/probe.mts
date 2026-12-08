import { createInterface } from 'node:readline';
import { argv, stdin, stdout } from 'node:process';
import { LobbyClient, RelayClient, type RelayFrame } from './ts/relay/index.js';

const [url,room]=argv.slice(2), game='shortinterop';
const emit=(v:object)=>stdout.write(JSON.stringify(v)+'\n');
const lobby=new LobbyClient(url,'ts'), c=new RelayClient(lobby,{game,shortHeader:true});
const data=(f:RelayFrame)=>emit({type:'data',ch:f.channel,src:f.slot,msg:f.msgId,flags:f.flags,body:Buffer.from(f.payload).toString('hex')});
c.onGame(data); c.onRoom(data); c.onDisconnected(()=>emit({type:'disconnected'}));
const t=await lobby.joinRoom(room,{game,transport:'ws'});
if(!t.shortHeader||t.room.id!==room||!t.token.startsWith('rt1.')||!t.relayAddr.startsWith('ws://'))throw Error('wrong TS ticket');
const w=await c.connect(t); if(w.host)throw Error('unexpected TS host'); emit({type:'ready',slot:w.slot,host:w.hostSlot,room});
for await(const cmd of createInterface({input:stdin})){
  const [op,to,msg,hex]=cmd.split(' ');
  if(op==='quit'){c.close();await c.done;break;}
  else if(op==='rejoin'){await c.done;const next=await c.rejoin();if(next.slot!==w.slot||next.hostSlot!==w.hostSlot)throw Error('rejoin changed seat/host');}
  else if(op==='room'||op==='game'){
    const send=op==='room'?c.sendRoom.bind(c):c.sendGame.bind(c);
    if(!send(Number(to),Number(msg),Buffer.from(hex,'hex'),3))throw Error('send failed');
  }else throw Error('unknown command');
  emit({type:'done',cmd});
}
