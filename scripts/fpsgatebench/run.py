#!/usr/bin/env python3
"""One private loopback Gate FPS load trial. Record failed seats/runs, never substitute a direct transport."""
import argparse, collections, hashlib, json, os, platform, re, secrets, shutil, signal, statistics, subprocess as sp, tempfile, time
from pathlib import Path

ROOT=Path(__file__).resolve().parents[2]
DEFAULT_LEVEL=ROOT/'testdata/fps/crosscourt'


def resolve_inputs(binary, level, helper):
    """Resolve trusted local inputs before creating output or starting a process."""
    helper = helper or os.environ.get('ROOST_NAVBAKE')
    if not helper:
        raise ValueError('pass --helper or set ROOST_NAVBAKE to roost-navbake built from tools/navrecast')
    binary, level, helper = (Path(p).resolve() for p in (binary, level, helper))
    for flag, path in (('--binary', binary), ('--helper', helper)):
        if not path.is_file() or not os.access(path, os.X_OK):
            raise ValueError(f'{flag}: not an executable file: {path}')
    for name in ('crosscourt.navsource.json', 'placements.json'):
        if not (level/name).is_file():
            raise ValueError(f'--level: missing {level/name}')
    return binary, level, helper

def dump(p,x):
    tmp=p.with_suffix(p.suffix+'.pending'); tmp.write_text(json.dumps(x,indent=2)+'\n'); os.chmod(tmp,0o600); os.replace(tmp,p)
def load(p):return json.loads(p.read_text())
def digest(p):
    with p.open('rb') as f: return hashlib.file_digest(f,'sha256').hexdigest()
def slow_notifications(priv):
    # Never export a subject, an incarnation, a ticket or a raw broker URL. NATS coalesces notifications; not a lost-message count.
    counts={}
    for role in ('owner','gate','game'):
        f=priv/(role+'.log'); entries=collections.Counter()
        if f.is_file():
            with f.open(errors='replace') as log:
                for line in log: entries.update(re.findall(r'slow consumer, messages dropped[^\n]*?\.(acki|ackc|io[0-3]|control)"',line))
        counts[role]=dict(entries)
    return {'slowConsumerNotificationsByReceiverAndSubscription':counts,'method':'NATS async error notifications across process lifetime; NOT message loss counts.'}
def cpu_seconds(v):
    days,sep,v=v.rpartition('-'); total=int(days or 0)*86400; a=v.split(':');return total+sum(float(x)*60**i for i,x in enumerate(reversed(a)))
