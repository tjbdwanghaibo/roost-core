"""黑箱测试。仅标准库；所有美术输入在临时目录中现场生成，结束即清理。"""
import hashlib
import json
import math
import os
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
CLI = [sys.executable, str(HERE.parent / 'cli.py')]
BLENDER = os.environ.get('BLENDER_BIN', 'blender')
sys.dont_write_bytecode = True
sys.path.insert(0, str(HERE.parent))
from contract import check_position, check_size, frame_times, validate_map


def glb(path, bad=None):
    # 手工编码 glTF 数值是独立 oracle：不是再用待测导入器算期望值。
    buf = bytearray()
    views, accessors = [], []
    def acc(rows, kind, comp=5126, bounds=False):
        fmt = {5126: 'f', 5123: 'H'}[comp]
        start = len(buf)
        for row in rows:
            buf.extend(struct.pack('<' + fmt * len(row), *row))
        views.append(dict(buffer=0, byteOffset=start, byteLength=len(buf)-start))
        buf.extend(b'\0' * (-len(buf) % 4))
        a = dict(bufferView=len(views)-1, componentType=comp, count=len(rows), type=kind)
        if bounds:
            a.update(min=list(map(min, zip(*rows))), max=list(map(max, zip(*rows))))
        accessors.append(a)
        return len(accessors)-1
    ident = [1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1]
    inv = ident.copy()
    inv[13] = -1
    ibm = acc([ident, inv], 'MAT4')
    attrs = {'POSITION': acc([(0, 1, 0), (.1, 1, 0), (0, 1, .1)], 'VEC3', bounds=True),
             'JOINTS_0': acc([(1, 0, 0, 0)]*3, 'VEC4', 5123), 'WEIGHTS_0': acc([(1, 0, 0, 0)]*3, 'VEC4')}
    times = acc([(.25,), (1.25,)], 'SCALAR', bounds=True)
    rot = acc([(0, 0, 0, 1), (0, 0, math.sqrt(3)/2, .5)], 'VEC4')
    loc = acc([(1.5, 2, 3), (2.5, 2, 3)], 'VEC3')  # 首个动作起点不同于静止基准
    scale = acc([(2, 2, 2), (3, 1, 4)], 'VEC3')
    short = acc([(.5,), (1.125,)], 'SCALAR', bounds=True)
    still = acc([(0, 1.5, 0)]*2, 'VEC3')
    clips = [dict(name='Sweep', samplers=[dict(input=times, output=rot), dict(input=times, output=loc),
                                         dict(input=times, output=scale)],
                  channels=[dict(sampler=0, target=dict(node=2, path='rotation')),
                            dict(sampler=1, target=dict(node=0, path='translation')),
                            dict(sampler=2, target=dict(node=0, path='scale'))]),
             dict(name='Idle', samplers=[dict(input=short, output=still)],
                  channels=[dict(sampler=0, target=dict(node=3, path='translation'))])]
    doc = dict(asset=dict(version='2.0'), scene=0, scenes=[dict(nodes=[0])],
               nodes=[dict(name='Anchor', translation=[1, 2, 3], scale=[2, 2, 2],
                           rotation=[0, math.sqrt(.5), 0, math.sqrt(.5)], children=[1]),
                      dict(name='Rig', children=[2, 4]), dict(name='Root', children=[3]),
                      dict(name='Tip', translation=[0, 1, 0]), dict(name='Skin', mesh=0, skin=0)],
               skins=[dict(name='Rig', joints=[2, 3], skeleton=2, inverseBindMatrices=ibm)],
               meshes=[dict(primitives=[dict(attributes=attrs)])], animations=clips,
               buffers=[dict(byteLength=len(buf))], bufferViews=views, accessors=accessors)
    if bad == 'cubic':
        clips[0]['samplers'][0]['interpolation'] = 'CUBICSPLINE'
    if bad == 'two':
        doc['scenes'][0]['nodes'].append(5)
        doc['nodes'].extend([dict(name='Rig2', children=[6, 7]), dict(name='J', children=[8]),
                             dict(name='Skin2', mesh=0, skin=1), dict(name='JTip', translation=[0, 1, 0])])
        doc['skins'].append(dict(name='Rig2', joints=[6, 8], skeleton=6, inverseBindMatrices=ibm))
    header = json.dumps(doc).encode('ascii')
    header += b' ' * (-len(header) % 4)
    path.write_bytes(struct.pack('<4sIII4s', b'glTF', 2, 28 + len(header) + len(buf), len(header), b'JSON') + header +
                     struct.pack('<I4s', len(buf), b'BIN\0') + buf)


