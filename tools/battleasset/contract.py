"""v1 输出边界，对应 gameplay/battleasset.Load；不依赖 Blender。"""
import math


def need(ok, message):
    if not ok:
        raise ValueError(message)


def validate_map(cfg, rig_name, bones, info):
    need(isinstance(cfg, dict) and set(cfg) == {'armature', 'clip', 'hz', 'parts', 'active'}, 'sidecar 字段不匹配')
    need(cfg['armature'] == rig_name, f'未找到 armature：{cfg["armature"]}，实际 {rig_name}')
    clip = cfg['clip']
    need(isinstance(clip, str) and clip.strip() and clip in info and info[clip]['rigBound'],
         f'未知或未绑定骨架/祖先的 clip：{clip}')
    hz = cfg['hz']
    need(type(hz) is int and 1 <= hz <= 240, 'hz 必须是 1..240 整数')

    def number(v):
        return type(v) in (int, float) and math.isfinite(v)

    def vector(v, n):
        return isinstance(v, list) and len(v) == n and all(number(x) for x in v)

    parts = cfg['parts']
    need(isinstance(parts, list) and 1 <= len(parts) <= 512, 'parts 需要 1..512 项')
    seen = set()
    for p in parts:
        need(isinstance(p, dict) and {'id', 'bone', 'radius'} <= p.keys() <= {'id', 'bone', 'radius', 'offset'},
             'part 字段不匹配')
        need(isinstance(p['id'], str) and p['id'].strip() and p['id'] not in seen, '重复或空 part id')
        seen.add(p['id'])
        need(isinstance(p['bone'], str) and p['bone'].strip() and p['bone'] in bones, f'未知骨骼：{p["bone"]}')
        need(number(p['radius']) and 0 < p['radius'] <= 10000, 'radius 需在 (0,10000] 米内')
        need(vector(p.setdefault('offset', [0, 0, 0]), 3), 'offset 需为有限三维数值')
    begin, end = info[clip]['bounds']
    duration = end - begin
    need(duration > 0, '单时刻动作没有可用窗口；不伪造第二帧。带时长的静止动作受支持')
    active = cfg['active']
    need(vector(active, 2) and 0 <= active[0] < active[1] <= duration, 'active 需要片段内的正时长窗口')
    times = frame_times(duration, hz)
    need(len(times) * len(parts) <= 2_000_000, '包超过 200 万个 pose 的离线内存上限')
    return begin, times


def frame_times(duration, hz):
    # 最后一帧明确写出；纳秒级舍入只用于防止在网格终点重复发一帧。
    count = math.ceil(duration * hz)
    need(count <= 100000, '超过 v1 消费端 100000 帧上限')
    times = [0.0] + [i / hz for i in range(1, count) if i / hz < duration - 1e-9] + [duration]
    need(2 <= len(times) <= 100000 and all(b > a for a, b in zip(times, times[1:])), 'v1 帧数或时间无效')
    return times


def check_position(p):
    need(len(p) == 3 and all(math.isfinite(x) and abs(x) <= 1e6 for x in p), '球心非有限或超出 v1 坐标范围')


def check_size(path):
    need(path.stat().st_size <= (64 << 20), '超过 v1 包 64 MiB 上限；请降低采样率或减少代理')
