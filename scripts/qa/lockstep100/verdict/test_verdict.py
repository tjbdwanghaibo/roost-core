"""Offline synthetic regression evidence. No sockets, sessions, shaping, or real runs."""
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

import verdict as v

READY = 1_234_567_890_000_000
CUT = READY+16_000_000_000


def fixture(arm='kcp'):
    # Real reference frame CONTENT with deliberately synthetic times/counters.
    # 'complete' describes recorder integrity, not successful delivery.
    auth = [{'frame': f, 'hash': h, 'ops': ops, 'ns': READY+(f-1)*v.TICK+25_000_000,
             'before_tick_ns': READY+(f-1)*v.TICK+24_999_990, 'observed_at': 'before_live_offer'}
            for f,(h,ops) in v.REF.items()]
    app = [{'frame': r['frame'], 'hash': r['hash'], 'ns': r['ns']+100} for r in auth[:200]]
    return {'schema':'lockstep100/v1', 'run_id':'synthetic-'+arm, 'target':arm,
            'build':{'source_sha256':'a'*64, 'server_sha256':'b'*64, 'client_sha256':'b'*64},
            'scenario':{'fixture':v.TRACE, 'frames':320, 'tick_ns':v.TICK, 'deadline_rule':'ready+16s inclusive'},
            'match':{'id':'one', 'count':1, 'implementation':'framework/sync/lockstep.Match', 'seat_count':100},
            'clock':{'id':'CLOCK_MONOTONIC','os':'linux','boot_id':'synthetic','start_ns':READY-10**9,
                     'ready_ns':READY,'deadline_ns':CUT,'end_ns':CUT+2_000_000_000},
            'network':{'profile':{'up_loss_pct':5,'down_loss_pct':5},
                       'up':{'seen_packets':101,'dropped_packets':8},'down':{'seen_packets':98,'dropped_packets':4}},
            'traffic':{'boundary':'synthetic client IPv4, login through tail', **{d:{'ip_bytes':321_000,'ip_packets':5000,
                       'app_bytes':100_000,'app_messages':300} for d in ('up','down')}},
            'authority_complete':True, 'authority':auth, 'errors':[],
            'seats':[{'seat':n,'match_id':'one','complete':True,'transport':arm,
                      'negotiated':'RD05' if arm=='kcp' else 'QUIC-Hybrid','fallback':False,'fallback_by_deadline':False,
                      'applied':list(app),'snapshots':[],'closes':[],'errors':[],
                      'app':{d:{'bytes':1000,'messages':3} for d in ('up','down')}} for n in v.SEATS]}


def bound_lifecycle(d, n=1):
    s=d['seats'][n-1]; quic=d['target']=='quic'; stop=CUT+1_000_000_000
    def point(t, switched=False):
        return {'before_ns':t-1,'ns':t,'mode':3,'active':1 if switched else 2,
                'switches':int(switched),'compact_kcp':not quic,'quic':quic}
    s['client']={'seat':n,'dial_ns':READY-60,'generation':n+1000,'auth_ack_ns':READY-30,
                 'after_dial':point(READY-55),'tail_path':point(stop-10),'intentional_close_ns':stop}
    s['server']={'generation':n+1000,'admission':n,'join_ns':READY-10,'before_ack':point(READY-40),
                 'tail_path':point(stop-11),'closed_ns':stop+20,'closed_path':point(stop+25,True)}
    s['closes']=[{'ns':stop+20,'reason':'orderly cleanup','expected':True,'side':'server'}]
    d['clock']['client_teardown_start_ns']=stop; d['clock']['server_stop_start_ns']=stop+30
    return s,point


