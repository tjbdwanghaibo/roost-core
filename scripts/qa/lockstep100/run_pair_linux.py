#!/usr/bin/env python3
"""Run the two bounded, self-hosted release fixtures on the project's dedicated guest.

No remote endpoint, seat-count, traffic-shape or command options. Supply a single
Linux test executable and build.json in a fresh private staging directory. Only
this invocation's peer namespaces may be created and removed. The guest's root
network namespace, firewall, forwarding settings and older research lane are not
configured by this runner. See the package README for what the numbers mean.
"""
import contextlib
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import signal
import subprocess
import sys
import time

SERVER, CLIENT = 'roost-ls100-s', 'roost-ls100-c'
ENDS = {'down': (SERVER, 'rdwn-host', '10.237.83.1/30'),
        'up': (CLIENT, 'rdwn-client', '10.237.83.2/30')}
PROFILE = {'up_loss_pct': 5, 'down_loss_pct': 5, 'per_direction_rate_mbit': 20,
           'one_way_delay_ms': 20, 'one_way_normal_jitter_ms': 5,
           'queue_limit_packets': 1000, 'applied_before_handshake': True}


def check(condition, why):
    if not condition:
        raise RuntimeError(why)


def run(*args):
    return subprocess.check_output(args, text=True, stderr=subprocess.STDOUT, timeout=12)


def save(path, obj):
    with path.open('x', encoding='utf-8') as f:
        json.dump(obj, f, ensure_ascii=False, separators=(',', ':'), allow_nan=False)
        f.write('\n')


def json_cmd(*args):
    return json.loads(run(*args))


def in_net(ns, *args):
    return run('ip', 'netns', 'exec', ns, *args)


def mib(ns, proc_file, group):
    lines = in_net(ns, 'cat', proc_file).splitlines()
    rows = [s.split()[1:] for s in lines if s.startswith(group + ':')]
    check(len(rows) == 2 and len(rows[0]) == len(rows[1]), 'missing IP statistics')
    return dict(zip(rows[0], map(int, rows[1])))


def sample():
    result = {}
    for direction, (ns, dev, _) in ENDS.items():
        begin = time.monotonic_ns()
        qdiscs = json.loads(in_net(ns, 'tc', '-s', '-j', 'qdisc', 'show', 'dev', dev))
        main = [q for q in qdiscs if q.get('kind') == 'netem' and q.get('handle') == '1:']
        check(len(main) == 1, 'isolated root netem queue missing')
        q = main[0]
        # Use the sender namespace's IPv4 layer, not qdisc bytes as IP bytes.
        # There is no default route or concurrent workload; child control is pipes.
        ip = mib(ns, '/proc/net/snmp', 'Ip')
        ext = mib(ns, '/proc/net/netstat', 'IpExt')
        pkt_key = 'OutTransmits' if 'OutTransmits' in ip else 'OutRequests'
        result[direction] = dict(begin_ns=begin, end_ns=time.monotonic_ns(), qdisc=q,
                                 sent=q['packets'], dropped=q['drops'], queue_bytes=q['bytes'],
                                 ipv4_out_octets=ext['OutOctets'], ipv4_packet_counter=pkt_key,
                                 ipv4_packets=ip[pkt_key])
    return result