def invoke(*args, success=True):
    p = subprocess.run([*CLI, *map(str, args)], capture_output=True, text=True)
    if (p.returncode == 0) != success:
        raise AssertionError(f'{p.args}\nstdout: {p.stdout}\nstderr: {p.stderr}')
    return p.stdout if success else p.stderr


def rotate(q, v):
    a, b, c, w = q
    x, y, z = v
    tx, ty, tz = 2*(b*z-c*y), 2*(c*x-a*z), 2*(a*y-b*x)
    return (x+w*tx+b*tz-c*ty, y+w*ty+c*tx-a*tz, z+w*tz+a*ty-b*tx)


class ImportTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        temp = tempfile.TemporaryDirectory(prefix='battleasset-loader-')
        cls.addClassCleanup(temp.cleanup)
        cls.loader = Path(temp.name) / ('checkload.exe' if os.name == 'nt' else 'checkload')
        env = dict(os.environ, GOPROXY='off', GOTOOLCHAIN='local', GOWORK='off')
        env.setdefault('GOCACHE', str(Path(temp.name) / 'gocache'))
        subprocess.run(['go', 'build', '-o', str(cls.loader), str(HERE / 'testdata/checkload.go')],
                       cwd=HERE.parents[2], env=env, check=True)

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='battleasset-test-')
        self.addCleanup(self.tmp.cleanup)
        self.dir = Path(self.tmp.name)

    def near(self, a, b, eps=5e-5):
        self.assertEqual(len(a), len(b))
        for x, y in zip(a, b):
            self.assertAlmostEqual(x, y, delta=eps, msg=f'{a} != {b}')

    def pack(self, src, rig, clip, active, hz, extra=None):
        parts = [dict(id='tip', bone='Tip', radius=.12), dict(id='base', bone='Root', radius=.25)]
        if extra:
            parts.append(dict(id='offset', bone='Tip', radius=.04, offset=extra))
        mapping = dict(armature=rig, clip=clip, parts=parts, active=active, hz=hz)
        side, out = self.dir / 'map.json', self.dir / (src.stem + '-' + clip.replace('|', '_') + '.json')
        side.write_text(json.dumps(mapping), encoding='utf8')
        sha = hashlib.sha256(src.read_bytes()).hexdigest()
        invoke('extract', src, '--map', side, '--out', out)
        subprocess.run([str(self.loader), str(out)], check=True)
        p = json.loads(out.read_text('utf8'))
        self.assertEqual(set(p), {'version','sourceSHA256','clip','hz','parts','frames','active'})
        self.assertEqual((p['version'], p['sourceSHA256'], p['clip'], p['hz'], p['active']), (1, sha, clip, hz, active))
        self.assertEqual(p['parts'], [{k: part[k] for k in ('id','bone','radius')} for part in parts])
        for fr in p['frames']:
            self.assertEqual(set(fr), {'t','poses'})
            self.assertEqual(len(fr['poses']), len(parts))
            for pose in fr['poses']:
                self.assertEqual(set(pose), {'p','q'})
                self.assertAlmostEqual(sum(x*x for x in pose['q']), 1, places=5)
        self.assertEqual(sha, hashlib.sha256(src.read_bytes()).hexdigest())
        self.assertEqual(json.loads(side.read_text('utf8')), mapping)
        self.assertFalse(list(self.dir.glob('*.blend*')))
        return p['frames']

    def test_glb(self):
        src = self.dir / 'rig.glb'
        glb(src)
        inventory = json.loads(invoke('list', src))
        rig = inventory['armatures'][0]
        self.assertTrue(rig['skinnedMeshes'])
        self.assertIn({'name':'Tip', 'parent':'Root'}, rig['bones'])
        clips = {c['name']: c for c in inventory['clips']}
        self.assertEqual(set(clips), {'Sweep','Idle'})
        self.assertEqual(len(clips['Sweep']['bindings']), 2)
        fs = self.pack(src, rig['name'], 'Sweep', [.1,.9], 8, [0,.25,0])
        self.near([f['t'] for f in fs], [i/8 for i in range(9)])
        for f in fs:
            t = f['t']
            tip, root, off = f['poses']
            ang = math.radians(120*t)
            self.near(tip['p'], [1.5+t, 2+(2-t)*math.cos(ang), 3+(2+t)*math.sin(ang)])
            self.near(root['p'], [1.5+t, 2, 3])
            self.near([o-p for o,p in zip(off['p'],tip['p'])], [0,.25*(2-t)*math.cos(ang),.25*(2+t)*math.sin(ang)])
            self.near(rotate(tip['q'], [0,1,0]), [0, math.cos(ang), math.sin(ang)])
        idle = self.pack(src, rig['name'], 'Idle', [0,.5], 5)
        self.near([f['t'] for f in idle], [0,.2,.4,.6,.625])
        for f in idle:
            self.near(f['poses'][0]['p'], [1,5,3])
            self.near(f['poses'][1]['p'], [1,2,3])

    def test_fbx(self):
        src = self.dir / 'rig.fbx'
        r = subprocess.run([BLENDER, '--background', '--factory-startup', '--disable-autoexec', '--python-exit-code','1',
                            '--python', str(HERE / 'make_fbx.py'), '--', str(src)], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr+r.stdout)
        inv = json.loads(invoke('list', src))
        self.assertEqual(len(inv['clips']), 1)
        self.assertTrue(inv['armatures'][0]['skinnedMeshes'])
        clip = inv['clips'][0]
        self.assertAlmostEqual(clip['duration'], 1.001, places=5)
        fs = self.pack(src, inv['armatures'][0]['name'], clip['name'], [.1,.95], 11)
        self.assertEqual(len(fs), 13)
        self.assertAlmostEqual(fs[-1]['t'], 1.001, places=5)
        for f in fs:
            t = f['t']/clip['duration']
            tip, root = f['poses']
            # 源单位 cm，rig 放大两倍、绕 Blender Z 轴转 90 度，FK 后再转世界轴。
            theta = math.pi*t/2
            self.near(root['p'], [1, 3, -(2+t)], 2e-4)
            self.near(tip['p'], [1-2*math.cos(theta), 3, -(2+t-2*math.sin(theta))], 2e-4)
            self.near(rotate(tip['q'], [0,1,0]), [-math.cos(theta), 0, math.sin(theta)], 2e-4)
        motion = self.dir / 'Rig@Sweep.fbx'
        motion_info = json.loads(invoke('list', motion))
        asset = motion_info['armatures'][0]
        take = motion_info['clips'][0]
        self.assertEqual(asset['skinnedMeshes'], [])
        self.assertNotEqual(take['name'], 'Sweep')  # 文件名不是 take 名
        bare = self.pack(motion, asset['name'], take['name'], [.1,.95], 11)
        self.assertEqual(len(fs), len(bare))
        for f,g in zip(fs, bare):
            self.near([f['t']], [g['t']])
            for a,b in zip(f['poses'],g['poses']):
                self.near(a['p'], b['p'])
                self.assertAlmostEqual(abs(sum(x*y for x,y in zip(a['q'],b['q']))), 1, places=5)
        self.assertIn('多层 FBX AnimationStack', invoke('list', self.dir / 'layered.fbx', success=False))
        takes = self.dir / 'takes.fbx'
        multi = json.loads(invoke('list', takes))
        self.assertEqual(len(multi['clips']), 2)
        hold = next(c for c in multi['clips'] if 'Hold' in c['name'])
        self.assertTrue(all(c['rigBound'] for c in multi['clips']))
        static = self.pack(takes, multi['armatures'][0]['name'], hold['name'], [0,.5], 3)
        for fr in static:
            self.near(fr['poses'][0]['p'], [-1, 3, -2.5], 3e-4)
            self.near(fr['poses'][1]['p'], [1, 3, -2.5], 3e-4)

    def test_rejections(self):
        src, side, out = (self.dir / n for n in ('model.glb','side.json','out.json'))
        glb(src, 'two')
        self.assertIn('armature', invoke('list', src, success=False))
        glb(src, 'cubic')
        self.assertIn('CUBICSPLINE', invoke('list', src, success=False))
        glb(src)
        rig = json.loads(invoke('list', src))['armatures'][0]['name']
        side.write_text(json.dumps(dict(armature=rig, clip='Sweep', hz=30, active=[0,.5],
                                        parts=[dict(id='a', bone='Missing', radius=.1)])))
        self.assertIn('未知骨骼', invoke('extract', src, '--map', side, '--out', out, success=False))
        self.assertFalse(out.exists())
        mapping = json.loads(side.read_text())
        mapping['parts'][0].update(bone='Tip', offset=[0, 2000000, 0])
        side.write_text(json.dumps(mapping))
        self.assertIn('坐标范围', invoke('extract', src, '--map', side, '--out', out, success=False))
        self.assertFalse(out.exists())
        mapping['hz'] = 241
        side.write_text(json.dumps(mapping))
        self.assertIn('1..240', invoke('extract', src, '--map', side, '--out', out, success=False))
        self.assertFalse(out.exists())
        old = side.read_bytes()
        invoke('extract', src, '--map', side, '--out', side, success=False)
        self.assertEqual(side.read_bytes(), old)


