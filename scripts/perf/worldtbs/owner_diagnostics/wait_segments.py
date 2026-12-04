#!/usr/bin/env python3
"""Decompose individual request waiting using recorded same-battle clocks.
No percentile subtraction and no claim of CPU or off-CPU attribution.
"""
import argparse
import importlib.util
import json
import pathlib

SPEC=importlib.util.spec_from_file_location('open_check',pathlib.Path(__file__).parents[1]/'owner_open/check.py')
check=importlib.util.module_from_spec(SPEC);SPEC.loader.exec_module(check)


def main():
    parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('root',type=pathlib.Path);parser.add_argument('--out',type=pathlib.Path,required=True);args=parser.parse_args()
    check.require(not args.out.exists(),'new wait analysis required');top=check.load(args.root/'summary.json');cases=[]
    for result in top['runs']:
        if result['config']['stage']!='target':continue
        raw=check.load(args.root/result['label']/'openperf/acceptance.json');previous={};rows=[];busy=[]
        for sample in raw['samples']:
            if sample['status']!='completed':continue
            e=sample['execution'];prev=previous.get(sample['battle']);offered=sample['offered_ns'];dequeued=sample['dequeued_ns']
            prior_step=prior_verify=0
            if prev:
                p=prev['execution'];check.require(p['verified_ns']<=dequeued,'same-battle workers overlap')
                prior_step=max(0,p['step_end_ns']-offered)
                prior_verify=max(0,p['verified_ns']-max(offered,p['step_end_ns']))
                residual=max(0,dequeued-max(offered,p['verified_ns']))
            else:residual=dequeued-offered
            preparation=e['step_start_ns']-dequeued
            check.require(prior_step+prior_verify+residual+preparation==e['step_start_ns']-offered,'wait decomposition does not close')
            row=dict(index=sample['index'],battle=sample['battle'],ordinal=sample['ordinal'],round=e['round'],phase=e['phase'],planned_s=sample['planned_ns']/1e9,prior_index=prev['index'] if prev else None,e2e_ns=e['step_end_ns']-sample['planned_ns'],dispatch_ns=offered-sample['planned_ns'],queue_and_preparation_ns=e['step_start_ns']-offered,wait_until_prior_step_end_ns=prior_step,overlap_prior_verification_ns=prior_verify,post_prior_verification_wait_ns=residual,preparation_ns=preparation,current_step_ns=e['step_end_ns']-e['step_start_ns'],current_commit_sum_ns=sum(e['owner_commit_ns']),current_verification_ns=e['verified_ns']-e['step_end_ns'])
            rows.append(row);previous[sample['battle']]=sample
        fields=['e2e_ns','dispatch_ns','queue_and_preparation_ns','wait_until_prior_step_end_ns','overlap_prior_verification_ns','post_prior_verification_wait_ns','preparation_ns','current_step_ns','current_commit_sum_ns','current_verification_ns']
        for sample in raw['samples']:
            if sample['status']!='busy':continue
            neighbors=[]
            for other in raw['samples']:
                if other['battle']==sample['battle'] and other['status']=='completed' and abs(other['planned_ns']-sample['planned_ns'])<3_000_000_000:
                    e=other['execution'];neighbors.append(dict(index=other['index'],ordinal=other['ordinal'],round=e['round'],planned_s=other['planned_ns']/1e9,offered_s=other['offered_ns']/1e9,dequeued_s=other['dequeued_ns']/1e9,step_start_s=e['step_start_ns']/1e9,step_end_s=e['step_end_ns']/1e9,verified_s=e['verified_ns']/1e9))
            busy.append(dict(index=sample['index'],battle=sample['battle'],ordinal=sample['ordinal'],planned_s=sample['planned_ns']/1e9,offered_s=sample['offered_ns']/1e9,neighbors=neighbors))
        item=dict(label=result['label'],quantiles={field:check.quantiles([r[field] for r in rows]) for field in fields},total_ns={field:sum(r[field] for r in rows) for field in fields},slowest=sorted(rows,key=lambda r:r['e2e_ns'],reverse=True)[:12],largest_waits=sorted(rows,key=lambda r:r['queue_and_preparation_ns'],reverse=True)[:12],busy=busy)
        cases.append(item)
        print(result['label'],'queue/prep p99 ms',item['quantiles']['queue_and_preparation_ns']['p99_ms'],'sum wait components ms',[(field,round(item['total_ns'][field]/1e6,3)) for field in ['wait_until_prior_step_end_ns','overlap_prior_verification_ns','post_prior_verification_wait_ns','preparation_ns']])
    args.out.parent.mkdir(parents=True,exist_ok=True);args.out.write_text(json.dumps(dict(cases=cases,notes=['Timestamp partitions close for each request; quantiles of partitions do not add.','Prior Step includes compute, proof, Commit and scheduling; post-prior-verification wait includes worker epilogue and scheduling.','Busy-neighbor times bracket observations, not atomic queue transition timestamps.']),indent=2)+'\n');print('saved',args.out)


if __name__=='__main__':main()
