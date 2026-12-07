"""只读源元数据；在 Blender 内运行。避免把导入器丢失的层当成独立可播片段。"""
import json
import math
import shutil
import struct

from contract import need


def unique_dict(items):
    result = {}
    for key, value in items:
        need(key not in result, f'重复 JSON 键：{key}')
        result[key] = value
    return result


def read_glb(path):
    with path.open('rb') as f:
        magic, version, length = struct.unpack('<4sII', f.read(12))
        need((magic, version, length) == (b'glTF', 2, path.stat().st_size), '非完整 GLB v2')
        size, tag = struct.unpack('<I4s', f.read(8))
        need(tag == b'JSON' and size <= length - 20, '缺少 GLB JSON chunk')
        doc = json.loads(f.read(size), object_pairs_hook=unique_dict)
        tail = f.tell()
        size, tag = struct.unpack('<I4s', f.read(8))
        need(tag == b'BIN\0' and f.tell() + size == length, '需要内嵌的唯一 BIN chunk')
        buffers = doc.get('buffers', [])
        need(len(buffers) == 1 and 'uri' not in buffers[0] and size - 3 <= buffers[0]['byteLength'] <= size,
             '不支持 GLB 外部 buffer')
        need(all('uri' not in im or im['uri'].startswith('data:') for im in doc.get('images', [])),
             '不支持 GLB 外部图片')
        need(len(doc.get('scenes', [])) == 1, 'v1 只支持单一 GLB scene')
        # 读真实浮点数据，不信任 accessor.min/max 作为片段时长。
        def accessor(index, width):
            a = doc['accessors'][index]
            need(a['componentType'] == 5126 and a['type'] == {1: 'SCALAR', 3: 'VEC3', 4: 'VEC4'}[width]
                 and 'sparse' not in a and not a.get('normalized'), '动画仅支持非 sparse FLOAT accessor')
            v = doc['bufferViews'][a['bufferView']]
            count, offset = a['count'], a.get('byteOffset', 0)
            stride = v.get('byteStride', 4 * width)
            vstart = v.get('byteOffset', 0)
            need(v['buffer'] == 0 and count > 0 and 0 <= offset and 4 * width <= stride and vstart >= 0
                 and offset + (count - 1) * stride + 4 * width <= v['byteLength']
                 and vstart + v['byteLength'] <= buffers[0]['byteLength'], '动画 accessor 越界')
            f.seek(tail + 8 + vstart + offset)
            data = f.read((count - 1) * stride + 4 * width)
            row = struct.Struct('<' + 'f' * width)
            vals = [row.unpack_from(data, i * stride) for i in range(count)]
            need(all(math.isfinite(x) for vec in vals for x in vec), '非有限动画数据')
            return vals

        from io_scene_gltf2.blender.com.gltf2_blender_utils import find_unused_name
        clips = {}
        for i, a in enumerate(doc.get('animations', [])):
            name = find_unused_name(set(clips), a.get('name') or f'Anim_{i}')
            bounds, targets = [], set()
            for c in a['channels']:
                node, prop = c['target'].get('node'), c['target'].get('path')
                need(isinstance(node, int) and 0 <= node < len(doc['nodes']) and
                     prop in ('translation', 'rotation', 'scale'), 'v1 只支持节点/骨骼 TRS 动作')
                need((node, prop) not in targets, f'{name} 的动画通道重复')
                targets.add((node, prop))
                s = a['samplers'][c['sampler']]
                need(s.get('interpolation', 'LINEAR') in ('LINEAR', 'STEP'), 'GLB CUBICSPLINE 不由本版重建')
                keys = [v[0] for v in accessor(s['input'], 1)]
                vals = accessor(s['output'], 4 if prop == 'rotation' else 3)
                need(len(keys) == len(vals) and keys[0] >= 0 and all(b > a for a, b in zip(keys, keys[1:])),
                     'GLB 时间倒序、重复或数据长度不符')
                if prop == 'rotation':
                    need(all(abs(sum(x*x for x in q) - 1) < 0.001 for q in vals), 'GLB 非单位旋转四元数')
                bounds.extend((keys[0], keys[-1]))
            need(bounds, f'{name} 没有动作通道')
            clips[name] = {'bounds': (min(bounds), max(bounds))}
    return clips, doc, tail


