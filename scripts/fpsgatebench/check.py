#!/usr/bin/env python3
"""Cross-check owner, Gate, Game, socket and OS evidence. Exit 1 for incomplete load, 2 for inconsistent/missing evidence."""
import argparse, collections, csv, json, statistics, sys
from pathlib import Path
from push_semantics import push_proof

def reasons_match(o):
    # Drained is not enqueued; duplicate is an idempotent successful return.
    expected=set('accepted duplicate seat_seq0_or_axes sprint_validation navigate_validation unexpected_goal unknown_action empty_aim observer_action ignored_dead_at_apply stale_seq seq_ahead_of_window seen_tick_future seen_tick_expired tick_input_budget action_pending action_cooldown bolt_limit nav_rate'.split())
    b=o['worldInputReasons'];return (set(b)==expected and all(type(v) is int and v>=0 for v in b.values()) and o['worldInputReasonsMatched'] is True and o['worldInputMismatchedTicks']==0 and sum(b.values())==o['worldInputDrained'] and sum(v for k,v in b.items() if k not in ('accepted','duplicate'))==o['worldRejectedPlayerInputs'])

def check(d):
    j=lambda name:json.loads((d/(name+'.json')).read_text())
    c,o,p,g,k,w,pc=map(j,['conditions','owner-result','players-result','game-result','gate-result','window','process-summary']);pc=j('process-summary-validated') if (d/'process-summary-validated.json').is_file() else pc;sec=c['formalSeconds']; n=c['players'];m=c['npcs']; expected=30*sec;start=w['StartNS'];end=w['EndNS']
    errors=[]
    def audit(ok,label):
        if not ok:errors.append(label)
    s=p['seats']; au=o['seats'];io=o['io']['pushFrameSourceInWindow']['Seats'];t=list(csv.DictReader((d/'owner-ticks.csv').open())); pr=list(csv.DictReader((d/'players.csv').open()));byid={x['Seat']:x for x in io}; complete=0; publish_ticks=[int(r['tick']) for r in t if int(r['tick'])%2==0]; nominal_complete=0
    audit(len(s)==n==len(pr)==len(byid) and len(au)==n+m,'roster coverage'); audit(len({x['localTCP'] for x in s if x.get('loggedIn')})==p['loggedIn'],'independent client sockets');audit((end-start)==sec*10**9 and all(x['startNS']==start and x['endNS']==end for x in (o,p)),'window');audit(len(t)==o['tickCount'] and bool(t) and all(start<=int(v['sample_ns'])<end and int(v['tick'])==int(t[0]['tick'])+i for i,v in enumerate(t)),'contiguous owner ticks');audit(all(o[group]['Fire']+o[group]['Bolt']==sum(int(r[field]) for r in t) for group,field in [('players','player_shots'),('npcs','npc_shots')]),'executed shots agreement');audit(sum(int(r['world_rejected_player_inputs']) for r in t)==o['worldRejectedPlayerInputs'],'world rejects');audit(set(pc)==set(c['processes']) and all(pc[r]['samples']>=2 and pc[r]['cpuPercent']>=0 for r in pc),'OS process coverage')
    if 'worldInputReasons' in o:audit(reasons_match(o),'world input reason bins, drained and rejected totals') # historical runs predate classified input
    for x,r,a in zip(s,pr,au[:n]):
        i=x['seat'];frames=x['frames']; b=x['frameBytesSourceWindow']; u=x['inputBytesWriteWindow'];audit(i==int(r['seat'])==a['Seat'] and frames==int(r['frames'])==x['sourceToReadMS']['n'],'seat/CSV/latency '+str(i));audit(x['tcpReadBytesWallWindow']==int(r['tcpReadBytesWallWindow']) and x['tcpWriteBytesWallWindow']==int(r['tcpWriteBytesWallWindow']),'socket agreement '+str(i));audit(b['rs']==b['routedPB']+16*frames and u['rs']==u['routedPB']+16*x['inputs'],'RS headers '+str(i));audit(push_proof(o['io']['pushFrameSourceInWindow'],byid[i])==(frames,b['body']),'push completion / TCP decoded frames '+str(i));
        if frames:audit(frames==x['lastStreamOrdinal']-x['firstStreamOrdinal']+1 and x['lastTick']-x['firstTick']==2*(frames-1) and start<=x['firstSourceNS']<=x['lastSourceNS']<end,'formal frame continuity '+str(i))
        if x['baseline'] and x['postWindowFrame'] and x['stage']=='complete' and publish_ticks and frames==len(publish_ticks) and (x['firstTick'],x['lastTick'])==(publish_ticks[0],publish_ticks[-1]) and x['distanceM']>1 and x['ownFireShots'] and x['ownBoltShots'] and a['Meters']>1 and a['Fire']+a['Bolt']>0:
            complete+=1;nominal_complete+=int(frames==expected)
    for field in ['frames','tcpReadBytesWallWindow','tcpWriteBytesWallWindow']:audit(sum(x[field] for x in s)==p[field],'socket aggregate '+field)
    for role in ('owner','gate','game'):
        f=j(role+'-fabric');audit(f['rx']==sum(x['Rx'] for x in f['perSecond']) and f['tx']==sum(x['Tx'] for x in f['perSecond']),'fabric byte buckets '+role)
    nav=[v for v in o['navigationChanges'] if v['Stage']=='observed_publication']; navpass=o['navigationCycleComplete'] and [v['Revision'] for v in nav]==[2,3] and all(v['Build']['dirtyTiles']==1 and v['Build']['tiles']==425 for v in nav)
    load=(complete==n and len(t)==sec*60 and o['activityPass'] and p['complete'] and o['completeWindow'] and navpass and g['routedAtFixedDispatcher']==0 and g['roomState']=='ended' and k['forwardStartedInWindow']['failed']==0 and o['hostAtWindowReport']['StreamFailures']==0 and not o['io']['completionInWindow']['Failures'] and all(rc==0 for rc in c['roleExit'].values()))
    return {'trial':d.name,'dataConsistent':not errors,'evidenceErrors':errors,'fullLoad':bool(load and not errors),'requested':n,'baselines':p['baselines'],'completeActiveSeats':complete,'exactNominalFramesAndActive':nominal_complete,'authorityPublications':len(publish_ticks),'frames':p['frames'],'missingTargetFrames':expected*n-p['frames'],'framesPerSeatHistogram':dict(collections.Counter(x['frames'] for x in s)),'ownerSteps':len(t),'worldPlayersMovedAndFired':o['players']['MovedOver1mAndFired'],'worldNPCsMovedAndFired':o['npcs']['MovedOver1mAndFired'],'worldRejectedPlayerInputs':o['worldRejectedPlayerInputs'],'pushFailuresThroughReport':o['io']['throughReport']['Failures'],'socketDownMBs':round(p['tcpReadBytesWallWindow']/sec/1e6,6),'socketUpMBs':round(p['tcpWriteBytesWallWindow']/sec/1e6,6),'socketDownMedianKBs':round(statistics.median(x['tcpReadBytesWallWindow']/sec/1000 for x in s),4),'latencyMS':p['sourceToReadMS'],'ownerWorkMS':o['ownerWork'],'lateMS':o['startLate'],'ownerCPU':pc['owner']['cpuPercent'],'gateCPU':pc['gate']['cpuPercent'],'navigationPass':navpass}

if __name__=='__main__':
    ap=argparse.ArgumentParser(description=__doc__);ap.add_argument('trials',nargs='+',type=Path);a=ap.parse_args();r=[]
    for d in a.trials:
        try:r.append(check(d))
        except (OSError,ValueError,KeyError,TypeError,IndexError) as e:r.append({'trial':d.name,'dataConsistent':False,'fullLoad':False,'evidenceErrors':['missing or malformed evidence: '+str(e)]})
    print(json.dumps(r,indent=2));sys.exit(2 if any(not x['dataConsistent'] for x in r) else int(any(not x['fullLoad'] for x in r)))
