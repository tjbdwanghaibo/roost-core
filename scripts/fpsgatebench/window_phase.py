"""Predeclare a fixed wall window from two actual, pre-window tick samples."""

_NS = 1_000_000_000
_HZ = 60
_I64 = (1 << 63) - 1
_U64 = (1 << 64) - 1
# run.py allows 60 s of warmup after readiness; allow 5 s for sampling/handoff.
_MAX_SAMPLE_AGE_NS = 65 * _NS
_FIELDS = ('room', 'tick', 'sourceNS', 'sourceMonoNS', 'originTick', 'originUnixNS')
_METHOD = (
    'Preflight only: project each tick-clock origin as sourceNS - sourceMonoNS '
    '(paired readings of the actual same physics step). Select the midpoint of '
    'the widest circular gap between all ideal 60 Hz step phases. Among equal '
    'widest gaps choose the closest representable wall ns, then the earliest '
    'start at/after notBeforeNS within one period. minimumScheduledDistanceNS '
    'is the rounded-down distance from that start to the nearest ideal step; '
    'the end has the same phase for an integral number of periods. It ignores '
    'future wall/monotonic drift and scheduling lateness; not a pass criterion.'
)


def _integer(value, name, low=1, high=_I64):
    if type(value) is not int or not low <= value <= high:
        raise ValueError(f'{name} must be an integer in [{low}, {high}]')
    return value


def _arc(a, b, circumference):
    return min((a - b) % circumference, (b - a) % circumference)


def choose_start(not_before_ns: int, duration_ns: int, rooms: list[dict]) -> dict:
    """Return a JSON-ready declaration or raise ValueError; never read a clock.

    One latest warmup sample per room. sourceMonoNS must come from the same
    actual Source instant as sourceNS, measured since the world's OnStart;
    substituting the scheduled deadline loses observed lateness. The evidence
    producer is responsible for that provenance (equality alone proves neither
    substitution nor a late tick). Never look at in-window rows or shift end
    independently. Room IDs may be positive integers or nonblank string labels.
    """
    _integer(not_before_ns, 'not_before_ns')
    _integer(duration_ns, 'duration_ns')
    if not isinstance(rooms, list) or len(rooms) != 2:
        raise ValueError('exactly two latest room samples are required')

    evidence = []
    phases = []
    ids = set()
    for row in rooms:
        if not isinstance(row, dict) or not all(k in row for k in _FIELDS):
            raise ValueError(f'each room sample requires {_FIELDS}')
        rid = row['room']
        if type(rid) is int:
            _integer(rid, 'room')
        elif type(rid) is not str or not rid.strip() or rid != rid.strip():
            raise ValueError('invalid room ID')
        if ids and type(rid) is not type(next(iter(ids))):
            raise ValueError('room IDs must have the same type')
        if rid in ids:
            raise ValueError(f'duplicate room ID: {rid}')
        ids.add(rid)
        origin_tick = _integer(row['originTick'], 'originTick', 0, _U64)
        tick = _integer(row['tick'], 'tick', origin_tick + 1, _U64)
        source = _integer(row['sourceNS'], 'sourceNS')
        mono = _integer(row['sourceMonoNS'], 'sourceMonoNS')
        origin_wall = _integer(row['originUnixNS'], 'originUnixNS')
        if not 0 < not_before_ns - source <= _MAX_SAMPLE_AGE_NS:
            raise ValueError(f'room {rid}: sourceNS must be strictly preflight and at most 65 s old')
        # Match fpsroom.deadline: floor *after* multiplying by the tick span.
        due = (tick - origin_tick) * _NS // _HZ
        if mono < due:
            raise ValueError(f'room {rid}: actual sourceMonoNS predates its step deadline')
        origin = source - mono
        # Catch absolute monotonic stamps accidentally supplied as elapsed time.
        # This is a clock-domain sanity check, NOT a cap on actual tick lateness.
        if origin <= 0 or abs(origin - origin_wall) > _MAX_SAMPLE_AGE_NS:
            raise ValueError(f'room {rid}: implausible projected clock origin')
        phases.append(((origin - not_before_ns) * _HZ) % _NS)
        evidence.append({**{k: row[k] for k in _FIELDS}, 'projectedOriginNS': origin,
                         'originWallAdjustmentNS': origin - origin_wall,
                         'scheduledMonoNS': due, 'sourceLatenessNS': mono - due})

    # 圆长为 10^9 个 1/60 ns 单位；相位相同时跨圈空隙正好是一整圈。
    a, b = sorted(phases)
    gaps = [(a, b), (b, a + _NS)]
    widest = max(right - left for left, right in gaps)
    # Midpoints live on a 1/120 ns grid. Include the two window limits: the
    # closest representable instant can be across the zero/one-period seam.
    scale, circumference = 2 * _HZ, 2 * _NS
    last = (_NS - 1) // _HZ
    candidates = []
    for left, right in gaps:
        if right - left != widest:
            continue
        mid = (left + right) % circumference
        base = mid // scale
        for shift in (0, last, base, base + 1):
            if shift <= last:
                candidates.append((_arc(shift * scale, mid, circumference), shift))
    _, shift = min(candidates)
    start = not_before_ns + shift
    end = _integer(start + duration_ns, 'endNS')
    nearest = min(_arc(shift * _HZ, p, _NS) for p in phases)
    return {'startNS': start, 'endNS': end, 'notBeforeNS': not_before_ns,
            'shiftNS': shift, 'minimumScheduledDistanceNS': nearest // _HZ,
            'rooms': sorted(evidence, key=lambda r: r['room']), 'method': _METHOD}
