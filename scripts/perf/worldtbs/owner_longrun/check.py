#!/usr/bin/env python3
"""Independent long-run diagnostic protocol; never a formal AB acceptance."""
import importlib.util
import pathlib

_path = pathlib.Path(__file__).resolve().parents[1] / 'owner_open' / 'check.py'
_spec = importlib.util.spec_from_file_location('owner_open_checks', _path)
legacy = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(legacy)
require, load, quantiles = legacy.require, legacy.load, legacy.quantiles
PROTOCOL = 'worldtbs.owner.longrun.v1'
PHASES = ['process_baseline','runtime_ready','battles_open','warmup_complete','load_start','load_stop','settled','flushed','authority_verified','campaigns_closed','fixture_cleanup_finished','scope_released','natural_cooldown_finished']


def validate_output(repo,base,out):
    repo,base,out=(p.resolve() for p in (repo,base,out))
    require(not out.is_relative_to(base), 'diagnostic output is inside frozen consumer')
    require(not out.is_relative_to(repo), 'diagnostic output is inside source worktree; archive separately')
    require(not out.exists(), 'new diagnostic destination required')


def shape_for(cfg):
    require(set(cfg)=={'profile','mode','stage','repeat','seconds','cooldown_seconds'}, 'wrong diagnostic configuration fields')
    require(cfg['stage'] in ['target','smoke'] and cfg['repeat']==0, 'wrong diagnostic stage/repeat')
    require(type(cfg['seconds']) is int and type(cfg['cooldown_seconds']) is int, 'non-integer diagnostic duration')
    shape=legacy.shape_for(cfg)
    if cfg['stage']=='smoke':
        require(cfg['seconds']==12 and cfg['cooldown_seconds']==2,'wrong diagnostic smoke duration')
    else:
        require(180<=cfg['seconds']<=3600 and cfg['cooldown_seconds']==30,'wrong diagnostic duration/cooldown')
    shape['seconds']=cfg['seconds']
    rounds=(shape['seconds']*shape['rate_numerator_per_battle']+shape['rate_denominator_per_battle']-1)//shape['rate_denominator_per_battle']
    require(cfg['mode']!='steady' or rounds+shape['warmup_rounds']<1026, 'steady would include expired states')
    return shape