class VerdictTests(unittest.TestCase):
    def test_full_score_not_full_drain(self):
        r = v.Run(fixture()).report()
        self.assertEqual((r['status'],r['delivery_integrity'],r['schedule_status']), (v.PASS,)*3)
        self.assertEqual(r['score_window']['expected_frame_seat_pairs'],16_000)
        self.assertEqual(r['score_window']['witnessed_operations'],629_400)
        self.assertEqual(r['complete_authority_sha256'],'e3e4b32ac82653ad96582a1fae064157e2857e058beb527b03e887d410f98cb9')
        self.assertEqual(r['all_frames_diagnostic']['not_witnessed_correct_by_deadline'],12_000)
        self.assertEqual(r['score_window']['observed_first_correct_by_deadline_latency']['p99_ns'],100)
        self.assertEqual(r['score_window']['observed_by_deadline_latency_upper_bound']['p99_ns'],110)
        self.assertEqual(r['traffic']['up']['ip_bytes_per_rostered_seat_mean'],3210)
        self.assertEqual(r['per_seat'][3]['app']['up']['bytes'],1000)
        self.assertAlmostEqual(r['observed_network']['up']['observed_loss_pct'],800/101)

    def test_deadline_and_one_second_inclusive_1ns_late(self):
        d = fixture(); rows = d['seats'][0]['applied']; rows[-1] = {**rows[-1], 'ns':CUT}
        d['seats'][1]['applied'][-1] = {**rows[-1], 'ns':d['authority'][199]['ns']+10**9}
        r = v.Run(d).report(); self.assertEqual(r['status'],v.PASS)
        self.assertEqual(r['score_window']['all_pairs_witnessed_ns'],CUT)
        self.assertEqual(r['score_window']['correct_within_1s_and_by_deadline'],15_999)
        rows[-1] = {**rows[-1],'ns':CUT+1}
        r = v.Run(d).report(); self.assertEqual(r['status'],v.FAIL)
        self.assertEqual(r['seats_with_exact_f200_prefix_at_cutoff'],99)
        self.assertEqual(r['seats_with_exact_f200_prefix_at_tail'],100)
        self.assertEqual(r['all_seats_exact_f200_at_tail_caught_up_ns'],CUT+1)
        self.assertEqual(r['score_window']['first_correct_later'],1)
        self.assertEqual(r['score_window']['observed_first_correct_by_deadline_latency']['n'],15_999)

    def test_incomplete_recorder_absent_seat_and_known_non_delivery(self):
        d = fixture(); s = d['seats'][0]; s['applied'].pop(); s['complete'] = False
        r = v.Run(d); self.assertEqual(r.status(),v.UNKNOWN); self.assertEqual(r.delivery_status(),v.UNKNOWN)
        del d['seats'][2]
        r = v.Run(d).report(); self.assertEqual(r['score_window']['not_witnessed_correct_by_deadline'],161)
        s['complete'] = True
        r = v.Run(d); self.assertEqual(r.status(),v.FAIL)
        self.assertIn('missing_or_ambiguous_seat_stream',r.notes)
        self.assertIn('committed_frames_not_applied_by_deadline',r.notes)

    def test_duplicate_after_f200_invalidates_earlier_prefix(self):
        d = fixture(); rows = d['seats'][6]['applied']; rows.append({**rows[49], 'ns':CUT})
        r = v.Run(d).report(); self.assertEqual(r['status'],v.FAIL)
        self.assertEqual(r['per_seat'][7]['observed_exact_prefix'],49)
        self.assertEqual(r['score_window']['distinct_correct_by_deadline'],16_000-151)
        self.assertEqual(r['score_observed_ignoring_order_diagnostic']['distinct_correct_by_deadline'],16_000)

    def test_gap_then_inversion_not_sorted_away(self):
        d = fixture(); rows = d['seats'][2]['applied']; a,b = rows[39:41]
        rows[39:41] = [{**b,'ns':b['ns']},{**a,'ns':b['ns']+1}]
        r = v.Run(d).report(); self.assertIn('application_inversion',r['issues'])
        self.assertEqual(r['per_seat'][3]['observed_exact_prefix'],39)
        self.assertEqual(r['score_window']['distinct_correct_by_deadline'],15_840)

    def test_wrong_hash_and_snapshot_cannot_substitute(self):
        d = fixture(); s = d['seats'][0]; old = s['applied'].pop(1); s['snapshots'] = [{'frame':2,'ns':old['ns']}]
        s['applied'][47] = {**s['applied'][47],'hash':'0'*64}
        r = v.Run(d).report(); self.assertEqual(r['status'],v.FAIL)
        self.assertIn('application_hash_mismatch',r['issues']); self.assertEqual(r['events_observed']['snapshots_through_deadline'],1)
        self.assertEqual(r['per_seat'][1]['observed_exact_prefix'],1)
        self.assertEqual(r['score_window']['roster_size'],100)

    def test_schedule_window_closed_open_and_bracket(self):
        d = fixture(); a = d['authority']; left,right = READY+2_000_000_000,READY+10_000_000_000
        a[40].update(ns=left,before_tick_ns=left); a[200].update(ns=right,before_tick_ns=right)
        self.assertEqual(v.Run(d).status(),v.PASS)
        a[40]['before_tick_ns'] -= 1
        r = v.Run(d); self.assertEqual(r.schedule.status(),v.UNKNOWN); self.assertEqual(r.delivery_status(),v.PASS)
        a[40]['before_tick_ns'] += 1; a[200].update(ns=right-1,before_tick_ns=right-1)
        self.assertEqual(v.Run(d).status(),v.UNKNOWN)
        a[199].update(ns=right,before_tick_ns=right-1000)
        d['seats'][0]['applied'][1] = {**d['seats'][0]['applied'][1],'hash':'0'*64}
        r = v.Run(d); self.assertEqual(r.status(),v.FAIL); self.assertEqual(r.schedule.status(),v.UNKNOWN)

    def test_late_drain_emit_not_a_gameplay_failure(self):
        d = fixture(); d['authority'][-1].update(ns=CUT+123,before_tick_ns=CUT+100)
        self.assertEqual(v.Run(d).status(),v.PASS)

    def test_identity_and_partial_fallback_comparison(self):
        k,q = fixture(),fixture('quic'); k['seats'][0].update(transport='kcp',fallback=True,negotiated='RD05')
        q['seats'][1]['applied'].pop(); pair = v.compare(v.Run(k),v.Run(q))
        self.assertEqual(pair['comparison_checks'],v.PASS); self.assertEqual(pair['status'],v.FAIL)
        p = pair['matched_observed_correct_by_both_cutoffs_only']; self.assertFalse(p['both_rooms_native_confirmed'])
        self.assertEqual(p['n'],15_999); self.assertEqual(p['by_observed_path_kcp_then_quic']['fallback/no_fallback']['n'],160)
        self.assertEqual(pair['runs'][0]['score_by_observed_path']['fallback']['expected_frame_seat_pairs'],160)
        k['seats'][0].update(transport='kcp',fallback=False,negotiated='RD04')
        self.assertIn('kcp_did_not_negotiate_RD05',v.Run(k).notes)
        q['seats'][0]['negotiated'] = None
        self.assertNotIn(1,v.Run(q).native)

    def test_normal_hybrid_fallback_complete_strategy_pass_not_pure_native(self):
        k,q=fixture(),fixture('quic')
        for i,s in enumerate(k['seats'][:7]):
            s['fallback']=True; s['fallback_by_deadline']=(i < 2)
        q['seats'][3]['fallback']=True
        pair=v.compare(v.Run(k),v.Run(q)); self.assertEqual(pair['status'],v.PASS)
        self.assertEqual(pair['comparison_checks'],v.PASS)
        full=pair['matched_observed_correct_by_both_cutoffs_only']; self.assertEqual(full['n'],16000)
        self.assertTrue(full['full_roster_target_strategies_established']); self.assertFalse(full['both_rooms_native_confirmed'])
        self.assertEqual(full['all_observed_target_pairs']['kcp_arm_latency']['n'],16000)
        a=pair['runs'][0]; self.assertEqual(a['delivery_integrity'],v.PASS)
        self.assertEqual(a['score_window']['distinct_correct_by_deadline'],16000)
        self.assertEqual(a['score_by_observed_path']['fallback']['distinct_correct_by_deadline'],1120)
        self.assertEqual(a['confirmed_no_fallback_seats'],93)
        self.assertEqual(a['score_by_observed_path_at_deadline']['fallback']['roster_size'],2)
        self.assertEqual(a['score_by_observed_path_at_deadline']['no_fallback']['roster_size'],98)

    def test_tcp_without_initial_witness_cannot_impersonate_an_arm(self):
        k=fixture()
        for s in k['seats']: s.update(transport='tcp',fallback=True)
        a=v.Run(k); self.assertEqual(a.status(),v.UNKNOWN); self.assertFalse(a.established)
        pair=v.compare(a,v.Run(fixture('quic'))); self.assertEqual(pair['comparison_checks'],v.UNKNOWN)
        self.assertEqual(pair['matched_observed_correct_by_both_cutoffs_only']['n'],0)
        # Actual endpoint stats establishing compact Hybrid before the TCP takeover.
        for s in k['seats']:
            p={'mode':3,'quic':False,'compact_kcp':True}; s.update(client={'after_dial':p},server={'before_ack':p})
        self.assertEqual(v.Run(k).status(),v.PASS)

    def test_go_producer_layout_and_actual_quic_mode(self):
        q=fixture('quic'); q['scenario']['fixture']='LSR1:'+v.TRACE
        c=q['clock']; c['start_ns']=c.pop('ready_ns'); c['tail_target_ns']=c['end_ns']; q['network_raw']={'down':{'pre':{'before_ns':READY-10**9}}}
        q['roles']={k:{'boot_id':'synthetic','time_namespace':'measured1'} for k in ('server','client')}
        for s in q['seats']:
            s.pop('negotiated'); a=s.pop('app'); p={'mode':3,'quic':True}
            s['client']={'after_dial':p, **{d:{'app_'+k:w for k,w in vals.items()} for d,vals in a.items()}}
            s['server']={'before_ack':p}
        r=v.Run(q); self.assertEqual(r.status(),v.PASS); self.assertEqual(len(r.established),100); self.assertEqual(r.start,READY-10**9)
        q['roles']['client']['time_namespace']='different'; self.assertEqual(v.Run(q).status(),v.UNKNOWN)

    def test_quic_shutdown_tcp_is_not_gameplay_fallback(self):
        d=fixture('quic'); s,point=bound_lifecycle(d)
        # A sample labeled tail can still be too late; use its actual bounds.
        s['client']['tail_path']=point(d['clock']['client_teardown_start_ns'],True)
        r=v.Run(d).report(); self.assertEqual(r['status'],v.PASS)
        self.assertEqual(r['confirmed_no_fallback_seats'],100)
        self.assertEqual(r['score_window']['distinct_correct_by_deadline'],16000)
        # A verified unexpected server close before teardown may carry positive evidence.
        s['server'].update(closed_ns=CUT+7,closed_path=point(CUT+10,True)); s['closes'][0].update(ns=CUT+7,expected=False)
        s['fallback']=None; r=v.Run(d); self.assertIs(r.identified[1][2],True); self.assertIs(r.fallback_at_cut[1],False)

    def test_quic_no_barrier_all_cutoff_paths_unknown_even_with_boolean_fields(self):
        d=fixture('quic'); s,_=bound_lifecycle(d); c=d['clock']; del c['ready_ns'],c['deadline_ns']
        # A spurious per-seat cut flag cannot create the missing run boundary.
        s['fallback_by_deadline']=True; d['authority']=[]; d['authority_complete']=False
        for row in d['seats']: row.update(applied=[],complete=False)
        r=v.Run(d).report(); self.assertEqual(r['status'],v.UNKNOWN)
        self.assertEqual(r['score_by_observed_path']['no_fallback']['roster_size'],100)
        self.assertEqual(r['score_by_observed_path_at_deadline']['unverified_or_other']['roster_size'],100)
        self.assertEqual(r['score_window']['distinct_correct_by_deadline'],0)

    def test_kcp_first_positive_after_cutoff_does_not_backdate(self):
        d=fixture(); s,point=bound_lifecycle(d); s.update(fallback=True,fallback_by_deadline=None)
        for side in ('server','client'):
            s[side].update(pre_deadline_path=point(CUT-50_000_000),deadline_path=point(CUT+1,True),tail_path=point(CUT+600,True))
        r=v.Run(d); self.assertEqual(r.status(),v.PASS)
        self.assertTrue(r.identified[1][2]); self.assertIsNone(r.fallback_at_cut[1])
        s['client']['pre_deadline_path']=point(CUT,True)
        self.assertIs(v.Run(d).fallback_at_cut[1],True)
        # A bare whole-run False is not an observed cutoff reading, either.
        s=d['seats'][1]; del s['fallback_by_deadline']; self.assertIsNone(v.Run(d).fallback_at_cut[2])

    def test_admission_stage_witnesses_not_all_named_join(self):
        d=fixture('quic')
        for n in (1,2,3): bound_lifecycle(d,n)
        del d['seats'][1]['server']['join_ns']
        c=d['seats'][2]['client']; del c['after_dial'],c['auth_ack_ns']; d['seats'][2]['server']={'input_received':[]}
        a=v.Run(d).report()['admission_stages']; counts={k:v['witnessed'] for k,v in a.items()}
        self.assertEqual(counts,{'client_dial_started':3,'client_dial_returned_with_path':2,'client_auth_ack':2,
                                 'server_admission_id':2,'server_match_join':1,'both_ends_bound_same_generation':1})
        self.assertEqual(a['both_ends_bound_same_generation']['rows_with_stage_evidence'],3)
        d['seats'][0]['client']['generation']+=1
        self.assertEqual(v.Run(d).report()['admission_stages']['both_ends_bound_same_generation']['witnessed'],0)
        old=v.Run(fixture()).report()['admission_stages']; self.assertTrue(all(x['witnessed'] is None for x in old.values()))

    def test_one_arm_failure_other_pass_retains_samples(self):
        k,q = fixture(),fixture('quic'); q['seats'][0]['applied'].pop()
        pair = v.compare(v.Run(k),v.Run(q)); self.assertEqual([r['status'] for r in pair['runs']],[v.PASS,v.FAIL])
        self.assertEqual(pair['matched_observed_correct_by_both_cutoffs_only']['n'],15_999)
        self.assertEqual(pair['runs'][1]['score_window']['observed_first_correct_by_deadline_latency']['p95_ns'],100)

    def test_reference_two_arm_mismatch_and_build_mismatch(self):
        k,q = fixture(),fixture('quic'); q['build']['source_sha256']='c'*64
        pair = v.compare(v.Run(k),v.Run(q)); self.assertEqual(pair['status'],v.UNKNOWN)
        self.assertIsNone(pair['matched_observed_correct_by_both_cutoffs_only'])
        q['authority'][22]['hash']='0'*64
        pair = v.compare(v.Run(k),v.Run(q)); self.assertEqual(pair['status'],v.FAIL)
        self.assertIn('authority_trajectories_differ',pair['comparison_issues'])
        k['authority'][22]['hash']='0'*64
        self.assertIn('fixed_reference_mismatch',v.compare(v.Run(k),v.Run(q))['comparison_issues'])

    def test_capture_short_missing_data_and_no_claimed_later_cutoff(self):
        d = fixture(); d['clock']['end_ns'] = CUT-1; d['seats'][0]['applied'].pop()
        r = v.Run(d); self.assertEqual(r.status(),v.UNKNOWN)
        self.assertNotIn('committed_frames_not_applied_by_deadline',r.notes)
        d = fixture(); d['clock']['deadline_ns']=CUT+1_000_000
        s = d['seats'][0]; s['applied'][-1] = {**s['applied'][-1],'ns':CUT+1}
        r = v.Run(d); self.assertEqual(r.status(),v.FAIL); self.assertEqual(r.cut,CUT)
        d = fixture(); del d['traffic']['down']['ip_bytes']; del d['seats'][0]['app']['up']['bytes']
        r = v.Run(d).report(); self.assertEqual(r['status'],v.UNKNOWN); self.assertEqual(r['delivery_integrity'],v.PASS)
        self.assertIsNone(r['traffic']['down']['ip_bytes_per_rostered_seat_mean']); self.assertIsNone(r['per_seat'][1]['app']['up']['bytes'])

    def test_material_events_vs_orderly_shutdown(self):
        d = fixture(); s = d['seats'][0]; s['closes'] = [{'ns':CUT,'reason':'failed','expected':False}]
        self.assertEqual(v.Run(d).status(),v.FAIL)
        s['closes'][0]['ns']+=1; s['errors']=[{'ns':CUT+1,'reason':'shutdown'}]
        r = v.Run(d); self.assertEqual(r.status(),v.PASS); self.assertEqual(r.events['closes_later'],1)
        s['errors'][0]['ns']=CUT
        self.assertEqual(v.Run(d).status(),v.FAIL)

    def test_authority_missing_incomplete_vs_confirmed(self):
        d=fixture(); d['authority'].pop(6); d['authority_complete']=False
        r=v.Run(d); self.assertEqual(r.status(),v.UNKNOWN)
        d['authority_complete']=True; self.assertEqual(v.Run(d).status(),v.FAIL)

    def test_invalid_clock_does_not_invent_latency(self):
        d=fixture(); d['clock']['id']='CLOCK_REALTIME'; r=v.Run(d).report()
        self.assertEqual(r['status'],v.UNKNOWN); self.assertEqual(r['score_window']['expected_frame_seat_pairs'],16_000)
        self.assertIsNone(r['score_window']['observed_first_correct_by_deadline_latency']['p99_ns'])

    def test_known_wrong_content_survives_missing_timestamps(self):
        d=fixture(); s=d['seats'][1]; s['applied'][1]={**s['applied'][1], 'ns':None, 'hash':'0'*64}
        r=v.Run(d); self.assertEqual(r.status(),v.FAIL); self.assertIn('recorded_hash_mismatch_time_unknown',r.notes)
        self.assertEqual(r.report()['score_window']['observed_first_correct_by_deadline_latency']['n'],15_840)

    def test_qdisc_direction_and_dequeued_counter_boundary(self):
        d=fixture(); d['network']['up'].update(sent_packets=93,qdisc_bytes=9700)
        r=v.Run(d); self.assertEqual(r.status(),v.PASS); self.assertEqual(r.net['up']['qdisc_bytes'],9700)
        d['network']['up']['seen_packets']=93
        self.assertIn('qdisc_opportunities_not_sent_plus_dropped',v.Run(d).notes)

    def test_independent_reference_content(self):
        path=Path(v.__file__).with_name('reference.sha256-ops')
        self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(),'7f22d56b5f72e51358484eef6508a844278d15c2afaa47f97871773948684838')
        self.assertEqual(len(v.REF),320); self.assertEqual(sum(n for _,n in v.REF.values()),8473)

    def test_cli_tristate_no_uncaught_malformed_json_or_hidden_arm(self):
        with tempfile.TemporaryDirectory() as td:
            p=Path(td)/'run.json'; q=Path(td)/'bad.json'; q.write_text('{"key":1,"key":2}')
            call=lambda *args:subprocess.run([sys.executable,'-B',v.__file__,*args],capture_output=True,text=True)
            d=fixture(); p.write_text(json.dumps(d)); ok=call('--single',p); self.assertEqual(ok.returncode,0)
            bad=call(p,q); self.assertEqual(bad.returncode,2)
            both=json.loads(bad.stdout); self.assertEqual(both['runs'][0]['status'],v.PASS)
            self.assertIn('input_unreadable',both['runs'][1]['issues']); self.assertEqual(both['runs'][1]['score_window']['expected_frame_seat_pairs'],16_000)
            d['seats'][0]['applied'].pop(); p.write_text(json.dumps(d)); fail=call('--single',p); self.assertEqual(fail.returncode,1)


if __name__ == '__main__':
    unittest.main()
