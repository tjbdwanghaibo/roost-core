#!/usr/bin/env python3
"""Ordinary-room SH1 interop: compare actual transport bytes and real application effects."""
import bisect
import json
from collections import defaultdict
from contextlib import ExitStack
from pathlib import Path
import signal
import struct
import sys
import tempfile
import time
import urllib.request

sys.dont_write_bytecode = True
from build import build, HERE, OLD
sys.path.insert(0, str(HERE.parent/'relaydeliveryinterop'))
from run import Actor  # existing JSONL participant driver, no changes to the DL1 fixture

OFFER = bytes.fromhex('5253021800000058000000000000000101')
ACCEPT = bytes.fromhex('5253021800000049000000000000000101')


def need(test, why):
    if not test: raise RuntimeError(why)


def canonical(short, flags, msg, slot, body):
    # Test IDs, slots and lengths fit one byte of unsigned LEB128. Independent of every production codec.
    need(max(msg, slot, len(body)) < 128, 'fixture fields not one-byte varints')
    h = bytes([flags,msg,slot,len(body)]) if short else struct.pack('>2sBBIII', b'RS', 2, flags, msg, slot, len(body))
    return h + body


def stream(rows, sock, direction):
    return [(i, bytes.fromhex(r['hex'])) for i,r in enumerate(rows)
            if r.get('type')=='wire' and r['socket']==sock and r['dir']==direction]


def frames(chunks):
    """Recover boundaries across arbitrary read/write batching; keep cross-direction byte order."""
    buf=b''.join(b for _,b in chunks); ends=[]; pos=0
    for _,b in chunks: pos+=len(b); ends.append(pos)
    def stamp(offset):
        i=bisect.bisect_right(ends,offset); return (chunks[i][0],offset-(ends[i-1] if i else 0))
    p=0
    while p<len(buf):
        start=p
        if buf[p:p+2]==b'RS':
            _,ver,flags,msg,slot,size=struct.unpack_from('>2sBBIII',buf,p); p+=16
            need(ver==2,'not RS v2')
        else:
            # Do not scan for magic after a failure. This scenario has no multibyte SH1 fields.
            flags,msg,slot,size=struct.unpack_from('BBBB',buf,p); p+=4
            need(flags in (11,19) and max(msg,slot,size)<128 and slot!=0, f'unexpected short header at {start}')
        end=p+size; need(end<=len(buf),'truncated relay frame')
        yield (flags,msg,slot,buf[p:end],buf[start:end],stamp(start),stamp(end-1)); p=end


