"""Native protocol/geometry regression. Python 3 standard library only; no files written."""
import json
import struct
import subprocess
import sys

EXE = sys.argv[1]
NX, NZ = 7, 2
N = NX * NZ
# One extra column makes two known-empty tiles; 4 m tile core, 1.25 m border.
HEADER = struct.pack('<4s3Ii12f', b'RNB1', NX, NZ, 16, -7, 0, -1, 0, 28, 9, 8,
                     .25, .1, .35, 1.8, .3, 45)


def quad(a, b, c, d, area):
    return [(area, a, b, c), (area, a, c, d)]


def floor(x0, x1, z0, z1, y, area):
    return quad((x0, y, z0), (x0, y, z1), (x1, y, z1), (x1, y, z0), area)


def request(tris, tiles):
    b = bytearray(HEADER + struct.pack('<I', len(tris)))
    for area, a, c, d in tris:
        b.extend(struct.pack('<I9f', area, *a, *c, *d))
    b.extend(struct.pack('<I', len(tiles)))
    for tile in tiles:
        b.extend(struct.pack('<i', -1 if tile is None else len(tile)))
        if tile:
            b.extend(tile)
    return b


def call(tris, tiles):
    p = subprocess.run([EXE], input=request(tris, tiles), capture_output=True, timeout=10)
    assert p.returncode == 0, p.stderr
    buf = p.stdout
    assert struct.unpack_from('<4sI', buf) == (b'RNO1', N)
    pos = 8

    def block():
        nonlocal pos
        n, = struct.unpack_from('<I', buf, pos)
        pos += 4 + n
        return buf[pos-n:pos]

    blocks = [block() for _ in range(N)]
    doc = json.loads(block())
    assert len(buf) == pos
    return blocks, doc, buf


def contains(poly, x, y, z):
    vs = poly['vertices']
    if max(abs(p['y'] - y) for p in vs) > .2:
        return False
    sides = [(b['x'] - a['x'])*(z - a['z']) - (b['z'] - a['z'])*(x - a['x'])
             for a, b in zip(vs, vs[1:] + vs[:1])]
    return min(sides) >= -1e-8 or max(sides) <= 1e-8


def route(doc, start, goal):
    src = [p['id'] for p in doc['polygons'] if contains(p, *start)]
    dst = {p['id'] for p in doc['polygons'] if contains(p, *goal)}
    assert src and dst, 'test endpoints outside baked ground'
    edges = {}
    for e in doc['portals']:
        edges.setdefault(e['from'], []).append(e['to'])
    seen = set(src)
    while src:
        n = src.pop()
        if n in dst:
            return True
        for m in edges.get(n, ()):
            if m not in seen:
                seen.add(m)
                src.append(m)
    return False


if __name__ == '__main__':
    base = floor(0, 24, 0, 8, 0, 0) + floor(0, 24, 0, 8, 4, 31)
    # Deliberately mark a vertical wall with an ordinary WALKABLE area: slope
    # rejection changes the span type, but the wall must still rasterize.
    wall = quad((11, 0, 0), (11, 2.5, 0), (11, 2.5, 8), (11, 0, 8), 0)
    old, before, _ = call(base, [None]*N)
    assert old[NX-1] == old[-1] == b''
    assert before['areas'] == [{'id': 0, 'cost': 1}, {'id': 31, 'cost': 1}]
    assert before['unityVersion'] == 'Recast v1.6.0' and before['agentTypeId'] == -7
    assert route(before, (2, 0, 4), (22, 0, 4))
    assert not route(before, (2, 0, 4), (2, 4, 4))
    # Geometry plus padded border overlaps columns two and three, both rows.
    dirty = [None if i % NX in (2, 3) else blob for i, blob in enumerate(old)]
    built, after, packet = call(base + wall, dirty)
    assert packet == call(base + wall, [None]*N)[2], 'incremental != full build'
    assert packet == call([], built)[2], 'pure cache replay changed output'
    assert not route(after, (2, 0, 4), (22, 0, 4))
    assert route(after, (2, 4, 4), (22, 4, 4))
    assert any(a != b for a, b in zip(built, old))
    assert all(a == b for i, (a, b) in enumerate(zip(built, old)) if dirty[i] is not None)
    # Area 1 wins at coplanar voxel tops, but doesn't mark a whole XZ column:
    # the upper deck remains connected after the forbidden strip is applied.
    _, strip, _ = call(base + floor(10, 12, 0, 8, 0, 1), dirty)
    assert not route(strip, (2, 0, 4), (22, 0, 4)) and route(strip, (2, 4, 4), (22, 4, 4))
    # The low ceiling is not coplanar with the floor. Clearance filtering must
    # remove the bottom passage, independently of the upper deck's connectivity.
    _, low, _ = call(base + floor(10, 12, 0, 8, 1.0, 1), dirty)
    assert not route(low, (2, 0, 4), (22, 0, 4)) and route(low, (2, 4, 4), (22, 4, 4))
    # Same horizontal endpoints, 4 m apart vertically; only the separate ramp
    # and its landing join the decks. The graph check follows native links only.
    decks = floor(0, 7, 0, 8, 0, 0) + floor(19, 24, 0, 8, 4, 0) + floor(0, 19, 5, 8, 4, 31)
    ramp = quad((7, 0, 0), (7, 0, 3), (19, 4, 3), (19, 4, 0), 7)
    for geometry, expected in ((decks, False), (decks + ramp, True)):
        _, scene, _ = call(geometry, [None]*N)
        assert route(scene, (4, 0, 6.5), (4, 4, 6.5)) == expected
    # Exercise an asymmetric cross-tile area boundary (long edge faces shorter
    # edges). These are the cases in which round(t*255)/255 may spill past the
    # target edge. Both published endpoints must still be on both finite edges.
    notch = floor(1.75, 4.5, 4.5, 7.25, 0, 1)
    _, split, _ = call(base + notch + floor(12, 20, 2.75, 5.25, 0, 5), [None]*N)
    assert route(split, (2, 0, 1.5), (22, 0, 1.5))
    assert any(p['area'] == 5 for p in split['polygons'])
    import math
    def edge_distance(a, b, p):
        x, z = b['x'] - a['x'], b['z'] - a['z']
        t = min(1, max(0, ((p['x']-a['x'])*x + (p['z']-a['z'])*z)/(x*x+z*z)))
        return math.hypot(a['x'] + t*x - p['x'], a['z'] + t*z - p['z'])
    partials = 0
    for e in split['portals']:
        for pid in (e['from'], e['to']):
            vs = split['polygons'][pid]['vertices']
            matches = [(a, b) for a, b in zip(vs, vs[1:]+vs[:1])
                       if max(edge_distance(a, b, e[k]) for k in ('left','right')) <= .002]
            assert len(matches) == 1
            a, b = matches[0]
            edge = math.hypot(a['x']-b['x'], a['z']-b['z'])
            l, r = e['left'], e['right']
            partials += edge - math.hypot(l['x']-r['x'], l['z']-r['z']) > .01
    assert partials > 0
    # Truncated and structurally invalid cached blocks fail before output.
    for bad in (old[0][:-1], old[0][:8], b'NOPE'+old[0][4:]):
        r = subprocess.run([EXE], input=request([], [bad]+old[1:]), capture_output=True, timeout=5)
        assert r.returncode > 0 and r.stderr and not r.stdout
    print(f'PASS: {N} tiles, {dirty.count(None)} rebuilt, {N-dirty.count(None)} reused; '
          f'{len(after["polygons"])} polygons, {len(after["portals"])} directed portals after wall; '
          f'{partials} proper sub-edges verified in split-seam case')