class ContractTests(unittest.TestCase):
    def test_load_boundaries(self):
        def sample(duration=1, hz=1, count=1, radius=1, active=None):
            return validate_map(dict(armature='Rig', clip='A', hz=hz,
                                     parts=[dict(id=str(i), bone='B', radius=radius) for i in range(count)],
                                     active=[0,duration] if active is None else active), 'Rig', {'B'},
                                {'A': dict(rigBound=True, bounds=(0,duration))})[1]
        self.assertEqual(sample(hz=1), [0,1])
        self.assertEqual(len(sample(hz=240,count=512,radius=10000)), 241)
        self.assertEqual(len(sample(duration=99999)), 100000)
        for kw in [dict(hz=0), dict(hz=241), dict(count=0), dict(count=513), dict(duration=0),
                   dict(duration=100000), dict(radius=0), dict(radius=10000.001),
                   dict(active=[-.01,1]), dict(active=[.5,.5]), dict(active=[.8,.7]), dict(active=[0,1.00000001])]:
            with self.subTest(kw=kw), self.assertRaises(ValueError):
                sample(**kw)
        for duration in (1e-10, .625, 1, 1.0000000001):
            times = frame_times(duration, 8)
            self.assertTrue(times[0] == 0 and times[-1] == duration and len(times) >= 2)
            self.assertTrue(all(b > a for a,b in zip(times, times[1:])))
        check_position((1e6, -1e6, 0))
        for v in (1e6+.001, -1e6-.001, float('nan'), float('inf')):
            with self.assertRaises(ValueError):
                check_position([0,v,0])
        # 用真实稀疏文件测试字节边界，不生产 64 MiB 模型或把它载入内存。
        with tempfile.TemporaryDirectory(prefix='battleasset-size-') as tmp:
            p = Path(tmp) / 'boundary.json'
            with p.open('wb') as f:
                f.truncate(64 << 20)
                check_size(p)
                f.truncate((64 << 20) + 1)
                with self.assertRaises(ValueError):
                    check_size(p)


    def test_relative_blender_path(self):
        # 子进程在临时目录里启动；--blender 给的相对路径要按调用目录解析，BLENDER_BIN 同理。
        # 用一个把固定结果写到最后一个参数的替身，不需要真 Blender。
        with tempfile.TemporaryDirectory(prefix='battleasset-rel-') as tmp:
            tmp = Path(tmp)
            (tmp / 'bin').mkdir()
            fake = tmp / 'bin' / 'blender'
            fake.write_text('#!/bin/sh\nfor last; do :; done\nprintf listed > "$last"\n')
            fake.chmod(0o755)
            source = tmp / 'model.glb'
            source.write_bytes(b'glTF')
            for env in (None, './bin/blender'):
                args = ['list', 'model.glb'] if env else ['--blender', './bin/blender', 'list', 'model.glb']
                environ = dict(os.environ)
                environ.pop('BLENDER_BIN', None)
                if env:
                    environ['BLENDER_BIN'] = env
                with self.subTest(env=env):
                    run = subprocess.run(CLI + args, cwd=tmp, env=environ, capture_output=True, text=True)
                    self.assertEqual((run.returncode, run.stdout), (0, 'listed'), run.stderr)


if __name__ == '__main__':
    unittest.main(verbosity=2)
