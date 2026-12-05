#!/usr/bin/env python3
"""Run actual Go, TypeScript and .NET SDKs on one loopback Lobby/Relay. No fixtures in SDK packages."""
import argparse, concurrent.futures, json, os, queue, shutil, subprocess, sys, tempfile, threading, time, urllib.request
from pathlib import Path
S=Path(__file__).resolve().parent
ROOT=S.parents[1]
OLD='666d59e6c49da46f299f9e650975367603fa62d2'

def require(test, msg):
    if not test: raise RuntimeError(msg)

def build(w, target):
    env=os.environ.copy(); env.update(GOCACHE=env.get('GOCACHE') or str(w/'go-cache'), GOPROXY='off',GOTOOLCHAIN='local',GOTELEMETRY='off',GOWORK='off',GOFLAGS='-mod=readonly',GOSUMDB='off',
        DOTNET_CLI_HOME=str(w/'dotnet-home'),DOTNET_NOLOGO='1',DOTNET_CLI_TELEMETRY_OPTOUT='1',DOTNET_CLI_WORKLOAD_UPDATE_NOTIFY_DISABLE='true')
    (w/'empty-feed').mkdir(exist_ok=True)
    def cmd(args,cwd=ROOT):
        a=subprocess.run(args,env=env,cwd=cwd,text=True,stdout=subprocess.PIPE,stderr=subprocess.STDOUT)
        if a.returncode:
            raise RuntimeError(' '.join(map(str,args))+':\n'+a.stdout[-7000:])
    if target=='go':
        shutil.copyfile(S/'peer.go.txt',w/'peer.go');cmd(['go','build','-o',w/'peer',w/'peer.go'])
    elif target=='legacy':
        old=w/'old';old.mkdir(exist_ok=True);shutil.copyfile(S/'legacy.go.txt',old/'main.go');(old/'go.mod').write_text('module github.com/tjbdwanghaibo/roost-core\n\ngo 1.27.0\n')
        files=subprocess.check_output(['git','ls-tree','-r','--name-only',OLD,'client/relay','client/wire'],cwd=ROOT,text=True).splitlines()
        for f in files:
            if f.endswith('.go') and not f.endswith('_test.go'):
                p=old/f;p.parent.mkdir(parents=True,exist_ok=True);p.write_bytes(subprocess.check_output(['git','show',OLD+':'+f],cwd=ROOT))
        cmd(['go','build','-o',w/'legacy','.'],old)
    elif target=='ts':
        ts=ROOT/'client/ts';tsc=ts/'node_modules/.bin/tsc';(w/'package.json').write_text('{"type":"module"}\n')
        cmd([tsc,'-p',ts/'tsconfig.json','--outDir',w/'ts']);shutil.copyfile(S/'probe.mts',w/'probe.mts')
        cmd([tsc,'--target','ES2022','--module','NodeNext','--moduleResolution','NodeNext','--strict','--types','node','--typeRoots',ts/'node_modules/@types',w/'probe.mts'])
    elif target=='cs':
        d=w/'cs';d.mkdir(exist_ok=True)
        for f in ('Probe.csproj','Program.cs'):shutil.copyfile(S/f,d/f)
        # Isolate SDK obj/bin and restore cache; no project-side output and no stale repo binaries.
        refdir=w/'actual/client/dotnet/Roost.Client.Relay';refdir.mkdir(parents=True,exist_ok=True)
        original=ROOT/'client/dotnet/Roost.Client.Relay'
        for f in [*original.glob('*.cs'),*original.glob('*.csproj')]:shutil.copyfile(f,refdir/f.name)
        env['NUGET_PACKAGES']=str(w/'nuget-packages')
        packages=Path(os.environ.get('NUGET_PACKAGES', Path.home()/'.nuget/packages'))
        for pkg in (packages/'netstandard.library.ref').glob('*/*.nupkg'):shutil.copyfile(pkg,w/'empty-feed'/pkg.name)
        cmd(['dotnet','build',d/'Probe.csproj','--artifacts-path',w/'dotnet-out','-p:RoostRoot='+str(w/'actual'),'-p:NuGetAudit=false','--source',w/'empty-feed','--nologo'])
    print('BUILD',target,'OK',flush=True)

