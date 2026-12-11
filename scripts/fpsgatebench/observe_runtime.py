"""Offline interpretation of schema 1; distinguish GC cycle time bounds from coincident scheduler samples."""
import collections
import math
import statistics


def summarize(raw,start,end,common,rooms,expected):
    errors=[]
    def need(ok,why):
        if not ok and why not in errors:errors.append(why)
    samples=raw['samples'];spikes=raw['spikes'] or [];bounds=raw['histogramBoundsSec'];gaps=raw['gaps'];period=raw['periodNS']
    need(raw['scope']=='shared-owner-process' and raw['schemaVersion']==1 and raw['drained'] and raw['windowCovered'] and raw['fixedReportBackingBytes']>0 and raw['windowStartNS']==start and raw['windowEndNS']==end and period==10**9 and raw['spikeThresholdNS']==50_000_000,'runtime configuration/window')
    need(len(samples)<=raw['sampleLimit'] and len(samples)>=2 and len(spikes)<=raw['spikeLimit'] and raw['triggers']==len(spikes),'runtime sample or event count')
    need(all(gaps[k]==0 for k in ('missedPeriods','sampleOverflow','queueFull','afterClose','spikeOverflow','invalidMetricReads')),'runtime coverage/capacity gap')
    need(samples[0]['kind']=='baseline' and samples[-1]['kind']=='stop' and samples[0]['readEndNS']<=start and samples[-1]['readStartNS']>=end,'runtime samples do not bracket full formal window')
    need(all(math.isfinite(x) for x in bounds) and len(bounds)>1 and all(b>a for a,b in zip(bounds,bounds[1:])), 'invalid native runtime histogram edges')
    fields=('gcPauseDelta','otherPauseDelta','schedLatencyDelta')
    retained_bytes=0
    for i,s in enumerate(samples):
        need(s['readEndNS']>=s['readStartNS'] and s['readDurationNS']>=0 and s['heapObjectBytes']<=s['heapInuseBytes'] and min(s[k] for k in ('heapObjects','heapLiveBytes','heapFreeBytes','heapReleasedBytes','autoGCCycles'))>=0,'inconsistent runtime sample')
        if i:
            p=samples[i-1];need(s['elapsedNS']>p['elapsedNS'] and s['readStartNS']>=p['readEndNS'] and 0<=s['slot']-p['slot']<=1 and s['autoGCCycles']>=p['autoGCCycles'] and s['retainedHistogramBackingBytes']>=p['retainedHistogramBackingBytes'],'non-contiguous runtime sampling')
        for k in fields:
            pairs=s[k] or [];need(len(set(j for j,_ in pairs))==len(pairs) and all(0<=j<=len(bounds) and count>0 for j,count in pairs),'invalid interval histogram')
        retained_bytes+=16*sum(len(s[k] or []) for k in fields)
        need(retained_bytes==s['retainedHistogramBackingBytes'],'sampler retained histogram capacity accounting')
    def key(x):return (x['endNS'],x['workNS'],x['startLateNS'])
    need(collections.Counter(key(s) for s in spikes)==expected,'spike triggers do not match actual source-window owner CSVs')
    indexed={key(s):s for s in spikes};no_gc_bounds=0
    for s in spikes:
        need(s['scheduledNS']==s['endNS']-s['workNS']-s['startLateNS'] and s['beganNS']==s['endNS']-s['workNS'],'incoherent runtime spike interval')
        any_missing=False
        for field,lo in [('workGC',s['beganNS']),('scheduledGC',s['scheduledNS'])]:
            item=s[field];status=item['status']
            if status=='bracketed':need(item['previousEndNS']<lo<=s['endNS']<=item['throughEndNS'] and item['cyclePauseUpperNS']>=0,'invalid GC-cycle bracket')
            else:any_missing=True;need(status in ('await_next_gc','history_gap','clock_order'),'invalid GC bracket status')
        no_gc_bounds+=int(any_missing)
    need(no_gc_bounds==gaps['unbracketedGC'],'GC bracket count mismatch')
    def interval_context(lo,hi):
        counts={k:collections.Counter() for k in fields};intervals=0
        for p,s in zip(samples,samples[1:]):
            if p['readStartNS']>hi or s['readEndNS']<lo:continue
            intervals+=1
            for k in fields:
                for j,n in (s[k] or []):counts[k][j]+=n
        out={'candidateSampleIntervals':intervals}
        for k,c in counts.items():
            j=max(c) if c else None
            out[k]={'events':sum(c.values()),'largestBucketLowerMS':bounds[j-1]*1000 if j is not None and j>0 else None,'largestBucketUpperMS':bounds[j]*1000 if j is not None and j<len(bounds) else None}
        return out
    def work_info(ev):
        s=indexed.get((ev['endNS'],ev['workNS'],ev['lateNS']))
        return {'tick':ev['tick'],'endNS':ev['endNS'],'workMS':round(ev['workNS']/1e6,3),'workGC':s['workGC'] if s else None,'scheduledGC':s['scheduledGC'] if s else None}
    common_obs=[{'overlapMS':round(pair['overlapNS']/1e6,3),'room1':work_info(pair['room1']),'room2':work_info(pair['room2']),'coarseProcessContext':interval_context(pair['fromUnixNS'],pair['untilUnixNS'])} for pair in common]
    largest=[{'room':i+1,**work_info(m['worstOwnerWork']),'coarseProcessContext':interval_context(m['worstOwnerWork']['endNS']-m['worstOwnerWork']['workNS'],m['worstOwnerWork']['endNS'])} for i,m in enumerate(rooms)]
    window=[s for s in samples if start<=s['readStartNS']<end];need(bool(window),'no runtime samples inside formal window')
    bins=collections.defaultdict(list)
    for s in window:bins[(s['readStartNS']-start)//300_000_000_000].append(s)
    chunks=[]
    for i in range((end-start+300_000_000_000-1)//300_000_000_000):
        rows=bins[i];need(bool(rows),'missing 5-minute runtime segment')
        if not rows:continue
        chunks.append({'samples':len(rows),'heapObjectsMedian':statistics.median(s['heapObjects'] for s in rows),**{k+'MedianMiB':round(statistics.median(s[k] for s in rows)/2**20,3) for k in ('heapLiveBytes','heapObjectBytes','heapInuseBytes','heapFreeBytes','heapReleasedBytes','retainedHistogramBackingBytes')}})
    return {'errors':errors,'fixedSampleAndSpikeBackingMiB':round(raw['fixedReportBackingBytes']/2**20,3),'retainedHistBackingAtStopMiB':round(samples[-1]['retainedHistogramBackingBytes']/2**20,3),'samplesInWindow':len(window),'gaps':gaps,'spikeTriggers':len(spikes),'unbracketedTriggers':no_gc_bounds,'autoGCCyclesBetweenFirstLastFormalSample':window[-1]['autoGCCycles']-window[0]['autoGCCycles'] if window else None,'gcHistoryReads':raw['gcStatsReads'],'maxGCHistoryReadMS':round(raw['maxGCStatsReadNS']/1e6,3),'fiveMinuteSegments':chunks,'largestCommonWorldSteps':common_obs,'worstWorkEachRoom':largest,'interpretation':'1 Hz interval histograms are process-wide; runtime GC brackets bound only recorded STW cycle pauses, not GC assist, preemption or OS scheduling. Absent brackets are unknown. HeapLive is last marked live, not RSS or a profile.'}
