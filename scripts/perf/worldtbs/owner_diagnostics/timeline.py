#!/usr/bin/env python3
"""Read-only analysis of archived acceptance samples; never changes the verdict.
Run under the existing serial lock. Bucket boundaries use planned arrival times.
"""
import argparse
import hashlib
import importlib.util
import json
import pathlib

SPEC=importlib.util.spec_from_file_location('open_check',pathlib.Path(__file__).parents[1]/'owner_open/check.py')
check=importlib.util.module_from_spec(SPEC);SPEC.loader.exec_module(check)


def digest(path):return hashlib.sha256(path.read_bytes()).hexdigest()
def ms(ns):return ns/1e6


def analyze(root):
    source=check.load(root/'sources.sha256.json')
    check.require(digest(pathlib.Path(SPEC.origin))==source['scripts/perf/worldtbs/owner_open/check.py'],'evaluator differs from frozen acceptance inputs')
    top=check.load(root/'summary.json');results=[]
    for row in top['runs']:
        if row['config']['stage']!='target':continue
        folder=root/row['label'];raw=check.load(folder/'openperf/acceptance.json')
        recomputed=check.evaluate(folder,row['config'])
        for name,value in recomputed.items():check.require(row[name]==value,'raw/summary mismatch: '+row['label']+'/'+name)
        memory=raw['memory_samples'];samples=raw['samples'];buckets=[]
        for start in range(0,180,30):
            end=start+30;mem=[m for m in memory if start*1e9<=m['at_ns']<end*1e9]
            requests=[s for s in samples if start*1e9<=s['planned_ns']<end*1e9];ok=[s for s in requests if s['status']=='completed']
            delta_s=(mem[-1]['at_ns']-mem[0]['at_ns'])/1e9
            bucket=dict(start_s=start,end_s=end,planned=len(requests),completed=len(ok),busy=sum(s['status']=='busy' for s in requests),late=sum(s['status']=='late' for s in requests),rss_first_mib=mem[0]['rss_bytes']/1048576,rss_last_mib=mem[-1]['rss_bytes']/1048576,rss_peak_mib=max(m['rss_bytes'] for m in mem)/1048576,heap_alloc_last_mib=mem[-1]['heap_alloc']/1048576,heap_inuse_peak_mib=max(m['heap_inuse'] for m in mem)/1048576,gc_cycles=mem[-1]['gc_cycles']-mem[0]['gc_cycles'],memory_observation_delta_s=delta_s,total_alloc_delta_bytes=mem[-1]['total_alloc']-mem[0]['total_alloc'],alloc_mib_per_second=(mem[-1]['total_alloc']-mem[0]['total_alloc'])/1048576/delta_s,
                        e2e=check.quantiles([s['execution']['step_end_ns']-s['planned_ns'] for s in ok]),step=check.quantiles([s['execution']['step_end_ns']-s['execution']['step_start_ns'] for s in ok]),queue_and_preparation=check.quantiles([s['execution']['step_start_ns']-s['offered_ns'] for s in ok]),dispatch=check.quantiles([s['offered_ns']-s['planned_ns'] for s in requests]))
            buckets.append(bucket)
        tails=[]
        for sample in sorted((s for s in samples if s['status']=='completed'),key=lambda s:s['execution']['step_end_ns']-s['planned_ns'],reverse=True)[:12]:
            e=sample['execution'];before=max((m for m in memory if m['at_ns']<=e['step_start_ns']),key=lambda m:m['at_ns']);after=min((m for m in memory if m['at_ns']>=e['verified_ns']),key=lambda m:m['at_ns'])
            tails.append(dict(index=sample['index'],battle=sample['battle'],ordinal=sample['ordinal'],round=e['round'],phase=e['phase'],planned_s=sample['planned_ns']/1e9,e2e_ms=ms(e['step_end_ns']-sample['planned_ns']),dispatch_ms=ms(sample['offered_ns']-sample['planned_ns']),queue_and_preparation_ms=ms(e['step_start_ns']-sample['offered_ns']),step_ms=ms(e['step_end_ns']-e['step_start_ns']),commit_sum_ms=ms(sum(e['owner_commit_ns'])),noncommit_step_ms=ms(e['step_end_ns']-e['step_start_ns']-sum(e['owner_commit_ns'])),surrounding_memory_start_s=before['at_ns']/1e9,surrounding_memory_end_s=after['at_ns']/1e9,surrounding_gc_cycles=after['gc_cycles']-before['gc_cycles'],surrounding_rss_before_mib=before['rss_bytes']/1048576,surrounding_rss_after_mib=after['rss_bytes']/1048576))
        results.append(dict(label=row['label'],config=row['config'],accepted=row['accepted'],violations=row['violations'],raw_sha256=digest(folder/'openperf/acceptance.json'),buckets=buckets,slowest_requests=tails))
    return dict(source_root=str(root),cases=results,performance_accepted=top['performance_accepted'],notes=['GC and RSS around a slow request include other concurrent requests; this is temporal association, not causal attribution.','Bucket quantiles with fewer than 100 samples omit p99; no pooling to manufacture a percentile.','TotalAlloc deltas are cumulative allocated bytes, not retained heap or RSS growth.'])


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('root',type=pathlib.Path);parser.add_argument('--out',type=pathlib.Path,required=True);args=parser.parse_args()
    check.require(not args.out.exists(),'analysis output must be new');data=analyze(args.root);args.out.parent.mkdir(parents=True,exist_ok=True);args.out.write_text(json.dumps(data,indent=2)+'\n')
    for case in data['cases']:
        print(case['label'],'RSS last per 30s:',[round(b['rss_last_mib'],2) for b in case['buckets']],'alloc MiB/s:',[round(b['alloc_mib_per_second'],2) for b in case['buckets']],'max E2E ms:',case['slowest_requests'][0]['e2e_ms'])
    print('saved',args.out)


if __name__=='__main__':main()