def rest_glb(path, target, doc, tail):
    """只在私有临时目录去掉动画；重导来取得真正的未激活任何 action 的初始变换。"""
    data = {k: v for k, v in doc.items() if k != 'animations'}
    header = json.dumps(data, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
    header += b' ' * (-len(header) % 4)
    with path.open('rb') as src, target.open('xb') as dst:
        src.seek(tail)
        dst.write(struct.pack('<4sIII4s', b'glTF', 2, 20 + len(header) + path.stat().st_size - tail,
                              len(header), b'JSON'))
        dst.write(header)
        shutil.copyfileobj(src, dst)


def read_fbx(path):
    from io_scene_fbx import parse_fbx, import_fbx as imp
    root, version = parse_fbx.parse(str(path))
    child = imp.elem_find_first
    objects = child(root, b'Objects').elems
    stacks = {e.props[0]: e for e in objects if e.id == b'AnimationStack'}
    layers = {e.props[0]: e for e in objects if e.id == b'AnimationLayer'}
    links = [(e.props[1], e.props[2]) for e in child(root, b'Connections').elems if e.props[0] == b'OO']

    def props(e):
        p = child(e, b'Properties70')
        return {v.props[0]: v.props[-1] for v in p.elems if v.id == b'P'} if p else {}

    def attr(e, key, default):
        elem = child(e, key) if e else None
        return elem.props[0] if elem else default

    ktime = imp.FBX_KTIME_V8 if version >= 8000 else imp.FBX_KTIME_V7
    header = child(root, b'FBXHeaderExtension')
    if attr(header, b'FBXHeaderVersion', 0) >= 1004:
        tc = attr(child(header, b'OtherFlags'), b'TCDefinition', None)
        if tc is not None:
            need(tc in imp.FBX_TIMECODE_DEFINITION_TO_KTIME_PER_SECOND, '未知 FBX timecode 单位')
            ktime = imp.FBX_TIMECODE_DEFINITION_TO_KTIME_PER_SECOND[tc]
    for c in objects:
        if c.id == b'AnimationCurve':
            times, values = attr(c, b'KeyTime', ()), attr(c, b'KeyValueFloat', ())
            need(len(times) and len(times) == len(values) and all(times[i] > times[i-1] for i in range(1, len(times)))
                 and all(math.isfinite(v) for v in values), 'FBX 关键帧无效')
            flags = attr(c, b'KeyAttrFlags', ())
            need(len(times) == 1 or (flags and all((v & 14) == 4 for v in flags)),
                 'FBX 仅支持已烘焙/线性关键帧；不将未支持的插值默认为线性')
    clips = {}
    for uid, stack in stacks.items():
        name = imp.elem_name_ensure_class(stack, b'AnimStack')
        bound = [layers[a] for a, b in links if b == uid and a in layers]
        need(len(bound) == 1, f'不支持空/多层 FBX AnimationStack：{name} ({len(bound)} 层)')
        layer = bound[0]
        lp = props(layer)
        need(not lp.get(b'Mute', 0) and lp.get(b'Weight', 100) == 100, f'不支持静音或加权层：{name}')
        need(name and name not in clips, 'FBX stack 名称为空或重复')
        sp = props(stack)
        bounds = None
        if b'LocalStart' in sp or b'LocalStop' in sp:
            bounds = (sp.get(b'LocalStart', 0) / ktime, sp.get(b'LocalStop', 0) / ktime)
            need(bounds[1] >= bounds[0], 'FBX stack 时间范围倒序')
        lname = imp.elem_name_ensure_class(layer, b'AnimLayer')
        clips[name] = {'bounds': bounds, 'suffix': name if name == lname else f'{name}|{lname}'}
    return clips