def resources(data,cfg):
    shape=shape_for(cfg)
    require(data['protocol']==PROTOCOL and data['config']==cfg and data['shape']==shape,'resource configuration drift')
    require(data['execution_ok'] and not data['observation_errors'],'failed diagnostic execution/observations')
    require(data['forced_collection_requested'] is False and data['performance_accepted'] is False,'diagnostic mislabelled as formal/forced collection')
    phases=data['phases'];samples=data['memory_samples']
    require([p['name'] for p in phases]==PHASES,'missing/extra/out-of-order lifecycle phases')
    require(all(a['at_ns']<=b['at_ns'] for a,b in zip(phases,phases[1:])), 'invalid phase clock order')
    by_name={p['name']:p for p in phases}
    require(by_name['load_stop']['at_ns']-by_name['load_start']['at_ns']==cfg['seconds']*10**9,'load duration changed')
    require(by_name['natural_cooldown_finished']['at_ns']-by_name['scope_released']['at_ns']>=cfg['cooldown_seconds']*10**9,'natural cooldown truncated')
    require(data['cooldown_elapsed_ns']>=cfg['cooldown_seconds']*10**9, 'cooldown timer truncated')
    require(len(samples)>=3 and len(samples)==data['capture_count']<=data['capacity'], 'resource observations missing/truncated/unbounded')
    require([v['sequence'] for v in samples]==list(range(len(samples))), 'missing resource observation sequence')
    times=[v['at_ns'] for v in samples]
    require(all(a<=b for a,b in zip(times,times[1:])) and times[0]<=by_name['runtime_ready']['at_ns'] and times[-1]>=phases[-1]['at_ns'],'resource observations do not cover whole lifecycle')
    require(data['sampling_period_ns']==10**9 and all(v['rss_bytes']>0 for v in samples), 'invalid resource sampling')
    for field in ['total_alloc','mallocs','frees','gc_cycles','forced_gc_cycles','gc_pause_total_ns']:
        require(all(a[field]<=b[field] for a,b in zip(samples,samples[1:])), 'non-monotonic resource counter: '+field)
    require(all(v['forced_gc_cycles']==samples[0]['forced_gc_cycles'] for v in samples), 'forced GC occurred during natural observation')
    cool=[v for v in samples if v['at_ns']>=by_name['scope_released']['at_ns']]
    require(len(cool)>=2, 'no post-release resource observations')
    gc_delta=cool[-1]['gc_cycles']-cool[0]['gc_cycles']
    period=data['sampling_period_ns']
    nominal=(times[-1]-times[0]+period-1)//period
    slots={min((v-times[0])//period,nominal-1) for v in times}
    return dict(peak_sampled_rss_bytes=max(v['rss_bytes'] for v in samples),capture_count=len(samples),max_gap_ms=max(b-a for a,b in zip(times,times[1:]))/1e6,nominal_slots_without_observation=nominal-len(slots),
        natural_gc_delta=samples[-1]['gc_cycles']-samples[0]['gc_cycles'],forced_gc_delta=0,
        post_release=dict(natural_gc_delta=gc_delta,heap_alloc_first=cool[0]['heap_alloc'],heap_alloc_last=cool[-1]['heap_alloc'],heap_alloc_min=min(v['heap_alloc'] for v in cool),heap_objects_first=cool[0]['heap_objects'],heap_objects_last=cool[-1]['heap_objects'],rss_first=cool[0]['rss_bytes'],rss_last=cool[-1]['rss_bytes'],heap_released_last=cool[-1]['heap_released'],goroutines_first=cool[0]['goroutines'],goroutines_last=cool[-1]['goroutines']),
        entity_observations={p['name']:p['entities'] for p in phases},
        recovery_assessment='insufficient natural GC for retained-heap comparison' if gc_delta<1 else 'single-close observation only; repeated-cycle stability not yet established')


def bind_resources(data,raw,acceptance_sha):
    require(data.get('acceptance_file_sha256')==acceptance_sha and len(acceptance_sha)==64, 'resource report belongs to different execution evidence')
    phases={p['name']:p['at_ns'] for p in data['phases']}
    for phase,field in [('load_stop','load_stop_ns'),('settled','settled_ns'),('flushed','flush_completed_ns')]:
        require(phases[phase]-phases['load_start']==raw[field], 'resource/execution clock mismatch: '+phase)


def windows(raw,diagnostics,seconds=200):
    duration=raw['shape']['seconds'];resource=diagnostics['memory_samples']
    start=next(p['at_ns'] for p in diagnostics['phases'] if p['name']=='load_start')
    result=[]
    for lo in range(0,duration,seconds):
        hi=min(duration,lo+seconds)
        # Attribute the completion (including post-stop completions) to its
        # planned arrival window. A rejected plan remains in its denominator.
        planned=[s for s in raw['samples'] if lo*10**9<=s['planned_ns']<hi*10**9]
        done=[s for s in planned if s['status']=='completed']
        memory=[s for s in resource if lo*10**9<=s['at_ns']-start<hi*10**9]
        require(memory, 'missing resource window')
        phases={}
        for phase in sorted({s['execution']['phase'] for s in done}):
            rows=[s for s in done if s['execution']['phase']==phase]
            phases[phase]=dict(completed=len(rows),e2e=quantiles([s['execution']['step_end_ns']-s['planned_ns'] for s in rows]),step=quantiles([s['execution']['step_end_ns']-s['execution']['step_start_ns'] for s in rows]))
        result.append(dict(from_seconds=lo,to_seconds=hi,planned=len(planned),completed=len(done),busy=sum(s['status']=='busy' for s in planned),late=sum(s['status']=='late' for s in planned),
            e2e=quantiles([s['execution']['step_end_ns']-s['planned_ns'] for s in done]),step=quantiles([s['execution']['step_end_ns']-s['execution']['step_start_ns'] for s in done]),owner_commit=quantiles([v for s in done for v in s['execution']['owner_commit_ns']]),
            peak_sampled_rss_bytes=max(s['rss_bytes'] for s in memory),min_heap_alloc=min(s['heap_alloc'] for s in memory),last_heap_objects=memory[-1]['heap_objects'],allocated_between_first_last=memory[-1]['total_alloc']-memory[0]['total_alloc'],natural_gc_delta=memory[-1]['gc_cycles']-memory[0]['gc_cycles'],phases=phases))
    return result


def evaluate(folder,cfg):
    shape=shape_for(cfg)
    result=legacy.evaluate_execution(folder,cfg,shape,PROTOCOL,'TestWorldtbsOwnerLongRun','memory400')
    raw=load(folder/'openperf/acceptance.json');data=load(folder/'long-observations.json')
    res=resources(data,cfg)
    bind_resources(data,raw,legacy.sha(folder/'openperf/acceptance.json'))
    if cfg['stage']=='target' and res['peak_sampled_rss_bytes']>400*1048576:
        result['violations'].append('whole-lifecycle sampled RSS exceeds 400 MiB')
    result.pop('accepted');result.pop('is_target_slo')
    result.update(protocol=PROTOCOL,purpose='long-run diagnostic, not formal AB acceptance',performance_accepted=False,screen_limits_met=not result['violations'],resources=res,windows=windows(raw,data),limits=legacy.limits_for('memory400')[cfg['profile']])
    return result