def sample(procs):
    live={p.pid:name for name,p in procs.items() if p.poll() is None};rows={};stamp=time.time_ns()
    if live:
        r=sp.run(['ps','-p',','.join(str(p) for p in live),'-o','pid=,time=,rss='],text=True,capture_output=True)
        for ln in r.stdout.splitlines():
            pid,cpu,rss=ln.split();rows[live[int(pid)]]={'cpuSeconds':cpu_seconds(cpu),'rssBytes':int(rss)*1024}
    return {'unixNS':(stamp+time.time_ns())//2,'roles':rows}
def stop(p):
    if p and p.poll() is None:
        p.send_signal(signal.SIGTERM)
        try:p.wait(10)
        except sp.TimeoutExpired:p.kill();p.wait()
def until(pred,timeout,label,procs=()):
    end=time.monotonic()+timeout
    while not pred():
        for name,p in procs:
            if p.poll() is not None: raise RuntimeError(f'{name} exited {p.returncode} before {label}')
        if time.monotonic()>end:raise TimeoutError(label)
        time.sleep(.03)
def cpu_summary(timeline, roles, start, end):
    stats={}
    for role in roles:
        entries=[]; invalid=0
        for r in timeline:
            if role not in r['roles'] or r['unixNS']<start-100_000_000:continue
            s=r['roles'][role]
            # A process can exit between poll() and ps. macOS can then report both counters as zero.
            if s['rssBytes']<=0 or (entries and s['cpuSeconds']<entries[-1][1]['cpuSeconds']):invalid+=1;continue
            entries.append((r['unixNS'],s))
        if len(entries)<2:continue
        t0,s0=entries[0];t1,s1=entries[-1];rss=[s['rssBytes']/2**20 for _,s in entries];stats[role]={'cpuPercent':round(100*(s1['cpuSeconds']-s0['cpuSeconds'])/((t1-t0)/1e9),3),'rssMedianMiB':round(statistics.median(rss),2),'rssMaxSampleMiB':round(max(rss),2),'cpuWindowSeconds':round((t1-t0)/1e9,4),'startSkewMS':round((t0-start)/1e6,2),'endSkewMS':round((t1-end)/1e6,2),'samples':len(entries),'invalidSamplesExcluded':invalid}
    return stats

def main():
    ap=argparse.ArgumentParser();ap.add_argument('out',type=Path);ap.add_argument('--binary',required=True,type=Path);ap.add_argument('--private-parent',type=Path);ap.add_argument('--players',type=int,default=100);ap.add_argument('--npcs',type=int,default=100);ap.add_argument('--warm',type=int,default=8);ap.add_argument('--seconds',type=int,default=30);ap.add_argument('--procs',type=int,default=3);ap.add_argument('--level',type=Path,default=DEFAULT_LEVEL,help='default: shared testdata/fps/crosscourt fixture');ap.add_argument('--helper',type=Path,help='trusted roost-navbake executable built from tools/navrecast (default: ROOST_NAVBAKE)')
    ap.add_argument('--rooms',type=int,choices=(1,2),default=1,help='worlds sharing one owner/Gate/Game and both brokers; players/npcs per world')
    ap.add_argument('--capacity-rooms',type=int,choices=(0,1,2),default=None,help='static node envelope; default off for one room, 2 for two')
    ap.add_argument('--gate-capacity-rooms',type=int,choices=(1,2),help='independent Gate envelope; 1 vs two requested rooms tests definitive Open refusal')
    ap.add_argument('--capacity-budget-mib',type=int,default=512,help='ceiling per enabled node for the production capacity estimate (not RSS). A restricted Gate is further capped at its declared-room estimate.')
    ap.add_argument('--window-start',choices=('auto','phase','wall'),default='auto',help='phase: freeze a full-duration common wall window midway between warm 60 Hz deadlines; wall: historical arbitrary start. auto uses phase for two admitted rooms.')
    ap.add_argument('--observe-owner',action='store_true',help='require an instrumented shared owner, exact source/monotonic tick CSVs and runtime evidence for two approved rooms')
    ap.add_argument('--slow-trace',action='store_true',help='bounded stage probes; requires private build_slowtrace binary and --observe-owner')
    ap.add_argument('--slow-control',action='store_true',help='controlled short trial: deliberately hold one owner and one Gate callback in separate seconds')
    a=ap.parse_args();cap=a.capacity_rooms if a.capacity_rooms is not None else (2 if a.rooms==2 else 0);gatecap=a.gate_capacity_rooms if a.gate_capacity_rooms is not None else cap
    phase=a.window_start=='phase' or (a.window_start=='auto' and a.rooms==2 and cap==2 and gatecap==2)
    if phase and not (a.rooms==2 and cap==2 and gatecap==2):ap.error('--window-start phase requires two admitted worlds')
    if a.slow_control and not a.slow_trace:ap.error('--slow-control requires --slow-trace')
    if a.slow_trace and (not a.observe_owner or a.seconds>60 or a.seconds<8):ap.error('stage trial requires --observe-owner and an 8..60 second window')
    if a.observe_owner and not (a.rooms==2 and cap==2 and gatecap==2):ap.error('--observe-owner requires two admitted rooms on the shared owner/Gate')
    if not 1<=a.capacity_budget_mib<=8192 or (not cap and gatecap) or (a.rooms>1 and not cap):ap.error('multiple rooms and Gate overrides require an enabled capacity profile')
    if not(1<=a.players<=100 and 1<=a.npcs<=100 and 2<=a.warm<=60 and 3<=a.seconds<=1800):ap.error('invalid roster/window')
    try:binary,level,helper=resolve_inputs(a.binary,a.level,a.helper)
    except ValueError as e:ap.error(str(e))
    os.umask(0o077);out=a.out.resolve();out.mkdir(parents=True,exist_ok=False);priv=Path(tempfile.mkdtemp(prefix='fpsgate-',dir=a.private_parent)).resolve();os.chmod(priv,0o700);print('Private run:',priv,flush=True);print('Results:',out,flush=True)
    procs={};logs=[];timeline=[];w=None;failure='';markers={};env=dict(os.environ,GOMAXPROCS=str(a.procs));env.pop('GODEBUG',None)
    def launch(name,cmd):
        f=(priv/(name+'.log')).open('wb');logs.append(f);procs[name]=sp.Popen(cmd,cwd=ROOT,stdout=f,stderr=sp.STDOUT,stdin=sp.DEVNULL,env=env)
    def broker(role,config):
        launch(role,['nats-server','-c',str(config),'--ports_file_dir',str(priv)])
        p=procs[role];ff=priv/('nats-server_%d.ports'%p.pid);until(lambda:ff.exists(),10,role+' port',[(role,p)]);url=load(ff)['nats'][0]
        if not url.startswith('nats://127.0.0.1:'):raise ValueError('non-loopback broker url')
        return url
    def boot(name,marker,timeout):
        launch(name,[str(binary),name,str(priv)]);until(lambda:(priv/marker).exists(),timeout,marker,list(procs.items()));markers[name]=time.time_ns()
    try:
        conf={'PhaseWindow':phase,'SlowTrace':a.slow_trace,'SlowControl':a.slow_control,'ObserveOwnerRuntime':a.observe_owner,'Rooms':a.rooms,'CapacityRooms':cap,'GateCapacityRooms':gatecap,'CapacityBudgetBytes':a.capacity_budget_mib<<20,'Level':str(level),'Helper':str(helper),'Players':a.players,'NPCs':a.npcs,'Warm':a.warm,'Seconds':a.seconds,'Tickets':[secrets.token_hex(18) for _ in range(a.players*a.rooms)],'Secrets':{r:secrets.token_hex(24) for r in ['fps','gate','game']},'Identities':{r:{'ServerID':k,'Incarnation':secrets.token_hex(16)} for r,k in [('game',21),('gate',11),('fps',71)]}}
        dump(priv/'config.json',conf);sp.run([str(binary),'setup',str(priv)],cwd=ROOT,check=True,env=env);dump(priv/'raw.conf',{'listen':'127.0.0.1:-1','max_payload':2<<20,'authorization':{'token':secrets.token_hex(24)}});raw=broker('control-broker',priv/'raw.conf');token=load(priv/'raw.conf')['authorization']['token'];conf.update(FabricURL=broker('fabric-broker',priv/'fabric.conf'),RawURL=raw.replace('nats://','nats://'+token+'@'));dump(priv/'config.json',conf)
        boot('owner','owner.json',50);boot('gate','gate.json',40);boot('game','game.json',75);boot('players','clients-ready.json',120)
        if phase:
            from window_phase import choose_start
            dump(priv/'phase-request.json',{'requestedNS':time.time_ns()})
            until(lambda:(priv/'phase-anchors.json').is_file(),5,'two warm world phase anchors (use --window-start wall for historical binaries)',list(procs.items()))
            chosen=time.time_ns();plan=choose_start(chosen+a.warm*10**9,a.seconds*10**9,load(priv/'phase-anchors.json'));plan['chosenAtNS']=chosen
            start,end=plan['startNS'],plan['endNS'];dump(priv/'window-phase.json',plan)
        else:
            start=time.time_ns()+a.warm*10**9;end=start+a.seconds*10**9
        w={'StartNS':start,'EndNS':end};dump(priv/'window.json',w);print('Clients:',load(priv/'clients-ready.json'),'warm',a.warm,'formal',a.seconds,flush=True)
        for target in [start-250_000_000]+list(range(start,end,500_000_000))+[end]:
            while (remaining:=(target-time.time_ns())/1e9)>0:time.sleep(min(.25,remaining))
            timeline.append(sample(procs))
        until(lambda:procs['players'].poll() is not None,20,'client measurement completion');
        if procs['players'].returncode!=0:failure='players returned '+str(procs['players'].returncode)
    except Exception as e:failure=repr(e)
    finally:
        for name in ['players','game','gate','owner','control-broker','fabric-broker']:stop(procs.get(name))
        for f in logs:f.close()
        # Only numerical/data results; neither private ticket lists nor broker credentials/logs go into the report.
        for name in ('owner-result.json','players-result.json','gate-result.json','game-result.json','owner-ticks.csv','owner-seats.csv','players.csv','connections.csv','clients-ready.json','owner-fabric.json','gate-fabric.json','game-fabric.json','window.json','window-phase.json','capacity-profiles.json','owner-runtime.json'):
            if (priv/name).is_file():shutil.copyfile(priv/name,out/name)
        if a.slow_trace:
            for role in ('owner','gate'):
                name=role+'-slowtrace.json'
                if not (priv/name).is_file():failure=failure or 'missing stage report: '+role
                else:shutil.copyfile(priv/name,out/name)
        if a.rooms>1:
            if (priv/'owner-overlap.json').is_file():shutil.copyfile(priv/'owner-overlap.json',out/'owner-overlap.json')
            for i in range(a.rooms):
                room='room-%d'%(i+1);(out/room).mkdir()
                for name in ('players-result.json','players.csv','client-source-trace.json','owner-result.json','owner-ticks.csv'):
                    if (priv/room/name).is_file():shutil.copyfile(priv/room/name,out/room/name)
        dump(out/'broker-notifications.json',slow_notifications(priv))
        dump(out/'conditions.json',{'windowStartMode':'warm_scheduled_midgap' if phase else 'arbitrary_wall','statePushMode':'legacy_matched_ack' if a.slow_trace else 'ordered_one_way','slowTrace':a.slow_trace,'slowControl':a.slow_control,'observeOwnerRuntime':a.observe_owner,'rooms':a.rooms,'capacityRooms':cap,'gateCapacityRooms':gatecap,'nodeBudgetCeilingBytes':(a.capacity_budget_mib<<20) if cap else 0,'players':a.players,'npcs':a.npcs,'warmSeconds':a.warm,'formalSeconds':a.seconds,'roleGOMAXPROCS':a.procs,'os':platform.platform(),'arch':platform.machine(),'cpuCount':os.cpu_count(),'go':sp.check_output(['go','version'],text=True).strip(),'binarySHA256':digest(binary),'helperSHA256':digest(helper),'geometrySHA256':digest(level/'crosscourt.navsource.json'),'placementsSHA256':digest(level/'placements.json'),'roleExit':{k:v.returncode for k,v in procs.items()},'runnerError':failure,'window':w,'processes':['owner','gate','game','players','control-broker','fabric-broker'],'cpuMethod':'delta of OS cumulative process CPU time via ps / measured wall time; 100%=one logical CPU; child Recast helper excluded','rssMethod':'external ps rss*1024 at ~0.5s; median and sampled maximum not rusage lifetime high-water'})
        dump(out/'process-samples.json',timeline);stats={}
        if w and timeline:stats=cpu_summary(timeline,procs,start,end)
        dump(out/'process-summary.json',stats);print('Process summary:',json.dumps(stats),flush=True)
    if a.rooms>1:
        from check_rooms import verify
        result=verify(out);dump(out/'room-verification.json',result);print('Dual-room verification:',json.dumps(result),flush=True)
        if not result['pass']:failure=failure or 'dual-room evidence did not pass; see room-verification.json'
    if a.observe_owner:
        from observe_soak import inspect
        obs=inspect(out);dump(out/'observation-audit.json',obs);print('Owner evidence:',obs['evidencePass'],obs['errors'],flush=True)
        if not obs['evidencePass']:failure=failure or 'owner observation evidence incomplete'
    if failure:raise SystemExit(failure)
if __name__=='__main__':main()
