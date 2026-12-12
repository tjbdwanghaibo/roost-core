"""Validate a full Gate-vs-direct archive, then print comparable per-seat ranges."""
import json
import math
from pathlib import Path
import sys


def check(ok, why):
    if not ok: raise ValueError(why)


def summarize(doc):
    direct = {s['scene']:s['seats'] for s in doc['direct']['scenes']}
    gated = {s['scene']:s for s in doc['via_gate']}
    check(set(direct)==set(gated)=={'three_lane','ten_hero_fight'}, 'expected both workload shapes')
    lines=[]
    def span(values, digits=2):
        a,b=min(values),max(values)
        return f'{a:.{digits}f}' if round(a,digits)==round(b,digits) else f'{a:.{digits}f}–{b:.{digits}f}'
    for name in ('three_lane','ten_hero_fight'):
        before=sorted(direct[name],key=lambda r:r['seat']);run=gated[name];m=run['measurement'];after=sorted(m['seats'],key=lambda r:r['seat'])
        check(m['scene']==name and m['invalid_ticket_rejected'], 'incorrect scene or missing handshake rejection')
        check(len(set(run['pids'].values()))==5,'expected five separate processes')
        check([r['seat'] for r in before]==[r['seat'] for r in after]==list(range(1,11)), 'missing or duplicate seat')
        gate, game = run['gate'], run['game']
        check(gate['auth_accepted']==game['auth_accepted']==20 and gate['auth_rejected']==1 and game['auth_rejected']==0,'real handshake counts')
        check(run['account']['validate_accepted']==40 and run['account']['validate_rejected']==1, 'Account RPC must independently verify both ends')
        check(game['channel_counters']['gate.channel.result_total:forward:completed']==5040,'Game did not complete each forwarded call')
        check(gate['forward_rpc_calls']==5040 and gate['forward_rpc_errors']==0, 'real Gate→Game forwards must account for every client input and join')
        check(game['outbound_publish_calls']>=5000 and game['outbound_publish_errors']==0, 'Game→Gate outbound coverage')
        room=game['room']
        for k, want in {'joins':20,'reconnects':10,'accepted':5020,'applied':5010,'dedup':10,'input_queue_overruns':0,'abandoned_on_disconnect':0}.items():
            check(room[k]==want,f'{name}: authority {k}={room[k]}, expected {want}')
        for d,g in zip(before,after):
            check(d['input_to_client_applied']['samples']==g['input_to_client_applied']['samples']==500,'missing application samples')
            check((g['hit_samples'],g['move_samples'])==(d['hit_samples'],d['move_samples'])==((125,375) if name=='three_lane' else (500,0)), 'different action mix')
            check(d['replayed_cast_no_second_effect'] and g['replayed_cast_no_second_effect'] and g['initial_epoch']==1 and g['reconnect_epoch']==2, 'bad rebind or replay')
            for phase in ('initial_full','live_delta','reconnect_full','reconnect_following_delta'):
                a=g[phase]; b=d[phase];check(a['frames']>0 and b['frames']>0,phase+' missing')
                check(a['rs_bytes']==a['rf_bytes']+16*a['frames'] and a['max_rs_frame_bytes']==a['max_rf_frame_bytes']+16, phase+' byte accounting')
                if phase.endswith('_full'):
                    check(a['frames']==b['frames']==1 and a['rf_bytes']==b['bytes']-4, 'direct/Gate baseline content length differs')
            check(math.isclose(g['live_rs_bytes_per_s'],g['live_delta']['rs_bytes']/g['live_window_s']), 'wrong RS rate')
            for path in ('initial_session_path','reconnect_session_path'):
                p=g[path];check(p['negotiated_mode']=='hybrid' and p['compact_kcp'] and p['udp_observations']>0,'not measured on Hybrid with observed UDP')
        for label,rows,ratekey,sizekey,fkey in [('direct',before,'live_bytes_per_s','max_single_write_bytes','bytes'),('gate',after,'live_rs_bytes_per_s','max_rs_frame_bytes','rs_bytes')]:
            q=[r['input_to_client_applied'] for r in rows]
            lines.append((name,label,span([r[ratekey] for r in rows],0),span([r['live_delta'][sizekey] for r in rows],0),span([p['p95_ms'] for p in q]),span([p['p99_ms'] for p in q]),span([r['reconnect_full'][fkey] for r in rows],0)))
        for key in ('p95_ms','p99_ms'):
            changes=[g['input_to_client_applied'][key]-d['input_to_client_applied'][key] for g,d in zip(after,before)]
            print(name,'paired gate minus direct',key,span(changes,3))
        for phase in ('initial_session_path','reconnect_session_path'):
            print(name,phase,'switches',sum(r[phase]['switches'] for r in after),'TCP observations',sum(r[phase]['tcp_observations'] for r in after))
        print(name,'fresh dial → full applied ms/seat (n=1 each)',span([r['reconnect_dial_to_full_applied_ms'] for r in after]))
    print('scenario | path | B/s/seat | max app frame B | P95 ms | P99 ms | rejoin full B')
    for row in lines:print(' | '.join(row))

if __name__=='__main__':summarize(json.loads(Path(sys.argv[1]).read_text()))