def run(w, dll):
    apps={}; slots={}; sockets={}; sock_who={}; expected=defaultdict(list); effects=defaultdict(list)
    with ExitStack() as cleanup:
        exits={}
        def start(who,args):
            a=Actor(who,args,w); cleanup.callback(lambda: exits.update({who:a.stop()})); return a
        server=start('server',[w/'server']); ready=server.wait('listener',lambda r:r['type']=='ready'); url=ready['url']
        def connect(who,args,socket):
            a=apps[who]=start(who,args); row=a.wait('welcome',lambda r:r['type']=='ready'); slots[who]=row['slot']
            sockets[who]=socket; sock_who[socket]=who
            need(row['host']==slots['host'] and (who=='host' or row['room']==room),f'{who}: wrong host/room')
            return row['room']
        room=connect('host',[w/'host',url,'host'],'tcp1')
        connect('old',[w/'old',url,'old',room],'tcp2')
        connect('ts',['node',w/'probe.mjs',url,room],'ws1')
        connect('cs-tcp',['dotnet',dll,url,room,'cs-tcp'],'tcp3')
        connect('cs-ws',['dotnet',dll,url,room,'cs-ws'],'ws2')
        need(len(set(slots.values()))==len(slots) and min(slots.values())>0,'duplicate/invalid slots')
        # Check the advertised boolean in actual HTTP JSON, even for the pinned client's seat.
        http=urllib.request.build_opener(urllib.request.ProxyHandler({}))
        req=urllib.request.Request(url+'/rooms/'+room+'/join',data=b'{"game":"shortinterop","transport":"tcp"}',headers={'Authorization':'Bearer old','Content-Type':'application/json'})
        with http.open(req,timeout=3) as resp: t=json.load(resp)
        need(t.get('short_header') is True and t['room']['id']==room and t['token'].startswith('rt1.') and t['relay_addr']==ready['tcp'],'wrong selected relay/ordinary ticket')
        del t
        def await_bytes(who,direction,b):
            deadline=time.monotonic()+5
            while time.monotonic()<deadline:
                if b in b''.join(c for _,c in stream(server.rows[:],sockets[who],direction)):return
                time.sleep(.01)
            raise RuntimeError(f'{who}: no canonical {direction} negotiation frame on {sockets[who]}')
        for who in apps:
            if who!='old': await_bytes(who,'down',ACCEPT)

        def observed(who,ch,source,msg,body):
            row=dict(type='data',ch=ch,src=slots[source],msg=msg,flags=3,body=body.hex()); effects[who].append(row)
            apps[who].wait(f'{who} receives {msg} from {source}',lambda r:r==row)
        def leg(src,dests,target,msg,body,ch=2,pre=False,send=True):
            # Member Game may nominate a bystander; only its host is a legal recipient.
            flags=(ch<<3)|3
            expected[sockets[src],'up'].append(canonical(src!='old' and target!=0 and not pre,flags,msg,target,body))
            if send: apps[src].cmd(f'{"room" if ch==2 else "game"} {target} {msg} {body.hex()}')
            for dst in dests:
                expected[sockets[dst],'down'].append(canonical(dst!='old' and target!=0,flags,msg,slots[src],body))
                observed(dst,ch,src,msg,body)
        def direct(src,dst,msg,body,**kw): leg(src,[dst],slots[dst],msg,body,**kw)
        def broadcast(src,msg,ch=2): leg(src,[x for x in apps if x!=src],0,msg,bytes([0,255,msg]),ch)
        # All receivers consume this RS fence after Accept before testing their first eligible send.
        broadcast('old',99)
        for i,(src,dst) in enumerate(zip(('host','ts','cs-tcp','cs-ws','old'),('ts','cs-tcp','cs-ws','old','host'))):
            direct(src,dst,101+i,bytes((j*19+i)&255 for j in range(64)))
        # Application forwards the very Game it received, not a second driver-generated payload.
        apps['host'].cmd('forward '+str(slots['cs-tcp'])); body=b'\x00\xffRS'+bytes(range(60))
        leg('cs-ws',['host'],slots['old'],111,body,ch=1)
        leg('host',['cs-tcp'],slots['cs-tcp'],111,body,ch=1,send=False)
        broadcast('host',112,ch=1)

        # Reuse TS SDK instance/seat, not connection state. Only the real Welcome is passed until release.
        server.cmd('gate ws'); server.cmd('drop ws ws1'); apps['ts'].wait('actual disconnect',lambda r:r['type']=='disconnected')
        apps['ts'].cmd('rejoin'); sockets['ts']='ws3'; sock_who['ws3']='ts'
        await_bytes('ts','up',OFFER)
        direct('ts','old',113,body,pre=True)  # wait for decoded RS data at the legacy app before releasing Accept
        server.cmd('release ws ws3'); await_bytes('ts','down',ACCEPT)
        direct('old','ts',114,body); direct('ts','old',115,body)
        broadcast('ts',116); broadcast('host',117)  # drain app/wire ordering, including the first broadcaster
    # ExitStack has flushed and stopped every participant (server last); no timing-based absence check.
    need(all(v==0 for v in exits.values()),f'non-clean participant exits: {exits}')
    for who,a in apps.items():
        got=[r for r in a.rows if r['type']=='data']; need(got==effects[who],f'{who}: extra, missing, or reordered callbacks: {got!r}')
        need(not any(r['type']=='error' for r in a.rows),f'{who}: SDK error callback')
    for sock,who in sock_who.items():
        up=list(frames(stream(server.rows,sock,'up'))); down=list(frames(stream(server.rows,sock,'down')))
        auth,wel=up[0],down[0]; need(auth[:3]==(0,0,0) and auth[3].startswith(b'rt1.') and auth[4].startswith(b'RS') and wel[:3]==(24,1,slots[who]) and auth[-1]<wel[-2],f'{sock}: missing RS token/Welcome')
        offers=[f for f in up if f[:2]==(24,88)]; accepts=[f for f in down if f[:2]==(24,73)]
        for direction,traffic in [('up',up),('down',down)]:
            got=[f[4] for f in traffic if f[0]>>3 in (1,2)]; want=expected[sock,direction]
            need(got==want,f'{who}/{sock} {direction}: expected {[b[:16].hex() for b in want]} ({list(map(len,want))}B); got {[b[:16].hex() for b in got]} ({list(map(len,got))}B)')
            for f in traffic:
                if f[0]>>3==3:
                    need(f[0]==24 and f[4].startswith(b'RS'),f'{sock}: non-RS control')
                    need(f[1]!=(73 if direction=='up' else 88),f'{sock}: reversed handshake')
        if who=='old':
            need(not offers and not accepts and all(f[4].startswith(b'RS') for f in up+down),'pinned SDK was not RS-only')
        else:
            need(len(offers)==len(accepts)==1 and offers[0][4]==OFFER and accepts[0][4]==ACCEPT and wel[-1]<offers[0][-2] and offers[0][-1]<accepts[0][-2],f'{sock}: malformed or unordered negotiation')
            need(all(accepts[0][-1]<f[-2] for f in up+down if not f[4].startswith(b'RS')),f'{sock}: SH1 before Accept')
            if sock=='ws3':
                early=next(f for f in up if f[:2]==(19,113)); need(offers[0][-1]<early[-2] and early[-1]<accepts[0][-2], 'not an actual pre-Accept send')
        print(f'WIRE {who:6} {sock}: 64-byte gameplay frame lengths observed up/down:',
              [[len(f[4]) for f in t if f[0]>>3 in (1,2) and len(f[3])==64] for t in (up,down)],flush=True)
    print(f'INTEROP PASS — Go host, TS WS, C# TCP+WS, Go {OLD[:8]}; exact wire and callback traces; TS reconnect RS→SH1.')


if __name__=='__main__':
    # Let ExitStack and TemporaryDirectory clean up on SIGTERM as well as ordinary errors/Ctrl-C.
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    with tempfile.TemporaryDirectory(prefix='.run-',dir=HERE) as d:
        w=Path(d); dll=build(w); run(w,dll)
