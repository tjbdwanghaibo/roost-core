"""Blender 5.2 内部入口。cli.py 管理进程、临时目录及发布；不保存 .blend。"""
import bisect
import hashlib
import json
import math
from pathlib import Path
import sys

import bpy
import numpy as np
from mathutils import Matrix, Quaternion, Vector

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from contract import check_position, check_size, need, validate_map
from source_info import read_fbx, read_glb, rest_glb, unique_dict

# 把 Blender 世界坐标 (x,y,z) 转到右手 Y-up (x,z,-y)。局部骨轴保持导入器的轴。
TO_Y = Matrix(((1, 0, 0, 0), (0, 0, 1, 0), (0, -1, 0, 0), (0, 0, 0, 1)))
TRS = ('location', 'rotation_euler', 'rotation_quaternion', 'rotation_axis_angle', 'scale')


def import_scene(path, anim=True):
    bpy.ops.wm.read_factory_settings(use_empty=True)
    bpy.context.preferences.filepaths.save_version = 0
    scene = bpy.context.scene
    scene.unit_settings.system = 'METRIC'
    scene.unit_settings.scale_length = 1
    scene.render.fps, scene.render.fps_base = 24, 1
    if path.suffix.lower() == '.fbx':
        result = bpy.ops.import_scene.fbx(filepath=str(path), use_anim=anim, anim_offset=0,
                                          global_scale=1, use_image_search=False, use_prepost_rot=True,
                                          automatic_bone_orientation=False, bake_space_transform=False)
    else:
        result = bpy.ops.import_scene.gltf(filepath=str(path), bone_heuristic='BLENDER')
    need(result == {'FINISHED'}, 'Blender 导入失败')
    rigs = [o for o in scene.objects if o.type == 'ARMATURE']
    need(len(rigs) == 1, f'v1 需要一个 armature，实际 {[o.name for o in rigs]}')
    need(len(rigs[0].pose.bones), 'armature 没有骨骼')
    return scene, rigs[0]


def transform_owners(scene, rig):
    for obj in scene.objects:
        yield (obj.name, None), obj
    for pb in rig.pose.bones:
        yield (rig.name, pb.name), pb


def baseline(scene, rig):
    return {k: (o.rotation_mode, {p: tuple(getattr(o, p)) for p in TRS})
            for k, o in transform_owners(scene, rig)}


def channelbag(action, slot):
    need(slot and len(action.layers) == 1 and len(action.layers[0].strips) == 1,
         f'不支持多层/未指定 slot 的 action：{action.name}')
    strip = action.layers[0].strips[0]
    need(strip.type == 'KEYFRAME', f'不是 keyframe strip：{action.name}')
    bag = strip.channelbag(slot)
    need(bag and len(bag.fcurves), f'空 slot：{action.name}/{slot.identifier}')
    return bag


def bindings(scene, rig, info, fbx):
    bound = {clip: [] for clip in info}
    if fbx:
        # FBX 导入器把同一个 stack 的每个对象拆成 action，只有首个 action 直接绑定。
        # 必须以（对象 + 源 stack + 唯一层）完整命中；不按骨名或模糊前后缀猜测。
        candidates = {}
        for o in scene.objects:
            for name, meta in info.items():
                candidates.setdefault(f"{o.name}|{meta['suffix']}", []).append((name, o))
        for a in bpy.data.actions:
            hits = candidates.get(a.name, [])
            need(len(hits) == 1 and len(a.slots) == 1 and a.slots[0].target_id_type == 'OBJECT',
                 f'FBX action 的对象/stack 归属不明确或非 TRS：{a.name}')
            name, obj = hits[0]
            bound[name].append((obj, a, a.slots[0]))
    else:
        for obj in scene.objects:
            ad = obj.animation_data
            for track in ad.nla_tracks if ad else ():
                need(track.mute and len(track.strips) == 1 and track.strips[0].type == 'CLIP',
                     f'不支持需要混合的 NLA：{obj.name}/{track.name}')
                st = track.strips[0]
                need(track.name in bound and st.action, f'找不到源 clip 绑定：{track.name}')
                bound[track.name].append((obj, st.action, st.action_slot))
    parents, obj = set(), rig
    while obj:
        parents.add(obj.name)
        obj = obj.parent
    for clip, items in bound.items():
        need(items and len({o.name for o, _, _ in items}) == len(items), f'{clip} 绑定为空或重复')
        info[clip]['rigBound'] = any(o.name in parents for o, _, _ in items)
        ranges = []
        for obj, a, slot in items:
            for fc in channelbag(a, slot).fcurves:
                path = fc.data_path
                need(path.rsplit('.', 1)[-1] in TRS and len(fc.keyframe_points) and fc.is_valid,
                     f'{a.name} 有非 TRS/空/无效 FCurve：{path}')
                val = obj.path_resolve(path)
                need(0 <= fc.array_index < len(val), f'FCurve 绑定无效：{obj.name}/{path}')
                ranges.extend(fc.range())
        if info[clip]['bounds'] is None:
            fps = scene.render.fps
            info[clip]['bounds'] = (min(ranges) / fps, max(ranges) / fps)
    return bound