class Actor:
    def __init__(self,name,args,w):
        self.name=name; self.rows=[];self.closed=False;self.cv=threading.Condition();self.err=open(w/(name+'.stderr'),'w+');self.log=open(w/(name+'.jsonl'),'w');
        self.p=subprocess.Popen(args,cwd=w,text=True,stdin=subprocess.PIPE,stdout=subprocess.PIPE,stderr=self.err,bufsize=1)
        self.reader=threading.Thread(target=self.read,daemon=True);self.reader.start()
    def read(self):
        try:
            for s in self.p.stdout:
                try:row=json.loads(s)
                except ValueError: continue
                # Keep endpoint/room identifiers for live coordination only, not in the saved gameplay trace.
                self.log.write(json.dumps({k:v for k,v in row.items() if k not in ('url','room','incarnation')})+'\n');self.log.flush()
                with self.cv:self.rows.append(row);self.cv.notify_all()
        finally:
            with self.cv:self.closed=True;self.cv.notify_all()
    def wait(self, what, predicate, since=0):
        deadline=time.monotonic()+8
        with self.cv:
            while True:
                for row in self.rows[since:]:
                    if row.get('type')=='error': raise RuntimeError(self.name+' '+str(row))
                    if predicate(row):return row
                left=deadline-time.monotonic()
                if self.closed or left<=0:
                    self.err.flush();err=Path(self.err.name).read_text()[-1300:];raise RuntimeError(f'{self.name}: missing {what}; last messages={self.rows[-5:]} {err}')
                self.cv.wait(left)
    def send(self,cmd):
        n=len(self.rows);self.p.stdin.write(cmd+'\n');self.p.stdin.flush();return n
    def cmd(self,cmd):
        start=self.send(cmd);self.wait(cmd,lambda r:r['type']=='done' and r['cmd']==cmd,start);return start
    def stop(self):
        try:
            if self.p.poll() is None:
                self.send('quit'); self.p.stdin.close(); self.p.wait(8)
        except (OSError,subprocess.TimeoutExpired): self.p.kill();self.p.wait(2)
        self.reader.join(1);self.err.close();self.log.close();return self.p.returncode

def open_room(w,start):
    host=start('peer',[w/'peer'])
    init=host.wait('Go TCP session negotiation',lambda r:r['type']=='ready')
    url,room,inc=init['url'],init['room'],init['incarnation']
    require(init['slot']!=init['host'] and init['generation']=='1','Go seats')
    csdll=w/'dotnet-out/bin/Probe/debug/Probe.dll'
    seats={'go':(host,init['slot'],'tcp',2)}
    for who,tr in [('ts','ws'),('cs-tcp','tcp'),('cs-ws','ws')]:
        args=(['node',w/'probe.mjs',url,room,inc] if who=='ts' else ['dotnet',csdll,url,room,inc,who])
        a=start(who,args);u=a.wait('negotiated seat',lambda r:r['type']=='ready')
        require(u['incarnation']==inc and u['transport']==tr,'wrong negotiated identity or transport')
        n=host.cmd('mark '+tr);nr=host.wait('accepted connection ordinal',lambda r:r['type']=='mark',n)['n'];seats[who]=(a,u['slot'],tr,nr)
    require(len({init['host'],*[v[1] for v in seats.values()]})==5,'duplicate welcome slots')
    return host,init,seats

