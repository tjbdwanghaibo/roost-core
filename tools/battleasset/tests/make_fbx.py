"""在空场景建立真实厘米单位的两骨蒙皮、烘焙动作，直接导出 FBX，从不保存 blend。"""
import math
import sys
from pathlib import Path
import bpy

out = Path(sys.argv[sys.argv.index('--') + 1])
bpy.ops.wm.read_factory_settings(use_empty=True)
scene = bpy.context.scene
scene.unit_settings.system, scene.unit_settings.scale_length = 'METRIC', 0.01
scene.render.fps, scene.render.fps_base = 24, 1.001
scene.frame_start, scene.frame_end = 7, 31
rig = bpy.data.objects.new('Rig', bpy.data.armatures.new('Bones'))
scene.collection.objects.link(rig)
bpy.context.view_layer.objects.active = rig
rig.select_set(True)
bpy.ops.object.mode_set(mode='EDIT')
a = rig.data.edit_bones.new('Root')
a.head, a.tail = (0, 0, 0), (0, 100, 0)
b = rig.data.edit_bones.new('Tip')
b.parent, b.head, b.tail = a, (0, 100, 0), (0, 140, 0)
bpy.ops.object.mode_set(mode='OBJECT')
geo = bpy.data.meshes.new('Triangle')
geo.from_pydata([(0, 99, 0), (1, 99, 0), (0, 100, 1)], [], [(0, 1, 2)])
mesh = bpy.data.objects.new('Skin', geo)
scene.collection.objects.link(mesh)
mesh.parent = rig
mesh.vertex_groups.new(name='Tip').add([0, 1, 2], 1.0, 'REPLACE')
mesh.modifiers.new('Bind', 'ARMATURE').object = rig
rig.location, rig.rotation_euler.z, rig.scale = (100, 200, 300), math.pi/2, (2, 2, 2)
pb = rig.pose.bones['Root']
pb.rotation_mode = 'XYZ'
for fr, x, turn in [(7, 0, 0), (31, 50, math.pi/2)]:
    pb.location.x, pb.rotation_euler.z = x, turn
    pb.keyframe_insert('location', frame=fr)
    pb.keyframe_insert('rotation_euler', frame=fr)
action = rig.animation_data.action
action.name = 'Sweep'
for fc in action.layers[0].strips[0].channelbags[0].fcurves:
    for k in fc.keyframe_points:
        k.interpolation = 'LINEAR'
scene.frame_set(7)
options = dict(object_types={'ARMATURE', 'MESH'}, add_leaf_bones=False,
               apply_unit_scale=True, apply_scale_options='FBX_SCALE_ALL', bake_anim=True,
               bake_anim_use_nla_strips=False, bake_anim_step=1, bake_anim_simplify_factor=0,
               check_existing=False)

# Blender 的导出器只写单层。生成反例时在编码前向同一 stack 挂第二个真实 layer；
# 原夹具已写完，不在原文件上 patch 字节，不改导入器。
from io_scene_fbx import encode_bin
import struct
import copy
save = encode_bin.write


def save_with_negative(filename, root, version):
    save(filename, copy.deepcopy(root), version)
    children = {e.id: e for e in root.elems}
    objects = children[b'Objects']
    stack = next(e for e in objects.elems if e.id == b'AnimationStack')
    uid = 2**62
    layer = encode_bin.FBXElem(b'AnimationLayer')
    layer.add_int64(uid)
    layer.add_string(b'Second\x00\x01AnimLayer')
    layer.add_string(b'')
    objects.elems.append(layer)
    link = encode_bin.FBXElem(b'C')
    link.add_string(b'OO')
    link.add_int64(uid)
    link.add_int64(struct.unpack('<q', stack.props[0])[0])
    children[b'Connections'].elems.append(link)
    save(str(out.with_name('layered.fbx')), root, version)


encode_bin.write = save_with_negative
try:
    bpy.ops.export_scene.fbx(filepath=str(out), bake_anim_use_all_actions=False, **options)
finally:
    encode_bin.write = save

# 单独动作文件只含骨架，不改/不合并基础 mesh；文件名与 take 名故意不同。
bpy.ops.export_scene.fbx(filepath=str(out.with_name('Rig@Sweep.fbx')), bake_anim_use_all_actions=False,
                         **dict(options, object_types={'ARMATURE'}))

# 再造两个不同的 stack，第二个只有常值键，检查不靠 FCurve 运动幅度猜归属。
action.use_fake_user = True
rig.animation_data.action = None
pb.location.x, pb.rotation_euler.z = 25, 0
for frame in (7, 31):
    pb.keyframe_insert('location', frame=frame)
    pb.keyframe_insert('rotation_euler', frame=frame)
rig.animation_data.action.name = 'Hold'
bpy.ops.export_scene.fbx(filepath=str(out.with_name('takes.fbx')), bake_anim_use_all_actions=True, **options)