def restore_and_bind(scene, rig, rest, selected):
    for obj in scene.objects:
        ad = obj.animation_data
        if ad:
            need(not ad.drivers, '不支持 drivers')
            ad.use_nla = False
            ad.action = None
    owners = dict(transform_owners(scene, rig))
    need(rest.keys() == owners.keys(), '无动画基准与动作导入的节点集合不同')
    for key, obj in owners.items():
        mode, props = rest[key]
        obj.rotation_mode = mode
        for p, v in props.items():
            setattr(obj, p, v)
    for obj, action, slot in selected:
        ad = obj.animation_data_create()
        ad.action = action
        ad.action_slot = slot
        need(ad.action == action and ad.action_slot == slot, f'slot 未绑定：{obj.name}')
    bpy.context.view_layer.update()


def rotation_samplers(items):
    # glTF LINEAR 对旋转是 SLERP，不是四个分量分别线性。仍以导入后已转轴的
    # FCurve 键为来源，按同一真实子帧设置局部 Q，再由依赖图处理父链及其余 TRS。
    result = []
    for obj, a, slot in items:
        groups = {}
        for fc in channelbag(a, slot).fcurves:
            if fc.data_path.rsplit('.', 1)[-1] == 'rotation_quaternion':
                groups.setdefault(fc.data_path, {})[fc.array_index] = fc
        for path, group in groups.items():
            need(set(group) == set(range(4)), f'GLB 四元数缺少通道：{path}')
            keys = [k.co.x for k in group[0].keyframe_points]
            modes = [k.interpolation for k in group[0].keyframe_points]
            for fc in group.values():
                need([k.co.x for k in fc.keyframe_points] == keys and
                     [k.interpolation for k in fc.keyframe_points] == modes, f'四元数键不对齐：{path}')
                fc.mute = True
            quats = [Quaternion(tuple(group[j].keyframe_points[i].co.y for j in range(4))).normalized()
                     for i in range(len(keys))]
            owner = obj if path == 'rotation_quaternion' else obj.path_resolve(path.rsplit('.', 1)[0])
            result.append((owner, keys, modes, quats))
    return result


def bone_pose(mat, offset, prev):
    # 正尺度（含非均匀）完整传入球心；极分解从仿射基提取最近的正交旋转。
    basis = np.array(mat, dtype=float)
    need(np.isfinite(basis).all(), '姿态矩阵包含非有限数')
    u, s, vh = np.linalg.svd(basis[:3, :3])
    r = u @ vh
    need(s[-1] > s[0] * 1e-10 and np.linalg.det(r) > 0, '奇异/镜像骨坐标系不能表示为 v1 旋转')
    q = Matrix(r.tolist()).to_quaternion().normalized()
    if prev is not None and q.dot(prev) < 0:
        q.negate()
    p = list(mat @ offset)
    check_position(p)
    return {'p': p, 'q': [q.x, q.y, q.z, q.w]}, q