def scenario(w):
    actors=[]; checked=[]; completed=False
    def start(name,args):a=Actor(name,args,w);actors.append(a);return a
    def message(a,who,kind,pred,desc):
        return a.wait(desc,lambda r:r['type']=='message' and r['who']==who and r['kind']==kind and pred(r))
    def passed(label):checked.append(label);print('OBSERVED',label,flush=True)
    try:
        host,init,seats=open_room(w,start);url,room=init['url'],init['room'];code='dl1interop'
        passed('one room + incarnation: Go host/Go TCP, TS WS, C# TCP, C# WS')
        # A control run on the same new server plus a pinned, real old Go SDK. Do not log the issued ticket.
        req=urllib.request.Request(url+'/rooms/'+room+'/join',data=json.dumps({'game':code,'delivery':'session','transport':'tcp'}).encode(),headers={'Content-Type':'application/json','Authorization':'Bearer old'})
        with urllib.request.urlopen(req,timeout=4) as resp:ticket=json.load(resp)
        require(ticket['token'].startswith('rt2.'),'old isolation requires a valid strict ticket')
        lg=subprocess.run([w/'legacy',url,room],input=json.dumps(ticket),text=True,capture_output=True,timeout=12);require(lg.returncode==0,'pinned legacy SDK: '+lg.stderr[-1600:]);passed(lg.stdout.strip())
        for who,(a,slot,_,_) in seats.items():
            if who=='go':continue
            a.cmd('intent'); message(host,'host',1,lambda r:r['meta'].get('request')=='request-'+who and r['meta'].get('from')==slot and r['meta'].get('msg')==4103 and r['body']=='00aa01','bound intent '+who)
        passed('TS and C# intents delivered to Go host with the right sender seat and opaque bytes')
        def seen(who,n):
            message(seats[who][0],who,2,lambda r:r['meta'].get('request')=='shot-'+str(n) and r['body']==('00ff%02x'%n) and int(r['meta'].get('cursor',0))==n,'applied event '+str(n))
        def event(n):
            host.cmd('event '+str(n));message(host,'host',12,lambda r:r['meta'].get('request')=='shot-'+str(n) and r['meta'].get('code')=='committed','commit receipt '+str(n))
        event(1)
        for n in range(1,13):host.cmd('latest '+str(n))
        event(2)
        for who,(a,*_) in seats.items():
            seen(who,2);message(a,who,3,lambda r:int(r['meta'].get('version',0))==12 and r['meta'].get('key')=='ball#1/xy' and r['body']=='00800c','final position at version 12')
        passed('all four member applications observed both ordered shots and final position v12 with no later position required')
        def drop(who):
            a,_,tr,n=seats[who];start=len(a.rows);host.cmd(f'drop {tr} {n}');a.wait('disconnected before offline commits',lambda r:r['type']=='disconnected' and r['who']==who,start)
        def rejoin(who):
            a,slot,tr,_=seats[who];a.cmd('go-rejoin' if who=='go' else 'rejoin')
            start=host.cmd('mark '+tr);idx=host.wait('new socket accepted',lambda r:r['type']=='mark',start)['n'];seats[who]=(a,slot,tr,idx)
        for who in ('cs-ws','ts','cs-tcp'):drop(who)
        for n in (3,4):event(n);seen('go',n)
        for who in ('ts','cs-tcp','cs-ws'):
            a=seats[who][0];require(not any(r.get('kind')==2 and r.get('meta',{}).get('request') in ('shot-3','shot-4') for r in a.rows),'offline application received before rejoin');rejoin(who);seen(who,4)
        passed('TS WS and both C# transports rejoined the original seats after events 3 and 4 committed offline')
        event(5)
        for who in seats:seen(who,5)
        drop('go');event(6);seen('ts',6);rejoin('go');seen('go',6);event(7)
        for who,(a,*_) in seats.items():
            seen(who,7);applied=[r for r in a.rows if r.get('type')=='message' and r['who']==who and r['kind']==2];events=[(r['meta'].get('stream'),r['meta'].get('msg'),r['meta'].get('request'),int(r['meta']['cursor']),r['body']) for r in applied]
            require(events==[('arena',4101,'shot-'+str(n),n,'00ff%02x'%n) for n in range(1,8)],f'{who} strict trace mismatch: {events}')
            states=[r for r in a.rows if r.get('type')=='message' and r['who']==who and r['kind']==3];vs=[int(r['meta']['version']) for r in states];require(vs and vs==sorted(vs) and vs[-1]==12 and all(r['meta']['msg']==4102 and r['meta']['key']=='ball#1/xy' and r['body']=='0080%02x'%v for v,r in zip(vs,states)),f'{who} invalid state trace: {vs}')
            require(applied[-1]['book']==7 and applied[-1]['position']==12,'wrong application readback for '+who)
            print('APPLIED',who,'event cursors 1..7 once; latest versions:',vs,flush=True)
        passed('Go TCP rejoins across event 6; every application applied strict cursors 1..7 exactly once, including replay-to-live')
        # A stream with no seat-local cursor must also resume, with no later packet from the publisher.
        for who in seats:drop(who)
        host.cmd('unseen');message(host,'host',12,lambda r:r['meta'].get('request')=='bonus-1' and r['meta'].get('code')=='committed','offline unknown stream commit')
        for who in seats:
            rejoin(who);a=seats[who][0]
            message(a,who,2,lambda r:r['meta'].get('stream')=='overtime' and int(r['meta']['cursor'])==1 and r['meta']['request']=='bonus-1' and r['body']=='00ee01' and r['book']==1 and r['position']==12,'previously unseen stream; publisher is idle')
            message(a,who,12,lambda r:r['meta'].get('code')=='caught_up' and r['meta'].get('stream')=='overtime' and int(r['meta'].get('cursor',0))==1 and r['book']==1 and r['position']==12,'confirmed application catch-up on new stream')
            actual=[r['meta'].get('request') for r in a.rows if r.get('who')==who and r.get('kind')==2]
            require(actual==['shot-'+str(n) for n in range(1,8)]+['bonus-1'],f'{who}: extra/missing application after final reconnect: {actual}')
        passed('previously unseen offline stream discovered and applied at cursor 1 by all four seats; no extra publish or stream hint')
        # More than the 16-event replay page; leave the publisher idle after committing the tail.
        for who in seats:drop(who)
        for n in range(8,28):event(n)
        for who in seats:
            rejoin(who);a=seats[who][0];seen(who,27)
            message(a,who,12,lambda r:r['meta'].get('stream')=='arena' and r['meta'].get('code')=='resume_page' and int(r['meta'].get('cursor',0))==23,'first page ends at applied cursor 23')
            message(a,who,12,lambda r:r['meta'].get('stream')=='arena' and r['meta'].get('code')=='caught_up' and int(r['meta'].get('cursor',0))==27 and r['book']==27,'finished both offline pages')
            applied=[(r['meta'].get('request'),int(r['meta']['cursor']),r['body']) for r in a.rows if r.get('who')==who and r.get('kind')==2 and r['meta'].get('stream')=='arena']
            require(applied==[('shot-'+str(n),n,'00ff%02x'%n) for n in range(1,28)],f'{who}: duplicate or missing effect at page boundary: {applied}')
        passed('all four real SDK seats resumed 20 offline events over the page boundary (23 then 27), each applied once')
        completed=True
    finally:
        exits={a.name:a.stop() for a in reversed(actors)}
        if completed: require(all(v==0 for v in exits.values()),'participant shutdown did not finish normally: '+str(exits))
    return len(checked)