@contextlib.contextmanager
def isolated_pair():
    marker = Path('/etc/roost-dual-weaknet-profile')
    check(os.geteuid() == 0 and sys.platform == 'linux' and marker.is_file() and
          not marker.is_symlink() and marker.stat().st_uid == 0 and
          marker.read_text().strip() == 'roost-dual-weaknet', 'dedicated test guest required')
    lock = Path('/run/roost-release100.lock')
    fd = os.open(lock, os.O_CREAT | os.O_CLOEXEC | os.O_NOFOLLOW | os.O_RDWR, 0o600)
    owned = {}
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        check(not any(Path('/run/netns', ns).exists() for ns, _, _ in ENDS.values()),
              'release namespaces already exist; refusing to take them over')
        for ns, _, _ in ENDS.values():
            run('ip', 'netns', 'add', ns)
            stat = Path('/run/netns', ns).stat()
            owned[ns] = (stat.st_dev, stat.st_ino)
        # Both ends start inside new, otherwise disconnected namespaces.
        run('ip', '-n', SERVER, 'link', 'add', 'rdwn-host', 'type', 'veth',
            'peer', 'name', 'rdwn-client', 'netns', CLIENT)
        configured = {}
        for direction, (ns, dev, addr) in ENDS.items():
            run('ip', '-n', ns, 'addr', 'add', addr, 'dev', dev)
            run('ip', '-n', ns, 'link', 'set', 'lo', 'up')
            run('ip', '-n', ns, 'link', 'set', dev, 'up')
            in_net(ns, 'ethtool', '-K', dev, 'tso', 'off', 'gso', 'off', 'gro', 'off')
            features = in_net(ns, 'ethtool', '-k', dev)
            for name in ('tcp-segmentation-offload', 'generic-segmentation-offload', 'generic-receive-offload'):
                check(re.search('^' + name + r': off\b', features, re.M), 'packet aggregation not disabled: ' + name)
            in_net(ns, 'tc', 'qdisc', 'add', 'dev', dev, 'root', 'handle', '1:', 'netem',
                   'limit', '1000', 'delay', '20ms', '5ms', 'distribution', 'normal',
                   'loss', 'random', '5%', 'rate', '20mbit')
            qtext = in_net(ns, 'tc', 'qdisc', 'show', 'dev', dev)
            check(all(re.search(p, qtext, re.I) for p in (r'\bnetem\b', r'limit 1000\b',
                  r'delay 20(?:\.0+)?ms\s+5(?:\.0+)?ms', r'loss (?:random )?5(?:\.0+)?%',
                  r'rate 20(?:\.0+)?mbit')), 'unexpected active shape: ' + qtext)
            check(not run('ip', '-n', ns, '-4', 'route', 'show', 'default').strip() and
                  not run('ip', '-n', ns, '-6', 'route', 'show', 'default').strip(), 'unexpected default route')
            check({d['ifname'] for d in json_cmd('ip', '-n', ns, '-j', 'link', 'show')} == {'lo', dev},
                  'unexpected device in release namespace')
            configured[direction] = qtext.strip()
        yield configured
    finally:
        # Never kill namespace occupants, reclaim a preexisting name, delete any
        # global firewall rules, or remove/recycle another invocation's files.
        problems = []
        for ns, ident in reversed(list(owned.items())):
            try:
                s = Path('/run/netns', ns).stat()
                if (s.st_dev, s.st_ino) != ident or run('ip', 'netns', 'pids', ns).strip():
                    problems.append(ns)
                    continue
                run('ip', 'netns', 'delete', ns)
            except (OSError, subprocess.SubprocessError):
                problems.append(ns)
        os.close(fd)
        check(not problems, 'namespace identity changed or still in use; left in place: ' + ', '.join(problems))


