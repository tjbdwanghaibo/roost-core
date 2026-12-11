#!/usr/bin/env python3
"""Offline, no retries: separate wall-window verdict, actual source delivery and local monotonic deadlines."""
import argparse
import collections
import csv
import json
import statistics
from pathlib import Path

from check_rooms import verify

NS = 1_000_000_000
HZ = 60


def load(path):
    return json.loads(path.read_text())


def world_clock(room, start, end, origin_tick, anchor):
    """Stream authority rows. Keep only budget overruns for offline time correlation."""
    count = publications = errors = missed = 0
    first = last = None
    last_tick = previous_mono = None
    slow = []
    triggered=collections.Counter()
    worst_work = None
    first_issue = None
    pairs = iter(anchor)
    with (room / 'owner-ticks.csv').open() as stream:
        for row in csv.DictReader(stream):
            tick, wall, sampled, mono, finish, work, step, late = (int(row[k]) for k in (
                'tick', 'source_ns', 'sample_ns', 'source_mono_ns', 'end_mono_ns', 'work_ns', 'world_step_ns', 'start_late_ns'))
            due = (tick-origin_tick)*NS//HZ
            began = finish-work
            ok = (start <= wall < end and sampled == wall and tick > origin_tick and
                  (last_tick is None or tick == last_tick+1) and
                  (previous_mono is None or mono > previous_mono) and
                  0 <= late and due == began-late and began <= mono <= finish and
                  0 <= step <= finish-mono)
            if not ok:
                errors += 1
                if first_issue is None: first_issue = tick
            last_tick, previous_mono = tick, mono
            if tick%2 == 0:
                publications += 1
                if next(pairs, None) != [tick,wall]: missed += 1
            if first is None: first = (wall,mono,tick)
            last = (wall,mono,tick)
            count += 1
            event = {'tick':tick,'sourceNS':wall,'endNS':int(row['end_ns']),'stepNS':step,'workNS':work,'lateNS':late}
            if work+late>=50_000_000:triggered[(event['endNS'],work,late)]+=1
            if worst_work is None or work>worst_work['workNS']: worst_work = event
            if step*HZ>NS: slow.append(event)
    if first is None or last[1]<=first[1]: raise ValueError('empty or invalid monotonic span')
    missed += sum(1 for _ in pairs)
    wall_span, mono_span = last[0]-first[0], last[1]-first[1]
    return {'rows':count,'actualPublications':publications,'nonconformingTimingRows':errors,'firstBadTimingTick':first_issue,
            'onWireSourceMismatches':missed,'tickSpan':[first[2],last[2]],'sourceSpanWallNS':wall_span,
            'sourceSpanMonotonicNS':mono_span,'wallMinusMonotonicNS':wall_span-mono_span,
            'effectiveTickHzBetweenFirstAndLastSourceOnMonotonic':round((last[2]-first[2])*NS/mono_span,7),
            'worstOwnerWork':worst_work,'worldStepsOverBudget':len(slow)},slow,triggered


def common_steps(a,b):
    # Same-process, two independent local monotonic origins. Align by the real
    # wall source timestamps; each interval length is a local elapsed duration.
    candidates=[]; count=0; i=j=0
    while i<len(a) and j<len(b):
        x,y=a[i],b[j]; left=max(x['sourceNS'],y['sourceNS']);rx=x['sourceNS']+x['stepNS'];ry=y['sourceNS']+y['stepNS'];overlap=min(rx,ry)-left
        if overlap>0:
            count+=1;candidates.append({'overlapNS':overlap,'fromUnixNS':left,'untilUnixNS':left+overlap,'room1':x,'room2':y});candidates.sort(key=lambda v:-v['overlapNS']);del candidates[8:]
        if rx<=ry:i+=1
        if ry<=rx:j+=1
    return {'overlappingPairs':count,'largest':candidates,
            'method':'Both world Step intervals individually exceed 1/60s. Wall-aligned intervals use actual source timestamps plus monotonic step durations. Overlap and a shared runtime interval do not establish causation.'}


def five_minute(rows,start,end,ts,value):
    buckets={}
    for r in rows:
        t=ts(r)
        if start<=t<end:
            k=(t-start)//(300*NS);v=value(r)
            if v is not None:buckets.setdefault(k,[]).append(v)
    return [round(statistics.median(buckets[k])/2**20,3) if k in buckets else None for k in range((end-start+300*NS-1)//(300*NS))]


def inspect(d):
    report={'evidencePass':False,'errors':[]}
    faults=report['errors']
    try:
        saved=load(d/'room-verification.json'); fresh=verify(d)
        if saved!=fresh:faults.append('saved strict verdict does not match raw evidence')
        report['strictWallAndTransportPass']=fresh['pass'];report['strictErrors']=fresh['errors']
        if not load(d/'conditions.json')['observeOwnerRuntime']:faults.append('runtime observation not requested')
        w=load(d/'window.json');start,end=w['StartNS'],w['EndNS'];rooms=[];spikes=[];triggered=collections.Counter()
        for k in [1,2]:
            p=d/f'room-{k}';o=load(p/'owner-result.json');trace=load(p/'client-source-trace.json');vr=fresh['rooms'][k-1]
            m,events,room_triggers=world_clock(p,start,end,o['worldClockStartTick'],trace['tickAndSourceNS']);rooms.append(m);spikes.append(events);triggered.update(room_triggers)
            spool=o['tickSpool'];m['tickSpool']=spool
            if not (spool['sealed'] and spool['writtenRows']==m['rows'] and spool['overflowRows']==0 and 1<=spool['peakCheckedOutPages']<=spool['pageCount'] and spool['pageRows']*spool['pageCount']==spool['capacityRows']==512):faults.append(f'room {k}: incomplete or unbounded tick spool')
            if m['rows']!=vr['steps'] or m['actualPublications']!=vr['authorityPublications'] or m['nonconformingTimingRows'] or m['onWireSourceMismatches'] or not o['completeWindow'] or o['tickOverflow'] or o.get('tickFileError'):faults.append(f'room {k}: timing rows or exact source stamps inconsistent')
        report['rooms']=rooms;common=common_steps(*spikes);report['commonSlowWorldSteps']=common
        report['ownerRSSMedianMiBBy5Min']=five_minute(load(d/'process-samples.json'),start,end,lambda r:r['unixNS'],lambda r:r['roles'].get('owner',{}).get('rssBytes') or None)
        from observe_runtime import summarize
        report['ownerRuntime']=summarize(load(d/'owner-runtime.json'),start,end,common['largest'],rooms,triggered)
        faults.extend(report['ownerRuntime']['errors'])
        report['evidencePass']=not faults
    except (OSError,KeyError,ValueError,TypeError,IndexError,ZeroDivisionError,OverflowError) as exc:
        faults.append('missing or inconsistent observation evidence: '+str(exc))
    return report

if __name__=='__main__':
    ap=argparse.ArgumentParser(description=__doc__);ap.add_argument('trial',type=Path);args=ap.parse_args();v=inspect(args.trial);print(json.dumps(v,indent=2));raise SystemExit(not v['evidencePass'])