def main():
    p=argparse.ArgumentParser(description=__doc__);p.add_argument('--work',type=Path,help='dedicated scratch directory');p.add_argument('--build',choices=['all','go','ts','cs','legacy']);p.add_argument('--run-built',action='store_true',help='run previously built binaries in --work (default rebuilds all)');a=p.parse_args()
    w=a.work or Path(tempfile.mkdtemp(prefix='roost-dl1-sdk-'));w=w.resolve();w.mkdir(parents=True,exist_ok=True)
    if not a.run_built:
        t=['go','legacy','ts','cs'] if a.build in (None,'all') else [a.build]
        with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
            futures=[pool.submit(build,w,x) for x in t];errs=[]
            for f in concurrent.futures.as_completed(futures):
                try:f.result()
                except Exception as e:errs.append(str(e))
            require(not errs,'\n'.join(errs))
    if not a.build:
        sys.dont_write_bytecode=True  # imported fixture code must not write a cache into the checkout
        from handover import handover_round
        original=scenario(w)
        cycle=('ts','cs-tcp','cs-ws')
        for i,who in enumerate(cycle):
            handover_round(w,Actor,open_room,who,slow=cycle[(i+1)%len(cycle)])
            handover_round(w,Actor,open_room,who,slow=None)
        print(f'INTEROP PASS ({original} original real-peer groups and six independent handover rooms; application traces and clean process exits)',flush=True)
if __name__=='__main__':main()