def extract(cfg, scene, rig, info, bound, rest, fbx, sha):
    begin, times = validate_map(cfg, rig.name, rig.pose.bones, info)
    clip, hz, parts = cfg['clip'], cfg['hz'], cfg['parts']
    selected = bound[clip]
    restore_and_bind(scene, rig, rest, selected)
    rot = [] if fbx else rotation_samplers(selected)
    dg = bpy.context.evaluated_depsgraph_get()
    offsets = [Vector(p['offset']) for p in parts]
    frames, previous = [], [None] * len(parts)
    # Blender 5.2 FBX loader 以整数 render.fps 将源 KTime 秒映射到 FCurve 帧；
    # 不是按播放 UI 的 fps_base 再换算。GLB 在我们设定的 24/1 下导入。
    for t in times:
        frame = (begin + t) * scene.render.fps
        need(-1048574 <= frame <= 1048574, '动作超出 Blender frame_set 范围')
        curve_frame = float(np.float32(frame))  # 与 Blender FCurve 的单精度键时刻一致（尤其是 STEP 终点）
        for owner, keys, modes, quats in rot:
            i = max(0, bisect.bisect_right(keys, curve_frame) - 1)
            q = quats[i]
            if i + 1 < len(keys) and curve_frame > keys[i] and modes[i] == 'LINEAR':
                q = q.slerp(quats[i + 1], (curve_frame - keys[i]) / (keys[i + 1] - keys[i]))
            owner.rotation_quaternion = q
        scene.frame_set(math.floor(frame), subframe=frame - math.floor(frame))
        evaluated = rig.evaluated_get(dg)
        world = TO_Y @ evaluated.matrix_world
        poses = []
        for i, part in enumerate(parts):
            m = world @ evaluated.pose.bones[part['bone']].matrix
            pose, previous[i] = bone_pose(m, offsets[i], previous[i])
            poses.append(pose)
        frames.append({'t': t, 'poses': poses})
    return {'version': 1, 'sourceSHA256': sha, 'clip': clip, 'hz': hz,
            'parts': [{k: p[k] for k in ('id', 'bone', 'radius')} for p in parts],
            'frames': frames, 'active': cfg['active']}


def main():
    need(bpy.app.version[:2] == (5, 2), '需要 Blender 5.2.x；其他 importer 版本未验证')
    cmd, src, *args = sys.argv[sys.argv.index('--') + 1:]
    path, dst = Path(src), Path(args[-1])
    fbx = path.suffix.lower() == '.fbx'
    if fbx:
        info = read_fbx(path)
    else:
        info, doc, tail = read_glb(path)
    if cmd == 'extract':
        cfg = json.loads(Path(args[0]).read_text('utf-8'), object_pairs_hook=unique_dict)
        rest_path = path
        if not fbx:
            rest_path = dst.parent / 'baseline.glb'
            rest_glb(path, rest_path, doc, tail)
        rest = baseline(*import_scene(rest_path, anim=False))
    scene, rig = import_scene(path)
    bound = bindings(scene, rig, info, fbx)
    with path.open('rb') as f:
        sha = hashlib.file_digest(f, 'sha256').hexdigest()
    if cmd == 'list':
        result = {'sourceSHA256': sha, 'armatures': [{'name': rig.name, 'bones': [
            {'name': b.name, 'parent': b.parent.name if b.parent else None} for b in rig.data.bones],
            'skinnedMeshes': [o.name for o in scene.objects if o.type == 'MESH' and any(
                m.type == 'ARMATURE' and m.object == rig for m in o.modifiers)]}],
            'clips': [{'name': n, 'duration': m['bounds'][1] - m['bounds'][0], 'rigBound': m['rigBound'],
                       'bindings': [{'object': o.name, 'action': a.name, 'slot': s.identifier}
                                    for o, a, s in bound[n]]} for n, m in info.items()]}
    else:
        result = extract(cfg, scene, rig, info, bound, rest, fbx, sha)
    with dst.open('x', encoding='utf-8') as f:
        json.dump(result, f, ensure_ascii=False, indent=2 if cmd == 'list' else None,
                  separators=None if cmd == 'list' else (',', ':'), allow_nan=False)
        f.write('\n')
    if cmd == 'extract':
        check_size(dst)


if __name__ == '__main__':
    main()