def assemble(raw, mode, build, before, after, config):
    check(raw.get('schema') == 'lockstep100/v1' and raw.get('target') == mode, 'unexpected raw fixture identity')
    # Never fill gaps in the client/authority ledger with expected test data.
    observed_build = raw.get('build', {})
    for k, expected in [('source_sha256', build['source_sha256']), ('server_sha256', build['binary_sha256']),
                        ('client_sha256', build['binary_sha256'])]:
        if observed_build.get(k):
            check(observed_build[k] == expected, 'fixture build differs: ' + k)
    raw['runner_build'] = build
    network = {'profile': PROFILE, 'active_tc': config}
    traffic = raw.setdefault('traffic', {})
    traffic['boundary'] = ('ip_bytes/ip_packets: sender-namespace IPv4 OutOctets and the named packet counter, '
                           'whole run, pre-handshake through fixture return incl. orderly teardown; shared link, not exact per-seat IP. '
                           'qdisc opportunities: sent packets + drops, includes link metadata; configured loss is not an observed packet fraction.')
    for direction in ENDS:
        first, last = before[direction], after[direction]
        check(first['ipv4_packet_counter'] == last['ipv4_packet_counter'], 'inconsistent IPv4 counter')
        diff = {k: last[k]-first[k] for k in ('sent','dropped','queue_bytes','ipv4_out_octets','ipv4_packets')}
        check(min(diff.values()) >= 0, 'inconsistent monotonically increasing counters')
        network[direction] = dict(seen_packets=diff['sent']+diff['dropped'], dropped_packets=diff['dropped'],
                                  sent_packets=diff['sent'], qdisc_bytes=diff['queue_bytes'],
                                  before_ns=first['end_ns'], after_ns=last['end_ns'])
        traffic.setdefault(direction, {}).update(ip_bytes=diff['ipv4_out_octets'], ip_packets=diff['ipv4_packets'],
                                                ip_packet_counter=last['ipv4_packet_counter'])
    raw['network'] = network
    return raw


def exercise(mode, folder, build):
    exe = Path('release100.test').resolve(strict=True)
    raw_path = (folder/'raw.json').resolve()
    with isolated_pair() as config:
        before = sample()
        save(folder/'network-start.json', dict(config=config, counters=before))
        env = {k:v for k,v in os.environ.items() if not k.startswith('ROOST_')}
        env.update(ROOST_LOCKSTEP100_MODE=mode, ROOST_LOCKSTEP100_OUT=str(raw_path),
                   ROOST_LOCKSTEP100_SOURCE_SHA256=build['source_sha256'], GOMAXPROCS='4')
        args = ['ip','netns','exec',SERVER,str(exe),'-test.run=^TestLockstep100Fixture$',
                '-test.v','-test.count=1','-test.timeout=180s']
        with (folder/'fixture.log').open('xb') as log:
            proc = subprocess.Popen(args, stdout=log, stderr=subprocess.STDOUT, env=env, start_new_session=True)
            try:
                rc = proc.wait(timeout=190)
            finally:
                if proc.poll() is None:
                    os.killpg(proc.pid, signal.SIGTERM)
                    try: proc.wait(timeout=4)
                    except subprocess.TimeoutExpired:
                        os.killpg(proc.pid, signal.SIGKILL)
                        proc.wait()
        after = sample()
        save(folder/'network-end.json', after)
        save(folder/'execution.json', {'go_test_exit':rc, 'mode':mode, 'captured':raw_path.is_file()})
        if not raw_path.is_file():
            return False
        derived = assemble(json.loads(raw_path.read_text()), mode, build, before, after, config)
        save(folder/'measured.json', derived)
        return rc == 0


def main():
    check(len(sys.argv) == 2 and sys.argv[1] in ('--preflight','--run'), 'use --preflight or --run')
    os.umask(0o077)
    if sys.argv[1] == '--preflight':
        with isolated_pair() as conf:
            print(json.dumps({'profile':conf, 'counters':sample()}, separators=(',',':')))
        return 0
    build = json.loads(Path('build.json').read_text())
    check(all(re.fullmatch(r'[0-9a-f]{64}', build[k]) for k in ('source_sha256','binary_sha256')), 'missing build identity')
    check(hashlib.sha256(Path('release100.test').read_bytes()).hexdigest() == build['binary_sha256'], 'test executable mismatch')
    root = Path('results')
    root.mkdir(mode=0o700, exist_ok=False)
    success = []
    for mode in ('kcp','quic'):
        dest = root/mode
        dest.mkdir(mode=0o700)
        success.append(exercise(mode, dest, build))
    print('Two bounded fixture invocations finished. Check each raw ledger and run the independent verdict before claiming PASS.')
    return int(not all(success))


if __name__ == '__main__':
    sys.exit(main())
