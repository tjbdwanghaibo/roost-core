#!/usr/bin/env python3
"""Independent evaluator for the confirmed worldtbs.owner.ab.v1 contract.
A valid execution may fail its SLO. Never turn a performance violation into a
functional PASS or omit rejected/late planned arrivals from acceptance.
"""
import hashlib
import json
import math
import pathlib

PROTOCOL = 'worldtbs.owner.ab.v1'
LIMITS = {
    'A': dict(e2e_p99_ms=800, step_p95_ms=600, commit_p99_ms=75, rss_bytes=256*1048576),
    'B': dict(e2e_p99_ms=1500, step_p95_ms=1000, commit_p99_ms=50, rss_bytes=320*1048576),
}


RSS_POLICIES = {
    'original': {'A': 256*1048576, 'B': 320*1048576},
    'memory400': {'A': 400*1048576, 'B': 400*1048576},
}


def limits_for(rss_policy='original'):
    require(rss_policy in RSS_POLICIES, 'unknown confirmed RSS policy')
    return {profile: dict(values, rss_bytes=RSS_POLICIES[rss_policy][profile]) for profile,values in LIMITS.items()}


def require(condition, message):
    if not condition:
        raise ValueError(message)


def load(path):
    return json.loads(path.read_text())


def sha(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def shape_for(cfg):
    require(cfg['profile'] in LIMITS and cfg['mode'] in ['steady','lifecycle'], 'unknown profile or mode')
    if cfg['profile']=='A':
        shape=dict(battles=4,units_per_battle=16,states_per_owner=8,rate_numerator_per_battle=3,rate_denominator_per_battle=2)
    else:
        shape=dict(battles=1,units_per_battle=64,states_per_owner=16,rate_numerator_per_battle=3,rate_denominator_per_battle=4)
    shape.update(warmup_rounds=20,seconds=180)
    if cfg['stage']=='target':
        require(cfg['repeat'] in [0,1,2], 'bad target repeat')
    elif cfg['stage']=='overload':
        require(cfg['repeat']==0,'bad overload repeat');shape.update(seconds=30,rate_numerator_per_battle=6)
    elif cfg['stage']=='smoke':
        require(cfg['repeat']==0,'bad smoke repeat');shape.update(battles=2,units_per_battle=4,warmup_rounds=2,seconds=12,rate_numerator_per_battle=3,rate_denominator_per_battle=2)
    else:
        raise ValueError('unknown stage')
    return shape


def matrix(include_smokes=True):
    cases=[]
    for stage in (['smoke','target','overload'] if include_smokes else ['target','overload']):
        for profile in ['A','B']:
            for mode in ['steady','lifecycle']:
                for repeat in range(3 if stage=='target' else 1):
                    cases.append((stage[0]+profile.lower()+'_'+mode[0]+str(repeat),dict(profile=profile,mode=mode,stage=stage,repeat=repeat)))
    return cases


def quantiles(values):
    values=sorted(values)
    if not values:
        return dict(n=0,p50_ms=None,p95_ms=None,p99_ms=None,max_ms=None)
    require(all(isinstance(v,int) and v>=0 for v in values), 'invalid latency')
    def q(p):return values[max(0,math.ceil(p*len(values))-1)]/1e6
    return dict(n=len(values),p50_ms=q(.5),p95_ms=q(.95),p99_ms=q(.99) if len(values)>=100 else None,max_ms=q(1))


def expected_phase(mode,states,round_number):
    if mode=='steady':
        require(2<=round_number<1026,'steady state window exhausted')
        return 'steady_filled',states,0,0
    if round_number%9==0:return 'lifecycle_expire_empty',0,0,states
    if round_number%9==1:return 'lifecycle_grant',states,states,0
    return 'lifecycle_live',states,0,0


def observation_stats(values,duration_ns,period_ns,field,capture_count,completed_ns):
    require(len(values)>=3 and len(values)==capture_count,'missing/truncated periodic '+field+' observations')
    require([v['sequence'] for v in values]==list(range(capture_count)),'missing/duplicate observation sequence: '+field)
    times=[v['at_ns'] for v in values]
    require(all(a<=b for a,b in zip(times,times[1:])) and times[0]<0 and times[-1]>=completed_ns>=duration_ns, 'incomplete pre-load/tail observation coverage: '+field)
    require(any(0<=t<duration_ns for t in times),'no offered-load observations: '+field)
    gaps=[b-a for a,b in zip(times,times[1:])]
    nominal_slots=math.ceil(duration_ns/period_ns)
    observed_slots={t//period_ns for t in times if 0<=t<duration_ns}
    return dict(n=len(values),scheduled_period_ms=period_ns/1e6,max_gap_ms=max(gaps)/1e6,first_ns=times[0],last_ns=times[-1],nominal_slots_without_observation=nominal_slots-len(observed_slots))


def register_identities(seen,identities):
    executors={p[0] for p in identities};battles={p[1] for p in identities}
    require(len(executors)==len(battles)==len(identities),'shared executor or battle within process')
    require(not seen['executors'].intersection(executors) and not seen['battles'].intersection(battles),'reused executor or battle across processes')
    seen['executors'].update(executors);seen['battles'].update(battles)


def evaluate(folder,cfg,rss_policy='original'):
    # Keep the formal entry point's protocol and fixed shape gate unchanged.
    return evaluate_execution(folder,cfg,shape_for(cfg),PROTOCOL,'TestWorldtbsOwnerOpenAcceptance',rss_policy)


def evaluate_execution(folder,cfg,shape,protocol,test_name,rss_policy):
    """Shared raw-evidence checks. Each protocol must validate its own shape first.
    This helper alone is not a formal acceptance gate.
    """
    raw=load(folder/'openperf/acceptance.json')
    require(raw['protocol']==protocol and raw['config']==cfg and raw['shape']==shape,'configuration drift')
    require(raw['race']==(cfg['stage']=='smoke') and raw['gomaxprocs']==2,'instrumentation/runtime mismatch')
    require(raw['open_loop'] and raw['queue_capacity_per_battle']==raw['worker_count_per_battle']==1,'wrong open-loop admission contract')
    require(raw['full_mongo_equality'] and raw['campaigns_closed'] and not raw['observation_errors'],'missing functional/observation checks')
    log=(folder/'process.log').read_text()
    require('--- PASS: '+test_name+' ' in log and '--- FAIL:' not in log and '--- SKIP:' not in log,'test not actually passed')
    duration=shape['seconds']*1_000_000_000;battles=shape['battles'];units=shape['units_per_battle'];states=shape['states_per_owner']
    per_battle=(shape['seconds']*shape['rate_numerator_per_battle']+shape['rate_denominator_per_battle']-1)//shape['rate_denominator_per_battle']
    samples=raw['samples'];require(raw['load_stop_ns']==duration and raw['planned']==len(samples)==per_battle*battles,'missing planned arrivals')
    require(raw['warmup_rounds']==shape['warmup_rounds'],'warmup changed')
    completed=[0]*battles;counts={};phases={};end_to_end=[];service=[];commits=[];dispatch=[];queue=[];cpu_residual=[]
    for index,sample in enumerate(samples):
        ordinal,battle=divmod(index,battles)
        planned=ordinal*shape['rate_denominator_per_battle']*1_000_000_000//shape['rate_numerator_per_battle']
        require((sample['index'],sample['ordinal'],sample['battle'],sample['planned_ns'])==(index,ordinal+1,battle,planned),'incorrect absolute plan')
        require(planned<=sample['offered_ns'],'offer predates planned arrival')
        status=sample['status'];counts[status]=counts.get(status,0)+1
        require(status in ['completed','busy','late'],'unsettled or failed request')
        dispatch.append(sample['offered_ns']-planned)
        e=sample['execution']
        if status!='completed':
            require(sample['dequeued_ns']==0 and e['round']==0 and not e['owner_commit_ns'] and e['step_start_ns']==e['step_end_ns']==e['verified_ns']==0,'rejected request executed business work')
            if status=='late':require(sample['offered_ns']>=duration,'premature late rejection')
            else:require(sample['offered_ns']<duration,'busy outside offering interval')
            continue
        require(sample['offered_ns']<duration,'admitted after offering interval')
        require(sample['offered_ns']<=sample['dequeued_ns']<=e['step_start_ns']<=e['step_end_ns']<=e['verified_ns']<=raw['settled_ns'],'invalid request clock order or tail after settled')
        completed[battle]+=1;round_number=shape['warmup_rounds']+completed[battle]
        phase,active,applied,expired=expected_phase(cfg['mode'],states,round_number)
        require((e['round'],e['phase'],e['active_states_per_owner'],e['applied'],e['expired'])==(round_number,phase,active,applied*units,expired*units),'wrong executed round/state lifecycle')
        commit=e['owner_commit_ns'];step=e['step_end_ns']-e['step_start_ns'];e2e=e['step_end_ns']-planned
        require(len(commit)==units and all(isinstance(n,int) and n>=0 for n in commit) and sum(commit)<=step,'bad commit timing/count')
        end_to_end.append(e2e);service.append(step);commits.extend(commit);queue.append(e['step_start_ns']-sample['offered_ns']);cpu_residual.append(step-sum(commit))
        part=phases.setdefault(phase,dict(e2e=[],step=[],commits=[],active_states=active));part['e2e'].append(e2e);part['step'].append(step);part['commits'].extend(commit)
    require(counts==raw['counts'] and completed==raw['executed_per_battle'],'mismatched execution counts')
    if cfg['mode']=='lifecycle':require('lifecycle_expire_empty' in phases and 'lifecycle_grant' in phases,'lifecycle not exercised')
    stats=raw['final_projection_stats']
    require(all(stats[k]==0 for k in ['WALUnacked','ProjectionFailures','FatalProjectionConflicts','AdmissionRejected']),'final persistence errors/backlog')
    wal=raw['projection_samples'];rss=raw['memory_samples']
    wal_coverage=observation_stats(wal,duration,20_000_000,'WAL',raw['projection_capture_count'],raw['flush_completed_ns']);rss_coverage=observation_stats(rss,duration,1_000_000_000,'RSS',raw['memory_capture_count'],raw['flush_completed_ns'])
    require(all(not v['projection_failures'] and not v['fatal_projection_conflicts'] and not v['admission_rejected'] for v in wal),'persistence failure observed during load')
    require(all(v['rss_bytes']>0 for v in rss),'missing RSS values')
    require(len(wal)<=raw['projection_capacity'] and len(rss)<=raw['memory_capacity'],'unbounded observation storage')
    authority=folder/'openperf/authority.json';require(sha(authority)==raw['authority_file_sha256'],'authority hash mismatch')
    rows=load(authority);initial=load(folder/'openperf/measurement-start.json')
    require(set(rows)==set(initial)=={str(100001+i) for i in range(battles*units)},'incomplete authoritative roster')
    identities={}
    for key,row in rows.items():
        value=json.loads(row['state_v1']);before=json.loads(initial[key]['state_v1']);u=value['unit'];receipt=value['last_commit'];battle=(int(key)-100001)//units
        round_number=shape['warmup_rounds']+completed[battle]
        require(u['id']==before['unit']['id']==(int(key)<<10)|14,'owner identity mismatch')
        require(before['unit']['round']==shape['warmup_rounds'] and u['round']==round_number,'authority round mismatch')
        require(value['initialized'] and value['v']==1 and value['executor']==before['executor'] and value['generation']==before['generation'],'owner incarnation changed')
        require(value['worldtbs_charge']==1_000_000-(round_number+1)//2 and row['revision']==initial[key]['revision']+completed[battle],'rejection charged or advanced revision / lost accepted commit')
        require(receipt['revision']==row['revision']==receipt['expected_revision']+1 and receipt['key']['round']==round_number and receipt['key']['unit_id']==u['id'],'final receipt mismatch')
        require(len(bytes.fromhex(receipt['digest']))==32,'bad receipt digest')
        effects=json.loads(u['effects_state']) if u['effects_state'] else {};active=len(effects.get('buffs',{}).get('active',[]))
        require(active==expected_phase(cfg['mode'],states,round_number)[1],'final authority state count')
        identity=(value['executor'],receipt['key']['battle_id']);require(all(identity) and identities.setdefault(battle,identity)==identity,'per-battle identity differs')
    register_identities({'executors':set(),'battles':set()},list(identities.values()))
    settled=raw['settled_ns']-duration;flush=raw['flush_completed_ns']-duration
    require(0<=settled<=flush and 0<=raw['flush_call_ns']<=raw['flush_completed_ns']-raw['settled_ns'],'invalid stop/flush clock')
    result=dict(config=cfg,shape=shape,planned=len(samples),completed=sum(completed),busy=counts.get('busy',0),late=counts.get('late',0),e2e=quantiles(end_to_end),step=quantiles(service),owner_commit=quantiles(commits),dispatch_lag=quantiles(dispatch),queue_and_preparation=quantiles(queue),step_minus_commit=quantiles(cpu_residual),
                stop_to_settled_ms=settled/1e6,stop_to_flushed_ms=flush/1e6,flush_call_ms=raw['flush_call_ns']/1e6,peak_sampled_wal_unacked=max(v['wal_unacked'] for v in wal),peak_sampled_rss_bytes=max(v['rss_bytes'] for v in rss),wal_observation=wal_coverage,rss_observation=rss_coverage,
                authority_sha256=sha(authority),identities=[list(v) for v in identities.values()],phases={key:dict(e2e=quantiles(v['e2e']),step=quantiles(v['step']),owner_commit=quantiles(v['commits']),active_states_per_owner=v['active_states']) for key,v in phases.items()},functional_verified=True)
    result['violations']=judge(result,raw['drain_timed_out'],rss_policy)
    result['accepted']=not result['violations']
    result['is_target_slo']=cfg['stage']=='target'
    return result


def judge(result,drain_timed_out=False,rss_policy='original'):
    cfg=result['config'];violations=[];confirmed_limits=limits_for(rss_policy)
    if drain_timed_out or result['stop_to_settled_ms']>30000:violations.append('accepted work did not settle within 30 seconds of stop')
    if result['late']:violations.append('planned request was not offered before stop')
    if cfg['stage'] in ['target','smoke'] and result['completed']!=result['planned']:violations.append('not every planned request completed successfully')
    if cfg['stage']=='target':
        limits=confirmed_limits[cfg['profile']]
        for name,actual,maximum in [('e2e_p99_ms',result['e2e']['p99_ms'],limits['e2e_p99_ms']),('step_p95_ms',result['step']['p95_ms'],limits['step_p95_ms']),('commit_p99_ms',result['owner_commit']['p99_ms'],limits['commit_p99_ms']),('rss_bytes',result['peak_sampled_rss_bytes'],limits['rss_bytes']),('sampled_wal_unacked',result['peak_sampled_wal_unacked'],256),('stop_to_flushed_ms',result['stop_to_flushed_ms'],2000)]:
            if actual is None or actual>maximum:violations.append(f'{name}: {actual} exceeds {maximum} or insufficient samples')
    return violations
