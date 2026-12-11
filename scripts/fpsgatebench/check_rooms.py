#!/usr/bin/env python3
"""Verify two rooms on one shared role set. Streaming tick CSV check; never credit a login as an active seat."""
import argparse, bisect, collections, csv, hashlib, json, math, struct, sys
from pathlib import Path
from push_semantics import push_proof
from check import reasons_match


def read(d,name):
    with (d/name).open() as f:return json.load(f)

def quantiles(vals):
    if not vals:return {'n':0}
    vals.sort();return {'n':len(vals),'min':vals[0],'p50':vals[math.ceil(len(vals)*.5)-1],'p99':vals[math.ceil(len(vals)*.99)-1],'max':vals[-1]}

def nearest(source,other):
    # Wall stamps may regress; sort the search index only, never reorder the received stream or its digest.
    other=sorted(other)
    gaps=[]
    for s in source:
        i=bisect.bisect_left(other,s); candidates=other[max(0,i-1):i+1]
        if candidates:gaps.append(min(abs(s-t) for t in candidates))
    return quantiles(gaps)

def check(d):
    faults=[]
    def need(ok,msg):
        if not ok:faults.append(msg)
    c,w,g,p0,k=map(lambda f:read(d,f+'.json'),('conditions','window','game-result','clients-ready','gate-result'))
    n,m,sec=c['players'],c['npcs'],c['formalSeconds'];s,e=w['StartNS'],w['EndNS'];want=min(2,c['capacityRooms'],c['gateCapacityRooms'])
    need(c['rooms']==2 and 1<=want<=2 and len(g['rooms'])==2 and e-s==10**9*sec,'configuration/window')
    need(not c['runnerError'] and set(c['roleExit'])==set(c['processes']) and all(v==0 for v in c['roleExit'].values()),'role completion')
    ps=read(d,'process-summary.json');need(set(ps)==set(c['processes']) and all(v['samples']>=2 and v['cpuPercent']>=0 for v in ps.values()),'OS process coverage')
    need(p0['requested']==2*n and p0['baselines']==want*n and p0['baselinesByRoom']==[n]+[n if want==2 else 0],'requested baselines')
    brokers=read(d,'broker-notifications.json')['slowConsumerNotificationsByReceiverAndSubscription'];need(not any(sum(by.values()) for by in brokers.values()),'broker slow-consumer notifications')
    need(k['forwardStartedInWindow']['failed']==0,'Gate forward failure in window')
    limits=k['actualLimits'];need(limits['routeForwardHalf']>=n*c['gateCapacityRooms'] and limits['tcpMaxConnectionsPerIP']>=2*n,'Gate actual slots/connections')
    need(min(limits['tcpResidentBytes'],limits['gateResidentBytes'])>=4*n*c['gateCapacityRooms']*((256<<10)+23),'Gate/TCP actual resident limits')
    profiles=read(d,'capacity-profiles.json');gt=profiles['gate'];budget=gt['profile']['BudgetBytes'];need(gt['estimate']['RequiredBytes']<=budget,'Gate declared shape within byte budget')
    if c['gateCapacityRooms']<2:need(gt['requiredBytesAtRequestedRoomCount']>budget,'two-room estimate must exceed one-room Gate byte budget')
    for role in ('owner','gate','game'):
        z=read(d,role+'-fabric.json');need(len(z['perSecond'])==sec and sum(x['Rx'] for x in z['perSecond'])==z['rx'] and sum(x['Tx'] for x in z['perSecond'])==z['tx'],role+' fabric buckets')
        h=z['capacityWarmAfterJoins'];t=z['capacityAfterRoleStop'];need(h and t and h['Stats']['Enabled'] and h['Stats']['RequiredBytes']<=h['Stats']['BudgetBytes'],role+' enabled budget')
        if role!='game':
            need(h['Stats']['ReservedRooms']==want and h['Stats']['ReservedSeats']==want*n,role+' warm reservations')
            need(all(t['Stats'][key]==0 for key in ('ReservedRooms','ReservedSeats','LiveCalls','Outstanding','Debt')),role+' End/release')
    sources=[]; reports=[]; sockets=set();epochs=set(); decodedTotal=0
    for j in range(2):
        room=d/f'room-{j+1}';o,p,anchor=map(lambda f:read(room,f+'.json'),('owner-result','players-result','client-source-trace'));gr=g['rooms'][j];rid=74001+j
        def ok(v,label):need(v,f'room {j+1}: {label}')
        rows=p['seats'];world=o['seats'];io=o['io']['pushFrameSourceInWindow']['Seats'];baseline=j<want
        ok(gr['roomID']==o['roomID']==p['roomID']==anchor['roomID']==rid,'room identity');ok(len(rows)==len(io)==n and len(world)==n+m and gr['members']==n,'seat coverage')
        ok((gr['firstPlayerID'],gr['lastPlayerID'])==(j*n+1,(j+1)*n),'distinct committed roster');ok(gr['openStartNS']<=gr['openEndNS']<s<e<=gr['endNS'],'Open before window; End after window')
        ok(p['startNS']==o['startNS']==s and p['endNS']==o['endNS']==e,'shared source window');ok(p['requested']==p['attempted']==p['loggedIn']==gr['roomAccess']==n and gr['routedAtFixedDispatcher']==0,'real connections and fixed dispatch')
        src=anchor['tickAndSourceNS'] or [];stamps=[t for _,t in src];sources.append(stamps); digest=hashlib.sha256();ok(anchor['omitted']==0 and anchor['seat']==1,'complete designated anchor')
        ok(not any(x.get('sourceWallRegressionsAll',0) or x.get('negativeWallDelaysInWindow',0) for x in rows),'strict wall time regression or negative latency on a real socket')
        for idx,(tick,ns) in enumerate(src):
            if idx and (src[idx-1][0]+2!=tick or stamps[idx-1]>=ns) or not s<=ns<e:
                ok(False,'anchor source continuity/window');break
        for pair in src:digest.update(struct.pack('>QQ',*pair))
        def hashok(x):return digest.hexdigest()==x['sourceSHA256']
        stepCount=0;even=0;firstEven=lastEven=0;prev=0;shots=[0,0];rejects=0
        with (room/'owner-ticks.csv').open() as stream:
            for row in csv.DictReader(stream):
                tick=int(row['tick']);ts=int(row['sample_ns']);
                if (prev and tick!=prev+1) or not s<=ts<e:raise ValueError(f'room {j+1}: discontinuous/out-of-window authority row')
                prev=tick;stepCount+=1;shots[0]+=int(row['player_shots']);shots[1]+=int(row['npc_shots']);rejects+=int(row['world_rejected_player_inputs'])
                if not tick%2:even+=1;firstEven=firstEven or tick;lastEven=tick
        ok(stepCount==o['tickCount'] and rejects==o['worldRejectedPlayerInputs'] and all(o[group]['Fire']+o[group]['Bolt']==shots[i] for i,group in enumerate(('players','npcs'))),'authority aggregate counters')
        ok(reasons_match(o),'per-reason native drain outcomes, rejected total, and every measured tick')
        allFrames=sum(x['frames'] for x in rows);decodedTotal+=allFrames;ok(allFrames==p['frames']==p['sourceToReadMS']['n'],'all decoded frames measured')
        with (room/'players.csv').open() as csvfile: tab=list(csv.DictReader(csvfile))
        ok(len(tab)==n,'player CSV coverage');complete=0
        for i,x in enumerate(rows):
            f=x['frames'];a=world[i];sid=i+1;recv=x['frameBytesSourceWindow'];sent=x['inputBytesWriteWindow'];port=x.get('localTCP');r=tab[i];count=io[i];
            ok(x['roomID']==rid and x['playerID']==j*n+sid and x['seat']==sid==a['Seat']==count['Seat']==int(r['seat']),f'roster seat {sid}')
            ok(port and port not in sockets and x['attempted'] and x['loggedIn'] and x['controlACK'] and x['accessSeq']>0,f'independent authenticated socket {sid}');sockets.add(port)
            ok(f==int(r['frames'])==x['sourceToReadMS']['n'] and x['tcpReadBytesWallWindow']==int(r['tcpReadBytesWallWindow']) and x['tcpWriteBytesWallWindow']==int(r['tcpWriteBytesWallWindow']),f'CSV and latency seat {sid}')
            ok(push_proof(o['io']['pushFrameSourceInWindow'],count)==(f,recv['body']) and recv['rs']==recv['routedPB']+16*f and sent['rs']==sent['routedPB']+16*x['inputs'],f'push completion to real TCP seat {sid}')
            if not baseline:
                ok(x.get('capacityRejected') and x['stage']=='capacity-rejected' and not (x['routeTag'] or x['readFramesAll'] or x['inputsAll'] or f or x['baseline']),f'wire refusal (not pass) seat {sid}');continue
            source=(src and f==len(src)==even and (firstEven,lastEven)==(src[0][0],src[-1][0])==(x['firstTick'],x['lastTick']) and (x['firstSourceNS'],x['lastSourceNS'])==(stamps[0],stamps[-1]) and hashok(x) and x['lastTick']-x['firstTick']==2*(f-1) and x['lastStreamOrdinal']-x['firstStreamOrdinal']+1==f)
            active=(x['worldEpoch']==o['worldEpoch'] and x['baseline'] and x['baselineSourceNS']<s and x['postWindowFrame'] and x['stage']=='complete' and not x.get('error') and x['inputs'] and x['ownFireShots'] and x['ownBoltShots'] and x['distanceM']>1 and a['Meters']>1 and a['Fire']+a['Bolt']>0)
            if active and source:complete+=1
        if baseline:
            ok(o['worldEpoch']>0 and o['worldEpoch'] not in epochs and o['worldLoadStarted'],'distinct real world');epochs.add(o['worldEpoch'])
            ok(complete==n and p['complete'] and p['passedSeats']==n and gr['admissions']==n,'all requested seats decoded all source frames and acted');ok(gr['roomState']=='ended' and gr['openOutcome']=='opened','opened and ended')
            ok(o['completeWindow'] and o['activityPass'] and all(v['Kind']=='npc' and v['Meters']>1 and v['Fire']+v['Bolt']>0 for v in world[n:]),'NPC authority activity and coverage')
            ok(o['navigationCycleComplete'],'navigation cycle');ok(not o['io']['completionInWindow']['Failures'] and not o['hostAtWindowReport']['WorldFailures'] and not o['hostAtWindowReport']['StreamFailures'] and o['publicationQueueDisconnects']==0,'no window transport/authority losses');ok(stepCount==60*sec and even==30*sec,'nominal 60/30 Hz, separate from source delivery')
        else:
            msg=gr['openError'];ok(gr['openOutcome']=='capacity_rejected' and gr['roomState']=='refusal_cleaned' and 'capacity' in msg and (c['gateCapacityRooms']>j or 'Gate' in msg),'explicit Open capacity refusal and cleanup')
            ok(not o['worldLoadStarted'] and not o['worldEpoch'] and not stepCount and not even and not src and gr['admissions']==0 and p['expectedRefusalVerified'] and not p['complete'] and p['passedSeats']==0 and p['capacityRejected']==n,'never started or counted as a passed room')
        reports.append({'roomID':rid,'open':gr['openOutcome'],'openError':gr['openError'],'end':gr['roomState'],'steps':stepCount,'authorityPublications':even,'sourceNominalDelta':even-30*sec if baseline else None,'framesRead':allFrames,'missingVsSource':even*n-allFrames,'completeActiveSeats':complete,'actualCapacityRefusals':p['capacityRejected'],'sourceToReadMS':p['sourceToReadMS'],'playersMovedAndFired':o['players']['MovedOver1mAndFired'],'npcsMovedAndFired':o['npcs']['MovedOver1mAndFired'],'windowInputWorldRejects':rejects,'worldInputReasons':o['worldInputReasons'],'worldInputReasonsMatched':o['worldInputReasonsMatched'],'worldInputDrained':o['worldInputDrained']})
    measured=read(d,'owner-overlap.json');need(measured['startNS']==s and measured['endNS']==e and 0<=measured['bothRoomsInsidePushNS']<=e-s,'push overlap scope')
    return {'pass':not faults,'errors':faults,'rooms':reports,'decodedTCPFrames':decodedTotal,'distinctTCPSockets':len(sockets),'measuredPushOverlap':measured,'nearestSourceGapNS':{'room1ToRoom2':nearest(*sources),'room2ToRoom1':nearest(*sources[::-1]),'method':'For each decoded anchor source timestamp take the nearest other-room anchor stamp (many-to-one; not a lockstep claim).'},'scope':'Pass covers observed rooms and source window on this role set, not untested worst-case phase, RSS or latency guarantees.'}

def verify(d):
    try:return check(d)
    except (OSError,ValueError,KeyError,TypeError,IndexError,struct.error) as exc:return {'pass':False,'errors':['missing or malformed evidence: '+str(exc)]}

if __name__=='__main__':
    p=argparse.ArgumentParser(description=__doc__);p.add_argument('trial',type=Path);result=verify(p.parse_args().trial);print(json.dumps(result,indent=2));sys.exit(not result['pass'])
