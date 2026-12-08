#!/usr/bin/env python3
"""离线骨骼代理提取器入口；普通 Python，无 pip 依赖。"""
import argparse
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--blender', default=os.environ.get('BLENDER_BIN', 'blender'),
                        help='Blender 5.2 可执行文件（默认 BLENDER_BIN 或 PATH 中的 blender）')
    commands = parser.add_subparsers(dest='command', required=True)
    ls = commands.add_parser('list', help='将 armature、bone、clip 和绑定 JSON 写到 stdout')
    ls.add_argument('source', type=Path)
    ex = commands.add_parser('extract', help='生成新的 v1 JSON，不覆盖现有文件')
    ex.add_argument('source', type=Path)
    ex.add_argument('--map', dest='mapping', required=True, type=Path)
    ex.add_argument('--out', required=True, type=Path)
    args = parser.parse_args()
    try:
        source = args.source.resolve(strict=True)
        if not source.is_file() or source.suffix.lower() not in ('.glb', '.fbx'):
            raise ValueError('需要一个 .glb 或 binary .fbx 文件')
        params = [args.command, str(source)]
        if args.command == 'extract':
            mapping = args.mapping.resolve(strict=True)
            out = args.out.absolute()
            if out.suffix.lower() != '.json' or os.path.lexists(out):
                raise ValueError('--out 必须是不存在的 .json 路径（不覆盖输入或旧包）')
            if not out.parent.is_dir():
                raise ValueError('--out 的父目录不存在')
            params.append(str(mapping))
        with tempfile.TemporaryDirectory(prefix='battleasset-') as tmp:
            result = Path(tmp) / 'result.json'
            script = Path(__file__).resolve().with_name('blender_extract.py')
            exe = shutil.which(args.blender)
            if not exe:
                raise ValueError('找不到 Blender 5.2；请安装后设置 BLENDER_BIN 或 --blender')
            # 子进程在临时目录里启动，相对路径要先按调用目录定成绝对路径。
            exe = os.path.abspath(exe)
            result_code = subprocess.run([exe, '--background', '--factory-startup', '--disable-autoexec',
                                          '--python-exit-code', '1', '--python', str(script), '--',
                                          *params, str(result)], stdout=sys.stderr, cwd=tmp).returncode
            if result_code != 0 or not result.is_file():
                raise ValueError('导入或提取失败（原因见上方 Blender 日志）；未写出包')
            if args.command == 'list':
                with result.open('rb') as f:
                    shutil.copyfileobj(f, sys.stdout.buffer)
            else:
                # 结果完整才写出，xb 同时防止并行覆盖和跟随已存在的符号链接。
                with out.open('xb') as dst:
                    try:
                        with result.open('rb') as src:
                            shutil.copyfileobj(src, dst)
                    except BaseException:
                        dst.close()
                        out.unlink()
                        raise
                print(out)
        return 0
    except (OSError, ValueError) as e:
        print('battleasset:', e, file=sys.stderr)
        return 1


if __name__ == '__main__':
    sys.exit(main())
