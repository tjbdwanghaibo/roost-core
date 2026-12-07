#!/usr/bin/env python3
"""Offline lockstep100/v1 verdict: one release KCP run or an archived transport pair."""
import argparse
import hashlib
import json
import math
import re
import sys
from collections import Counter, defaultdict
from pathlib import Path


PASS, FAIL, UNKNOWN = 'PASS', 'FAIL', 'INSUFFICIENT'
SEATS = range(1, 101)
TRACE = 'e3403f29c50bc4ffa69376039d84d5a4767d2e952958ec9169a6a431c8edba0a'
FIRST, LAST, FRAMES, TICK = 41, 200, 320, 50_000_000
REF = {f: (h, int(ops)) for f,(h,ops) in enumerate(
    (s.split() for s in Path(__file__).with_name('reference.sha256-ops').read_text().splitlines()), 1)}
HEX = re.compile('[0-9a-f]{64}\\Z')


def integer(x):
    return type(x) is int and x >= 0


def string(x):
    return isinstance(x, str) and bool(x.strip())


def digest(x):
    return isinstance(x, str) and HEX.fullmatch(x) is not None


def obj(x):
    return x if isinstance(x, dict) else {}


def distribution(values):
    """Nearest rank, observed sample only; empty/unknown is never zero latency."""
    a = sorted(values)
    return {'n': len(a), **{f'p{p}_ns': a[(len(a)*p-1)//100] if a else None
                            for p in (50, 95, 99, 100)}}


class Notes:
    def __init__(self):
        self.notes = {}

    def add(self, level, code, example):
        group = self.notes.setdefault(code, {'status': level, 'count': 0, 'examples': []})
        group['count'] += 1
        if len(group['examples']) < 4:
            group['examples'].append(example)

    def unknown(self, code, example):
        self.add(UNKNOWN, code, example)

    def fail(self, code, example):
        self.add(FAIL, code, example)

    def status(self):
        if any(g['status'] == FAIL for g in self.notes.values()):
            return FAIL
        return UNKNOWN if self.notes else PASS

    def field(self, data, key, valid, loc=''):
        value = obj(data).get(key)
        if not valid(value):
            self.unknown('missing_or_invalid_field', loc + key)
            return None
        return value

    def rows(self, data, key, loc=''):
        return self.field(data, key, lambda x: isinstance(x, list), loc)


class Run(Notes):
    def __init__(self, data):
        super().__init__()
        self.data = obj(data)
        self.run_id = self.field(data, 'run_id', string)
        self.target = self.field(data, 'target', lambda x: x in ('kcp', 'quic'))
        if self.data.get('schema') != 'lockstep100/v1':
            self.unknown('unsupported_or_missing_schema', self.data.get('schema'))
        self.build = {k: self.field(self.data.get('build'), k, digest, 'build.')
                      for k in ('source_sha256', 'server_sha256', 'client_sha256')}
        self.binaries_ok = bool(self.build['server_sha256'] and self.build['server_sha256'] == self.build['client_sha256'])
        if not self.binaries_ok:
            self.unknown('same_fixture_binary_not_established', 'server_sha256/client_sha256')
        self.scenario = obj(self.data.get('scenario'))
        self.f = self.field(self.scenario, 'frames', lambda x: integer(x) and 0 < x < 2**32, 'scenario.')
        self.scenario_ok = all([self.f, self.field(self.scenario, 'tick_ns', lambda x: integer(x) and x > 0, 'scenario.'),
                                self.field(self.scenario, 'fixture', string, 'scenario.'),
                                self.field(self.scenario, 'deadline_rule', string, 'scenario.')])
        digest_id = self.scenario.get('trace_sha256', self.scenario.get('fixture'))
        go_fixture = self.scenario.get('fixture') == 'LSR1:'+TRACE
        if (digest_id not in (TRACE, 'LSR1:'+TRACE) or self.f != FRAMES or self.scenario.get('tick_ns') != TICK
                or self.scenario.get('score_first', FIRST) != FIRST or self.scenario.get('score_last', LAST) != LAST):
            self.unknown('wrong_or_unproven_formal_workload', digest_id)
            self.scenario_ok = False
        match = obj(self.data.get('match'))
        self.mid = self.field(match, 'id', string, 'match.')
        self.match_ok = True
        for key, value in [('count', 1), ('seat_count', 100), ('implementation', 'framework/sync/lockstep.Match')]:
            v = self.field(match, key, integer if isinstance(value, int) else string, 'match.')
            if v != value:
                self.match_ok = False
                if v is not None:
                    self.fail('wrong_match_or_roster', [key, v])
        c = obj(self.data.get('clock'))
        self.start, self.cut, self.end = [self.field(c, k, integer, 'clock.') for k in ('start_ns', 'deadline_ns', 'end_ns')]
        self.ready_source = 'clock.ready_ns'
        barrier = c.get('ready_ns')
        if go_fixture and 'ready_ns' not in c and 'tail_target_ns' in c:
            barrier, self.ready_source = self.start, 'Go runClock.Start (clock.start_ns = ready barrier)'
            raw_pre = obj(obj(obj(self.data.get('network_raw')).get('down')).get('pre')).get('before_ns')
            if integer(raw_pre) and self.start is not None and raw_pre <= self.start:
                self.start = raw_pre
        roles = obj(self.data.get('roles'))
        srv,cli = (obj(roles.get(k)) for k in ('server','client'))
        same_origin = not roles or (string(srv.get('time_namespace')) and srv['time_namespace'] == cli.get('time_namespace')
                                    and srv.get('boot_id') == cli.get('boot_id') == c.get('boot_id'))
        self.capture_clock_ok = bool(same_origin and c.get('id') == 'CLOCK_MONOTONIC' and c.get('os') == 'linux' and string(c.get('boot_id'))
                                     and None not in (self.start, self.end) and self.start <= self.end)
        self.time_ok = self.capture_clock_ok and self.cut is not None and self.start <= self.cut
        if not self.time_ok:
            self.unknown('no_common_linux_monotonic_capture', c)
        self.full_window = self.time_ok and self.end >= self.cut
        if self.time_ok and not self.full_window:
            self.unknown('capture_stopped_before_deadline', self.cut-self.end)
        self.ready = self.field({'ready_ns':barrier}, 'ready_ns', integer, 'clock.')
        self.deadline_ok = bool(self.time_ok and self.ready is not None and self.start <= self.ready <= self.end
                                and self.cut == self.ready + 16_000_000_000)
        if not self.deadline_ok:
            self.unknown('formal_cutoff_not_established', [self.ready, self.cut])
        # Never score at a claimed later cutoff. Preserve observations even if
        # the envelope is bad; only the independent ready barrier defines D.
        if self.time_ok and self.ready is not None:
            self.cut = self.ready + 16_000_000_000
            self.full_window = self.end >= self.cut
        self.lower, self.points, self.schedule, self.bad_auth = {}, Counter(), Notes(), set()
        self.net, self.traffic = self.measure_network()
        self.auth = {}  # unique actual authority record per frame; never repair order or invent commits
        self.auth_declared = self.authority()
        self.full_trace = bool(self.auth_declared and self.f and len(self.auth) == self.f
                               and list(self.auth) == sorted(self.auth) and all(digest(h) for h, _ in self.auth.values()))
        self.check_schedule()
        self.events = Counter()
        self.event_list(self.data, 'errors', 'run')
        self.good = {}  # (seat,frame) -> ns of first hash-correct valid-time application
        self.all_deltas = []  # observed attempts including wrong hashes and duplicates
        self.established, self.native = set(), set()
        self.complete_seats = set()
        self.seat_stats = {}
        self.identified, self.fallback_at_cut = {}, {}
        self.admission = defaultdict(list)
        self.raw_totals = Counter()
        self.app = {}
        self.seats()
        for d in ('up','down'):
            for key in ('bytes','messages'):
                vals = [v[d][key] for v in self.app.values()]
                total = self.traffic[d]['app_'+key]
                if len(vals) == 100 and all(v is not None for v in vals) and total is not None and sum(vals) != total:
                    self.unknown('app_total_disagrees_with_seat_counters', [d, key, sum(vals), total])

    def measure_network(self):
        network, traffic = obj(self.data.get('network')), obj(self.data.get('traffic'))
        self.profile = obj(network.get('profile'))
        self.profile_ok = True
        net_out, traffic_out = {}, {'boundary': self.field(traffic, 'boundary', string, 'traffic.'),
                                    **{k:traffic[k] for k in ('app_boundary','measured_client_count') if k in traffic}}
        for direction in ('up', 'down'):
            loss = self.field(self.profile, direction+'_loss_pct', lambda v: type(v) in (float, int) and 0 <= v <= 100, 'network.profile.')
            if loss != 5:
                self.profile_ok = False
                if loss is not None:
                    self.fail('not_configured_for_5_percent', [direction, loss])
            nc = obj(network.get(direction))
            seen, drop = [self.field(nc, k, integer, f'network.{direction}.') for k in ('seen_packets', 'dropped_packets')]
            rate = None
            if seen is not None and drop is not None:
                if seen == 0 or drop > seen:
                    self.unknown('unusable_loss_counters', [direction, seen, drop])
                else:
                    rate = 100*(drop/seen)
                    if drop == 0:
                        self.unknown('no_actual_drops_observed', direction)
            if rate is None or rate <= 0:
                self.profile_ok = False
            sent = nc.get('sent_packets')
            if sent is not None and (not integer(sent) or seen is None or drop is None or seen != sent+drop):
                self.unknown('qdisc_opportunities_not_sent_plus_dropped', direction)
                self.profile_ok = False
            net_out[direction] = {'seen_packets': seen, 'dropped_packets': drop, 'observed_loss_pct': rate,
                                  **{k:nc[k] for k in ('sent_packets','qdisc_bytes','before_ns','after_ns') if k in nc}}
            tc = obj(traffic.get(direction))
            totals = {k: self.field(tc, k, integer, f'traffic.{direction}.') for k in ('ip_bytes', 'ip_packets', 'app_bytes', 'app_messages')}
            for k in ('ip_bytes', 'app_bytes'):
                totals[k+'_per_rostered_seat_mean'] = totals[k]/100 if totals[k] is not None else None
            if 'ip_packet_counter' in tc:
                totals['ip_packet_counter'] = tc['ip_packet_counter']
            traffic_out[direction] = totals
        return net_out, traffic_out

    def stamp(self, row, loc):
        t = self.field(row, 'ns', integer, loc+'.')
        if t is None or not self.time_ok:
            return None
        if not self.start <= t <= self.end:
            self.unknown('timestamp_outside_capture', [loc, t])
            return None
        return t

    def sample(self, row, loc):
        f = self.field(row, 'frame', lambda x: integer(x) and x > 0, loc+'.')
        h = self.field(row, 'hash', digest, loc+'.')
        return f, h, self.stamp(row, loc)

    def authority(self):
        rows = self.rows(self.data, 'authority')
        declared = self.data.get('authority_complete') is True
        if not declared:
            self.unknown('authority_not_certified_complete', 'authority_complete')
        intact, last_f, last_t, ambiguous = rows is not None, 0, -1, set()
        for i, row in enumerate(rows or []):
            f, h, t = self.sample(row, f'authority[{i}]')
            intact &= f is not None and h is not None and t is not None
            if f is None:
                continue
            if f <= last_f or (self.f and f > self.f):
                self.fail('authority_frame_order_or_range', [i, f, last_f])
                intact = False
            if f in REF and h and REF[f][0] != h:
                self.bad_auth.add(f)
                self.fail('authority_not_fixed_frame_content', [f, h, REF[f][0]])
            if f in REF and 'ops' in obj(row) and (not integer(row['ops']) or row['ops'] != REF[f][1]):
                self.unknown('authority_ops_label_disagrees_with_reference', f)
            lower = obj(row).get('before_tick_ns', t)
            if t is not None and (not integer(lower) or not self.start <= lower <= t):
                self.unknown('invalid_authority_time_bracket', [f, lower, t])
                lower = None
            self.lower[f] = lower
            point = obj(row).get('observed_at')
            self.points[point if string(point) else 'timestamp_only'] += 1
            if t is not None:
                if t < last_t:
                    self.unknown('authority_clock_reversed', [f, t, last_t])
                    intact = False
                last_t = t
            if f in self.auth:
                ambiguous.add(f)
            self.auth[f] = (h, t)
            last_f = f
        for f in ambiguous:
            del self.auth[f]
        if self.f and declared and intact and self.full_window and len(self.auth) != self.f:
            self.fail('authority_frames_missing', [len(self.auth), self.f])
        return declared and intact

    def check_schedule(self):
        if not self.full_trace or not self.deadline_ok:
            self.schedule.unknown('unverified_trace_or_ready', [self.full_trace, self.deadline_ok])
        if self.ready is not None:
            left, right = self.ready + 2_000_000_000, self.ready + 10_000_000_000
            for f,(_,hi) in self.auth.items():
                lo = self.lower.get(f)
                if lo is None or hi is None:
                    self.schedule.unknown('no_commit_time_bracket', f)
                elif not ((left <= lo <= hi < right) if FIRST <= f <= LAST else (hi < left or lo >= right)):
                    self.schedule.unknown('commit_window_not_verified', [f, lo, hi, left, right])
        if self.schedule.notes:
            self.unknown('formal_commit_window_not_verified', 'see schedule_issues')

    def event_list(self, owner, key, loc):
        rows = self.rows(owner, key, loc+'.')
        for i, event in enumerate(rows or []):
            p = f'{loc}.{key}[{i}]'
            t = self.stamp(event, p)
            when = 'unknown_time' if t is None else ('through_deadline' if t <= self.cut else 'later')
            self.events[key+'_'+when] += 1
            if key == 'snapshots':
                self.field(event, 'frame', integer, p+'.')
            else:
                reason = self.field(event, 'reason', string, p+'.')
                expected = self.field(event, 'expected', lambda x: type(x) is bool, p+'.') if key == 'closes' else False
                if when == 'through_deadline' and expected is False:
                    self.fail('material_'+key, [p, t, reason])
        return len(rows) if rows is not None else None

    def admission_stage(self, s, n, client, server):
        # Positive runtime witnesses, not a reconstruction from the roster or
        # requested target. Older envelopes need not contain these fields.
        def read(source, key):
            x = source.get(key)
            return None if not integer(x) else x > 0
        dial, auth = read(client,'dial_ns'), read(client,'auth_ack_ns')
        returned = read(obj(client.get('after_dial')), 'ns')
        admission, join = read(server,'admission'), read(server,'join_ns')
        cg, sg = client.get('generation'), server.get('generation')
        bound = None
        if 'seat' in client and any(k in server for k in ('input_received','input_accepted','generation','join_ns','admission')):
            bound = bool(client.get('seat') == n and auth and join and admission and self.mid and s.get('match_id') == self.mid
                         and integer(cg) and cg > 0 and integer(sg) and cg == sg)
        for key, value in [('client_dial_started',dial), ('client_dial_returned_with_path',returned),
                           ('client_auth_ack',auth), ('server_admission_id',admission), ('server_match_join',join),
                           ('both_ends_bound_same_generation',bound)]:
            self.admission[key].append(value)
        return bound

    def fallback_witness(self, s, n, client, server, bound):
        whole = self.field(s, 'fallback', lambda x: type(x) is bool, f'seat:{n}.')
        has_cut = self.deadline_ok and self.ready > 0 and self.full_window
        cut = s.get('fallback_by_deadline') if has_cut and type(s.get('fallback_by_deadline')) is bool else None
        if bound is False:
            return None, None
        if bound is True and self.capture_clock_ok:
            clock = self.data['clock']
            stops = [clock.get('client_teardown_start_ns'),clock.get('server_stop_start_ns'),client.get('intentional_close_ns')]
            closes = s.get('closes') if isinstance(s.get('closes'),list) else []
            stops.extend(obj(e).get('ns') for e in closes if obj(e).get('expected') is True)
            stops = [t for t in stops if integer(t) and t > 0]
            teardown = min(stops) if stops else None
            points = [(side,key,obj(side.get(key))) for side,initial in ((client,'after_dial'),(server,'before_ack'))
                      for key in (initial,'pre_deadline_path','deadline_path','tail_path')]
            closed = server.get('closed_ns')
            if integer(closed) and any(obj(e).get('side') == 'server' and obj(e).get('expected') is False
                                       and obj(e).get('ns') == closed for e in closes):
                p = obj(server.get('closed_path'))
                if integer(p.get('before_ns')) and closed <= p['before_ns']:
                    points.append((server,'unexpected_close',p))
            clean_cut_sides = set()
            for side,key,p in points:
                lo, hi = p.get('before_ns'), p.get('ns')
                if not (integer(lo) and integer(hi) and self.start <= lo <= hi <= self.end):
                    continue
                if teardown is not None and hi >= teardown:
                    continue  # deliberate shutdown (or overlap) is not business-path evidence
                if teardown is None:
                    limit = (client.get('auth_ack_ns') if key == 'after_dial' else server.get('join_ns') if key == 'before_ack'
                             else self.cut if has_cut and key in ('pre_deadline_path','deadline_path') else None)
                    if not integer(limit) or hi > limit:
                        continue
                if p.get('active') == 1 or (integer(p.get('switches')) and p['switches'] > 0):
                    if whole is False:
                        self.unknown('conflicting_live_and_whole_run_fallback', n)
                    whole = True
                    if has_cut and hi <= self.cut:
                        if cut is False:
                            self.unknown('conflicting_live_and_cutoff_fallback', n)
                        cut = True
                elif has_cut and key == 'deadline_path' and lo >= self.cut and p.get('active') == 2 and type(p.get('switches')) is int and p['switches'] == 0:
                    clean_cut_sides.add('client' if side is client else 'server')
            if cut is None and len(clean_cut_sides) == 2:
                cut = False
        if cut is True:
            if whole is False:
                self.unknown('conflicting_cutoff_and_whole_run_fallback', n)
            whole = True
        return whole, cut

    def seats(self):
        groups = defaultdict(list)
        for i, s in enumerate(self.rows(self.data, 'seats') or []):
            n = self.field(s, 'seat', lambda x: integer(x) and 1 <= x <= 100, f'seats[{i}].')
            if n is not None:
                groups[n].append(s)
        for n in SEATS:
            if len(groups[n]) != 1:
                self.unknown('missing_or_ambiguous_seat_stream', [n, len(groups[n])])
                continue
            s, loc = groups[n][0], f'seat:{n}'
            member = self.field(s, 'match_id', string, loc+'.')
            if member and self.mid and member != self.mid:
                self.fail('seat_not_in_single_match', [n, member, self.mid])
            tr = self.field(s, 'transport', lambda x: x in ('kcp', 'quic', 'tcp'), loc+'.')
            client,server = obj(s.get('client')),obj(s.get('server'))
            bound = self.admission_stage(s, n, client, server)
            handshake = [obj(client.get('after_dial')),obj(server.get('before_ack'))]
            witnessed = None
            if all(p.get('mode') == 3 and p.get('quic') is True for p in handshake):
                witnessed = 'quic'
            elif all(p.get('mode') == 3 and p.get('quic') is False and p.get('compact_kcp') is True for p in handshake):
                witnessed = 'kcp'
            initial = witnessed if tr == 'tcp' and witnessed else tr
            protocol_value = s.get('negotiated')
            if not protocol_value and witnessed:
                protocol_value = 'QUIC-Hybrid' if witnessed == 'quic' else 'RD05'
            protocol = self.field({'negotiated':protocol_value}, 'negotiated', lambda x: string(x) and x.strip().lower() not in ('unknown','none','unset','n/a','requested'), loc+'.')
            fallback, self.fallback_at_cut[n] = self.fallback_witness(s, n, client, server, bound)
            self.identified[n] = [tr, protocol, fallback]
            negotiated = bool(protocol)
            if witnessed and tr in ('kcp','quic') and witnessed != tr:
                self.unknown('conflicting_initial_transport_evidence', [n,tr,witnessed])
                negotiated = False
            if initial == 'tcp' and fallback is not False:
                self.unknown('tcp_only_initial_target_unproven', n)
            elif initial and self.target and initial != self.target:
                self.fail('negotiated_other_than_requested_arm', [n, initial, self.target])
            if initial == 'kcp' and protocol and protocol != 'RD05':
                self.fail('kcp_did_not_negotiate_RD05', [n, protocol])
                negotiated = False
            if initial == 'quic' and protocol and protocol.lower() in ('rd05', 'rd04', 'tcp', 'kcp'):
                self.unknown('no_quic_negotiation_identity', [n, protocol])
                negotiated = False
            if self.mid and member == self.mid and self.target and initial == self.target and negotiated:
                if bound is False:
                    self.unknown('claimed_initial_target_without_matching_binding', n)
                else:
                    self.established.add(n)
                if n in self.established and fallback is False:
                    self.native.add(n)
            extra = {key: self.event_list(s, key, loc) for key in ('snapshots', 'closes', 'errors')}
            counts, key_prefix = (obj(s['app']), '') if 'app' in s else (client, 'app_')
            self.app[n] = {d: {k: self.field(counts.get(d), key_prefix+k, integer, f'{loc}.app.{d}.')
                               for k in ('bytes','messages')} for d in ('up','down')}
            self.seat_stats[n] = {**self.applications(s, n, loc), **extra, 'app': self.app[n]}

    def applications(self, s, n, loc):
        rows = self.rows(s, 'applied', loc+'.')
        cert = s.get('complete') is True
        if not cert:
            self.unknown('seat_not_certified_complete', n)
        intact = rows is not None
        seen, firsts, all_seen = set(), set(), set()
        tail_prefix, tail_extending = 0, True
        c = Counter()
        prefix, extending, last_f, last_t, last_progress = 0, True, 0, -1, None
        max_gap = None
        for i, row in enumerate(rows or []):
            f, h, t = self.sample(row, f'{loc}.applied[{i}]')
            intact &= f is not None and h is not None and t is not None
            if t is not None:
                if t < last_t:
                    self.unknown('seat_clock_reversed', [n, i, t, last_t])
                    intact = False
                last_t = t
            if t is None or f is None:
                # A broken clock prevents a cutoff claim; it does not undo
                # positive content evidence available in both raw streams.
                if h and self.auth.get(f, (None,None))[0] not in (None,h):
                    self.fail('recorded_hash_mismatch_time_unknown', [n,i,f])
                extending = tail_extending = False
                continue
            ontime = t <= self.cut
            c['through_deadline' if ontime else 'later'] += 1
            if ontime:
                if f in seen:
                    prefix, extending = min(prefix, f-1), False
                    c['duplicate'] += 1
                    self.fail('duplicate_application', [n, i, f])
                if f < last_f:
                    c['inversion'] += 1
                    self.fail('application_inversion', [n, i, last_f, f])
                if self.f and f > self.f:
                    self.fail('application_outside_trace', [n, i, f])
                seen.add(f)
                last_f = f
            ah, emitted = self.auth.get(f, (None, None))
            if ontime and ah and h and ah != h:
                c['wrong_hash'] += 1
                self.fail('application_hash_mismatch', [n, i, f])
            delay = None if emitted is None else t - emitted
            if delay is not None and delay < 0:
                if self.lower.get(f) is not None and self.lower[f] <= t:
                    delay = 0  # within the commit bracket: zero is a lower bound, not a known exact delay
                else:
                    self.unknown('applied_before_commit', [n, f, t, emitted])
                    delay = None
            if delay is not None:
                self.all_deltas.append(delay)
            valid = bool(ah and h == ah and delay is not None and 1 <= f <= FRAMES)
            if f in all_seen:
                tail_prefix, tail_extending = min(tail_prefix, f-1), False
                if not ontime:
                    c['duplicate_later'] += 1
            all_seen.add(f)
            if tail_extending and valid and f == tail_prefix+1 and f not in self.bad_auth:
                tail_prefix += 1
            else:
                tail_extending = False
            if not ontime and ah and h and ah != h:
                c['wrong_hash_later'] += 1
            if ontime:
                if extending and valid and f == prefix+1 and f not in self.bad_auth:
                    prefix += 1
                else:
                    extending = False
            if valid and f not in firsts:
                self.good[n, f] = t
                firsts.add(f)
                if ontime:
                    if last_progress is not None and t >= last_progress:
                        max_gap = max(max_gap or 0, t-last_progress)
                    last_progress = t
        if cert and intact and self.full_window:
            self.complete_seats.add(n)
            # Only committed, identifiable frames are known obligations. A missing
            # authority record cannot become proof against a seat.
            missing = sum(f not in seen for f,(h,t) in self.auth.items() if h and t is not None and t <= self.cut and 1 <= f <= LAST)
            if missing:
                self.fail('committed_frames_not_applied_by_deadline', [n, missing])
        self.raw_totals.update(c)
        return {'raw_rows': len(rows) if rows is not None else None,
                'recorded_through_deadline': c['through_deadline'], 'recorded_later': c['later'],
                'observed_exact_prefix': prefix, 'observed_exact_prefix_through_tail': tail_prefix,
                'reached_f200_ns': self.good.get((n,LAST)) if tail_prefix >= LAST or prefix >= LAST else None,
                'duplicate_attempts_through_deadline': c['duplicate'],
                'inversions_through_deadline': c['inversion'], 'wrong_hash_through_deadline': c['wrong_hash'],
                'max_between_distinct_correct_applications_ns': max_gap,
                'last_distinct_correct_application_ns': last_progress}

    def window(self, first, last, cut, *, strict=False, roster=SEATS):
        nframes = last-first+1
        denom = nframes*len(roster) if nframes is not None else None
        counts, through, late, one_sec, last_apply = Counter(), [], [], 0, None
        pending_tail = []
        scored_last = {}
        bounds_hi, certain_1s, good_ops = [], 0, 0
        gaps = []
        for (n,f),t in self.good.items():
            if n not in roster or nframes is None or not first <= f <= last:
                continue
            dt = max(0,t-self.auth[f][1])
            if cut is not None and t <= cut:
                if strict and f > self.seat_stats[n]['observed_exact_prefix']:
                    continue
                if f in REF and f not in self.bad_auth:
                    good_ops += REF[f][1]
                if self.lower.get(f) is not None:
                    high = t-self.lower[f]
                    bounds_hi.append(high)
                    certain_1s += high <= 10**9
                counts[f] += 1
                through.append(dt)
                one_sec += dt <= 10**9
                last_apply = t if last_apply is None else max(t, last_apply)
                num, latest = scored_last.get(n, (0, 0))
                if num and t >= latest:
                    gaps.append((t-latest, n))
                scored_last[n] = (num+1, max(latest, t))
            else:
                late.append(dt)
        emitted = [t for f,(_,t) in self.auth.items() if nframes and first <= f <= last and t is not None]
        whole = bool(denom and len(through) == denom)
        if emitted and cut is not None and self.time_ok:
            obs_end = min(self.end, cut)
            for seat in self.seat_stats.keys() & set(roster):
                num, progress = scored_last.get(seat, (0, min(emitted)))
                if num < nframes and progress <= obs_end:
                    pending_tail.append((obs_end-progress, seat))
        tail = max(pending_tail, default=None)
        gap = max(gaps, default=None)
        return {'frame_range': [first, last], 'inclusive_deadline_ns': cut, 'expected_frame_seat_pairs': denom,
                'distinct_correct_by_deadline': len(through), 'not_witnessed_correct_by_deadline': denom-len(through) if denom else None,
                'first_correct_later': len(late), 'correct_within_1s_and_by_deadline': one_sec,
                'within_1s_fraction_of_all': one_sec/denom if denom else None,
                'within_1s_certain_using_commit_bracket': certain_1s,
                'within_1s_fraction_of_all_certain': certain_1s/denom if denom else None,
                'frames_witnessed_by_entire_roster': sum(v == len(roster) for v in counts.values()),
                'roster_size': len(roster), 'witnessed_operations': good_ops,
                'expected_operations': len(roster)*sum(ops for f,(_,ops) in REF.items() if last and first <= f <= last),
                'all_pairs_witnessed_ns': last_apply if whole else None,
                'last_commit_to_all_pairs_witnessed_ns': last_apply-max(emitted) if whole and emitted else None,
                'observed_first_correct_by_deadline_latency': distribution(through),
                'observed_by_deadline_latency_upper_bound': distribution(bounds_hi),
                'observed_first_correct_later_latency': distribution(late),
                'max_between_observed_progress': None if gap is None else {'ns': gap[0], 'seat': gap[1]},
                'longest_open_tail_to_observation_end': None if tail is None else {'ns': tail[0], 'seat': tail[1]}}

    def delivery_status(self):
        # This is the independent gameplay-integrity axis, not a statement
        # that the binary/path or network conditions were comparable.
        if any(k in self.notes for k in ('wrong_match_or_roster','seat_not_in_single_match','authority_frame_order_or_range',
                'authority_frames_missing','authority_not_fixed_frame_content','duplicate_application','application_inversion',
                'application_outside_trace','application_hash_mismatch','committed_frames_not_applied_by_deadline',
                'material_errors','material_closes','recorded_hash_mismatch_time_unknown')):
            return FAIL
        if (self.full_trace and self.deadline_ok and self.full_window and len(self.complete_seats) == 100
                and all(self.seat_stats[n]['observed_exact_prefix'] >= LAST for n in SEATS)):
            return PASS
        return UNKNOWN

    def paths(self):
        return {n: ('no_fallback' if n in self.native else 'fallback' if n in self.established and v[2] is True else 'unverified_or_other')
                for n,v in self.identified.items()}

    def report(self):
        td = hashlib.sha256()
        for f,(h,_) in self.auth.items():
            if digest(h):
                td.update(bytes.fromhex(h))
        gaps = [(s['max_between_distinct_correct_applications_ns'], n) for n,s in self.seat_stats.items()
                if s['max_between_distinct_correct_applications_ns'] is not None]
        largest = max(gaps, default=None)
        paths = self.paths()
        cut_paths = {n:('fallback' if self.fallback_at_cut.get(n) is True else 'no_fallback' if self.fallback_at_cut.get(n) is False
                        else 'unverified_or_other') if n in self.established else 'unverified_or_other' for n in SEATS}
        caught = {n:s['reached_f200_ns'] for n,s in self.seat_stats.items() if s['observed_exact_prefix_through_tail'] >= LAST}
        return {'run_id': self.run_id, 'target': self.target, 'status': self.status(), 'issues': self.notes,
                'delivery_integrity': self.delivery_status(), 'schedule_status': self.schedule.status(), 'schedule_issues': self.schedule.notes,
                'commit_observation_methods': dict(self.points), 'setup_errors': self.data.get('setup_errors'),
                'effective_capture_start_ns':self.start, 'ready_ns':self.ready, 'ready_source':self.ready_source,
                'seats_with_exact_f200_prefix_at_cutoff': sum(s['observed_exact_prefix'] >= LAST for s in self.seat_stats.values()),
                'seats_with_exact_f200_prefix_at_tail': len(caught),
                'all_seats_exact_f200_at_tail_caught_up_ns': max(caught.values()) if len(caught) == 100 else None,
                'build': self.build, 'scenario': self.scenario, 'match': self.data.get('match'), 'clock': self.data.get('clock'),
                'authority_unique_frames': len(self.auth), 'complete_authority_sha256': td.hexdigest() if self.full_trace else None,
                'admission_stages':{k:{'witnessed':sum(v is True for v in rows) if any(v is not None for v in rows) else None,
                                       'rows_with_stage_evidence':sum(v is not None for v in rows)}
                                    for k in ('client_dial_started','client_dial_returned_with_path','client_auth_ack','server_admission_id',
                                              'server_match_join','both_ends_bound_same_generation') for rows in [self.admission[k]]},
                'target_negotiation_established_seats':len(self.established), 'confirmed_no_fallback_seats':len(self.native),
                'confirmed_fallback_after_target_seats':sum(p == 'fallback' for p in paths.values()), 'transport_observations': self.identified,
                'complete_seat_streams': len(self.complete_seats), 'events_observed': dict(self.events),
                'observed_application_counts': dict(self.raw_totals), 'observed_any_attempt_latency_including_later': distribution(self.all_deltas),
                'all_frames_diagnostic': self.window(1, FRAMES, self.cut),
                'score_window': self.window(FIRST, LAST, self.cut, strict=True),
                'score_observed_ignoring_order_diagnostic': self.window(FIRST, LAST, self.cut),
                'score_by_observed_path': {p:self.window(FIRST,LAST,self.cut,strict=True,roster={n for n in SEATS if paths.get(n,'unverified_or_other') == p})
                                           for p in sorted(set(paths.get(n,'unverified_or_other') for n in SEATS))},
                'score_by_observed_path_at_deadline': {p:self.window(FIRST,LAST,self.cut,strict=True,roster={n for n in SEATS if cut_paths[n]==p})
                                                       for p in sorted(set(cut_paths.values()))},
                'min_observed_exact_prefix_all_100': min((self.seat_stats.get(n, {}).get('observed_exact_prefix', 0) for n in SEATS)),
                'largest_measured_interapplication_gap': None if largest is None else {'ns': largest[0], 'seat': largest[1]},
                'per_seat': self.seat_stats, 'network_profile': self.profile, 'observed_network': self.net, 'traffic': self.traffic}


def compare(a, b):
    findings = Notes()
    if [a.target,b.target] != ['kcp','quic'] or not a.run_id or not b.run_id or a.run_id == b.run_id:
        findings.unknown('missing_distinct_requested_runs', [a.run_id, a.target, b.run_id, b.target])
    for label, ak, bk, present in [('build', a.build, b.build, all(a.build.values()) and all(b.build.values()) and a.binaries_ok and b.binaries_ok),
                                   ('scenario', a.scenario, b.scenario, a.scenario_ok and b.scenario_ok),
                                   ('profile', a.profile, b.profile, a.profile_ok and b.profile_ok)]:
        if not present or ak != bk:
            findings.unknown('unmatched_or_unverified_'+label, label)
    shared = set(a.auth).intersection(b.auth)
    for f in sorted(shared):
        h1,h2 = a.auth[f][0], b.auth[f][0]
        if h1 and h2 and h1 != h2:
            findings.fail('authority_trajectories_differ', [f, h1, h2])
    if not (a.full_trace and b.full_trace and a.f == b.f):
        findings.unknown('complete_equal_authority_not_established', [len(a.auth), len(b.auth)])
    if a.schedule.status() != PASS or b.schedule.status() != PASS:
        findings.unknown('unmatched_formal_commit_windows', [a.schedule.status(), b.schedule.status()])
    if a.bad_auth or b.bad_auth:
        findings.fail('fixed_reference_mismatch', [sorted(a.bad_auth), sorted(b.bad_auth)])
    eligible = findings.status() == PASS and a.match_ok and b.match_ok and a.time_ok and b.time_ok
    both_established = len(a.established) == len(b.established) == 100
    if not both_established:
        findings.unknown('full_rosters_target_negotiation_not_established', [len(a.established),len(b.established)])
    comparison_status = findings.status()
    paired = None
    if eligible:
        pa, pb = a.paths(), b.paths()
        path_pair = {n:pa.get(n,'unverified_or_other')+'/'+pb.get(n,'unverified_or_other') for n in SEATS}
        strata = {p:[] for p in set(path_pair.values())}
        for (n,f),ta in a.good.items():
            tb = b.good.get((n,f))
            if (n in a.established and n in b.established and FIRST <= f <= LAST and tb is not None and ta <= a.cut and tb <= b.cut
                    and f <= min(a.seat_stats[n]['observed_exact_prefix'], b.seat_stats[n]['observed_exact_prefix'])):
                strata[path_pair[n]].append((max(0,ta-a.auth[f][1]), max(0,tb-b.auth[f][1])))
        vals = [x for g in strata.values() for x in g]
        paired = {'n': len(vals), 'denominator': 16000, 'full_roster_target_strategies_established':both_established,
                  'both_rooms_native_confirmed': len(a.native) == len(b.native) == 100,
                  'all_observed_target_pairs':{'kcp_arm_latency':distribution(x for x,y in vals),
                      'quic_arm_latency':distribution(y for x,y in vals), 'quic_minus_kcp_per_pair':distribution(y-x for x,y in vals)},
                  'by_observed_path_kcp_then_quic': {p:{'n':len(vals), 'roster':sum(v == p for v in path_pair.values()),
                      'kcp_arm_observed_latency':distribution(x for x,y in vals),
                      'quic_arm_observed_latency':distribution(y for x,y in vals),
                      'quic_minus_kcp_per_pair':distribution(y-x for x,y in vals)} for p,vals in sorted(strata.items())}}
    statuses = [a.status(), b.status(), comparison_status]
    return {'status': FAIL if FAIL in statuses else UNKNOWN if UNKNOWN in statuses else PASS,
            'comparison_checks': comparison_status, 'comparison_issues': findings.notes,
            'matched_observed_correct_by_both_cutoffs_only': paired, 'runs': [a.report(), b.report()]}


def load(path):
    def unique(pairs):
        result = dict(pairs)
        if len(result) != len(pairs):
            raise ValueError('duplicate object key')
        return result
    def finite(s):
        x = float(s)
        if not math.isfinite(x):
            raise ValueError('nonfinite JSON number')
        return x
    try:
        raw = json.loads(Path(path).read_text(encoding='utf-8'), object_pairs_hook=unique,
                         parse_float=finite, parse_constant=finite)
        return Run(raw)
    except (OSError, ValueError, RecursionError) as e:
        r = Run({})
        r.unknown('input_unreadable', str(e))
        return r


def main():
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--single', action='store_true', help='judge one measured run (release or archived)')
    ap.add_argument('run', nargs='+', help='one JSON with --single; for archived pairs only: KCP JSON then QUIC JSON')
    args = ap.parse_args()
    if len(args.run) != (1 if args.single else 2):
        ap.error('use --single RUN.json or KCP.json QUIC.json')
    r = [load(p) for p in args.run]
    result = r[0].report() if args.single else compare(*r)
    print(json.dumps(result, ensure_ascii=False, allow_nan=False, separators=(',', ':')))
    return {PASS: 0, FAIL: 1, UNKNOWN: 2}[result['status']]


if __name__ == '__main__':
    sys.exit(main())
