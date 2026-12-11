#!/usr/bin/env python3
"""Offline attribution for completed two-world observed windows, including partial streams.

The reference is the saved authority CSV, NOT a replacement client anchor. Do not change
room-verification.json or call a failed load a pass based on this independent cross-check.
"""
import argparse
import collections
import csv
import hashlib
import json
import struct
from pathlib import Path
from push_semantics import push_proof


def audit(path):
    load=lambda p:json.loads(p.read_text())
    w=load(path/'window.json');strict=load(path/'room-verification.json');room_reports=[]
    for room_no in (1,2):
        d=path/f'room-{room_no}';p=load(d/'players-result.json');o=load(d/'owner-result.json');rows=p['seats'];wanted={r['frames'] for r in rows}
        count=0;h=hashlib.sha256();prefix={0:h.hexdigest()};ticks=0;prev=None;first_even=None;last_even=None;peak_events=collections.deque(maxlen=2);drops=[]
        with (d/'owner-ticks.csv').open() as stream:
            for r in csv.DictReader(stream):
                tick=int(r['tick']);source=int(r['source_ns']);drops_at=int(r['publication_queue_disconnects']);peak_events.append(int(r['events']))
                if not w['StartNS']<=source<w['EndNS'] or prev is not None and prev+1!=tick:raise ValueError('incomplete authority window')
                ticks+=1;prev=tick
                if tick%2==0:
                    if first_even is None:first_even=tick
                    last_even=tick;count+=1;h.update(struct.pack('>QQ',tick,source))
                    if count in wanted:prefix[count]=h.hexdigest()
                if drops_at:drops.append({'tick':tick,'sourceOffsetSeconds':(source-w['StartNS'])/1e9,'drops':drops_at,'worldEventsInLastTwoTicks':sum(peak_events)})
        if ticks!=o['tickCount'] or o['tickOverflow'] or o['tickSpool']['writtenRows']!=ticks or not o['completeWindow']:raise ValueError('unusable authority spool')
        io={s['Seat']:s for s in o['io']['pushFrameSourceInWindow']['Seats']};total=prefix_ok=full=0;early=[];errors=collections.Counter();mismatch=0;full_dig=h.hexdigest()
        for r in rows:
            n=r['frames'];seat=r['seat'];total+=n;ack=io[seat];body=r['frameBytesSourceWindow'];exact=n>0 and r['firstTick']==first_even and r['lastTick']-r['firstTick']==2*(n-1) and r['lastStreamOrdinal']-r['firstStreamOrdinal']==n-1 and prefix.get(n)==r['sourceSHA256'];prefix_ok+=exact
            bytes_ok=push_proof(o['io']['pushFrameSourceInWindow'],ack)==(n,body['body']) and body['rs']==body['routedPB']+16*n;mismatch+=not bytes_ok
            ok=exact and n==count and r['sourceSHA256']==full_dig and r['worldEpoch']==o['worldEpoch'] and r['lastTick']==last_even and r['baseline'] and r['postWindowFrame'] and r['stage']=='complete' and not r.get('error') and bytes_ok and r['inputs']>0 and r['ownFireShots']>0 and r['ownBoltShots']>0 and r['distanceM']>1
            full+=bool(ok)
            if not ok:
                early.append((r['lastSourceNS']-w['StartNS'])/1e9);e=r.get('error','');errors['closed:owner-unavailable' if 'owner-unavailable' in e else 'read:timeout' if 'i/o timeout' in e else 'incomplete:other']+=1
        oneway=o['io']['pushFrameSourceInWindow'].get('PushCompletion')=='local_nats_publish'
        room_reports.append({'room':room_no,'pushCompletion':o['io']['pushFrameSourceInWindow'].get('PushCompletion','matched_gate_ack'),'steps': ticks,'authorityEvenTicks':count,'receivedFrames':total,'allFramesSourceSHA256':full_dig,'requested':len(rows),'prefixDigestsAndTicksMatched':prefix_ok,('fullDecodedActiveWithPublishAndTail' if oneway else 'fullDecodedActiveWithAckAndTail'):full,'endedEarly':len(early),'earlySeatsLastSourceOffsetsSec':[min(early),max(early)] if early else [],'clientEndReasons':dict(errors),('seatsWithPublishCountOrByteMismatch' if oneway else 'seatsWithAckCountOrByteMismatch'):mismatch,'queueDropsByTick':drops,'wallClockBackstepsReported':sum(s.get('sourceWallRegressionsAll',0) for s in rows),'negativeWallLatencyFrames':sum(s.get('negativeWallDelaysInWindow',0) for s in rows)})
    return {'originalStrictPass':strict['pass'],'originalDesignatedAnchorCounts':[x['completeActiveSeats'] for x in strict['rooms']],'rooms':room_reports,'method':'Hash each authority even [tick,source Unix ns] in order; compare each actual seat to its prefix. Full additionally requires baseline, post-window tail, true epoch, actual inputs/movement/fire/bolt and matching window sender count/body bytes (local NATS publish for one-way streams, matched Gate ACK for the legacy transport). Does not promote any stopped seat, replace the original required anchor, or change the strict result.'}

if __name__=='__main__':
    ap=argparse.ArgumentParser(description=__doc__);ap.add_argument('trial',type=Path);print(json.dumps(audit(ap.parse_args().trial),indent=2))
