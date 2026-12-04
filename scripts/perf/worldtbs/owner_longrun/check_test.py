import copy
import json
import os
import pathlib
import tempfile
import unittest
import check


def config(profile='A',mode='steady',seconds=600):
    return dict(profile=profile,mode=mode,stage='target',repeat=0,seconds=seconds,cooldown_seconds=30)


def resource_fixture():
    cfg=dict(profile='A',mode='steady',stage='smoke',repeat=0,seconds=12,cooldown_seconds=2)
    phase_seconds=[0,1,2,3,4,16,16.1,16.2,16.3,16.4,17,17.1,19.1]
    phases=[dict(name=name,at_ns=int(at*10**9),entities=8 if 1<=i<=10 else -1) for i,(name,at) in enumerate(zip(check.PHASES,phase_seconds))]
    sample=dict(rss_bytes=100*1048576,heap_alloc=10,heap_inuse=20,heap_objects=3,heap_idle=40,heap_released=30,heap_sys=60,stack_inuse=5,sys=70,total_alloc=100,mallocs=10,frees=7,gc_cycles=1,forced_gc_cycles=0,gc_pause_total_ns=3,goroutines=4)
    samples=[dict(sample,sequence=i,at_ns=i*10**9) for i in range(21)]
    return cfg,dict(protocol=check.PROTOCOL,config=cfg,shape=check.shape_for(cfg),execution_ok=True,observation_errors=[],forced_collection_requested=False,performance_accepted=False,phases=phases,memory_samples=samples,capture_count=21,capacity=200,cooldown_elapsed_ns=2100000000,sampling_period_ns=10**9)


class LongChecks(unittest.TestCase):
    def test_output_isolation(self):
        root=pathlib.Path(os.environ['WORLDTBS_TEST_WORK'])
        repo=root/'hypothetical-source';base=root/'hypothetical-frozen-consumer'
        destination=pathlib.Path(tempfile.mkdtemp(prefix='owner-long-path-',dir=root))/'not-created'
        check.validate_output(repo,base,destination)
        for bad in [base/'nested',base,repo/'scripts/perf/recursive',repo]:
            with self.assertRaises(ValueError):check.validate_output(repo,base,bad)
        with self.assertRaises(ValueError):check.validate_output(repo,base,destination.parent)

    def test_execution_resource_clock_and_identity_binding(self):
        _,original=resource_fixture();original['acceptance_file_sha256']='a'*64
        phase={p['name']:p['at_ns'] for p in original['phases']}
        raw={field:phase[name]-phase['load_start'] for name,field in [('load_stop','load_stop_ns'),('settled','settled_ns'),('flushed','flush_completed_ns')]}
        check.bind_resources(original,raw,'a'*64)
        for name in ['load_stop','settled','flushed','load_start']:
            changed=copy.deepcopy(original)
            next(p for p in changed['phases'] if p['name']==name)['at_ns']+=1
            with self.assertRaisesRegex(ValueError,'clock mismatch'):check.bind_resources(changed,raw,'a'*64)
        with self.assertRaisesRegex(ValueError,'different execution'):check.bind_resources(original,raw,'b'*64)

    def test_candidate_modes_cannot_be_combined(self):
        from unittest.mock import patch
        import run
        with patch('sys.argv',['run.py','--base-project','unused','--base-manifest','unused','--out','unused','--memory-candidates','--control-snapshot-cache']):
            with self.assertRaisesRegex(ValueError,'select one candidate representation'):
                run.main()

    def test_fixed_limits_not_changed(self):
        self.assertEqual(check.legacy.limits_for('memory400'),{
            'A':dict(e2e_p99_ms=800,step_p95_ms=600,commit_p99_ms=75,rss_bytes=419430400),
            'B':dict(e2e_p99_ms=1500,step_p95_ms=1000,commit_p99_ms=50,rss_bytes=419430400)})
        self.assertEqual(check.legacy.shape_for(config())['seconds'],180)
        self.assertEqual(len(check.legacy.matrix()),20)

    def test_round_count_and_boundaries(self):
        for p,seconds,rounds in [('A',600,900),('B',600,450),('A',670,1005),('B',1340,1005)]:
            shape=check.shape_for(config(p,seconds=seconds))
            self.assertEqual((seconds*3+shape['rate_denominator_per_battle']-1)//shape['rate_denominator_per_battle'],rounds)
        for p,seconds in [('A',671),('B',1341)]:
            with self.assertRaisesRegex(ValueError,'expired'):check.shape_for(config(p,seconds=seconds))
        self.assertEqual(check.shape_for(config('A','lifecycle',3600))['seconds'],3600)

    def test_bad_configuration(self):
        for patch in [dict(stage='overload'),dict(repeat=1),dict(seconds=3601),dict(seconds=600.0),dict(cooldown_seconds=0),dict(surprise=True)]:
            with self.assertRaises(ValueError):check.shape_for(dict(config(),**patch))

    def test_longrun_cannot_enter_formal_protocol(self):
        cfg=config()
        root=pathlib.Path(tempfile.mkdtemp(prefix='owner-long-negative-',dir=os.environ['WORLDTBS_TEST_WORK']))
        (root/'openperf').mkdir()
        (root/'openperf/acceptance.json').write_text(json.dumps(dict(protocol=check.PROTOCOL,config=cfg,shape=check.shape_for(cfg))))
        with self.assertRaisesRegex(ValueError,'configuration drift'):
            check.legacy.evaluate(root,cfg,'memory400')

    def test_valid_single_close_is_not_recovery_pass(self):
        cfg,data=resource_fixture();result=check.resources(data,cfg)
        self.assertIn('insufficient natural GC',result['recovery_assessment'])
        self.assertEqual(result['forced_gc_delta'],0)
        self.assertNotIn('accepted',result)

    def test_missing_phases_and_truncated_samples(self):
        cfg,original=resource_fixture()
        for mutate in [lambda d:d['phases'].pop(10),lambda d:d['memory_samples'].pop(3),lambda d:d.update(cooldown_elapsed_ns=1),lambda d:d['phases'][-1].update(at_ns=18000000000),lambda d:d.update(execution_ok=False),lambda d:d.update(performance_accepted=True)]:
            data=copy.deepcopy(original);mutate(data)
            with self.assertRaises(ValueError):check.resources(data,cfg)

    def test_forced_collection_is_not_natural_recovery(self):
        cfg,data=resource_fixture();data['memory_samples'][-1]['forced_gc_cycles']=1
        with self.assertRaisesRegex(ValueError,'forced GC'):check.resources(data,cfg)

    def test_tail_completion_kept_in_arrival_window(self):
        _,data=resource_fixture()
        # Two plans in window one, with the completion spilling into window two.
        raw=dict(shape=dict(seconds=400),samples=[
            dict(planned_ns=199000000000,status='completed',execution=dict(phase='steady_filled',step_start_ns=199100000000,step_end_ns=201000000000,owner_commit_ns=[100])),
            dict(planned_ns=199500000000,status='busy',execution={})])
        data['memory_samples']=[dict(data['memory_samples'][0],at_ns=int((4+t)*1e9)) for t in [0,199,200,399]]
        result=check.windows(raw,data)
        self.assertEqual((result[0]['planned'],result[0]['completed'],result[0]['busy']),(2,1,1))
        self.assertEqual(result[0]['e2e']['max_ms'],2000)
        self.assertEqual(result[1]['planned'],0)
        self.assertIsNone(result[0]['e2e']['p99_ms'])


if __name__=='__main__':unittest.main()
