#!/bin/sh
# 本机配对对照：默认构图与 Config.DirectSiegeCommit，同一个驱动二进制，只差 -direct。
# 整场约 6 分钟，串行；期间不要并行跑别的测量。不是目标机验收。
# 用法（仓库根目录）：sh scripts/perf/worldtbs/local.sh <尚不存在的输出目录> [组数，默认 12] ['name=path [flags]' 额外对照对象 ...]
set -eu
[ $# -ge 1 ] && [ ! -e "$1" ] || { echo "usage: local.sh <new directory> [groups] [extra arms...]" >&2; exit 2; }
root=$(cd "$(dirname "$0")/../../.." && pwd)
mkdir -p "$1/bin"
r=$(cd "$1" && pwd)
groups=${2:-12}
if [ $# -ge 2 ]; then shift 2; else shift 1; fi
cd "$root"
export GOWORK=off GOFLAGS=
for tool in soak ab sweep; do
	go build -tags worldtbsperf -trimpath -buildvcs=false -o "$r/bin/$tool" "./scripts/perf/worldtbs/$tool"
done
n=$#
set -- "$@" -arm "default=$r/bin/soak" -arm "direct=$r/bin/soak -direct"
while [ "$n" -gt 0 ]; do # 额外对照对象排在两种构图之后
	extra=$1
	shift
	set -- "$@" -arm "$extra"
	n=$((n - 1))
done
{
	go version
	git rev-parse --short=12 HEAD 2>/dev/null || true
	uname -srm
	sysctl -n machdep.cpu.brand_string hw.ncpu 2>/dev/null || nproc
	uptime
} > "$r/host.txt"
# 两种构图对同一输入的完整有序回执摘要必须相同（驱动把摘要写到 stderr）。
GOMAXPROCS=2 "$r/bin/soak" -scene=mixed -epochs=1 -rounds=8 >/dev/null 2>"$r/proof-default.txt"
GOMAXPROCS=2 "$r/bin/soak" -scene=mixed -epochs=1 -rounds=8 -direct >/dev/null 2>"$r/proof-direct.txt"
cmp "$r/proof-default.txt" "$r/proof-direct.txt"

# 1. 延迟与吞吐：三个场景 × 两种计算 worker。
for scene in after mixed far; do
	for c in 1 2; do
		echo "### $scene C=$c"
		"$r/bin/ab" "$@" -scene "$scene" -c "$c" -pairs "$groups" -out "$r/ab.jsonl"
	done
done > "$r/ab.txt"
# 2. after 场景：进程加 64 MB 不含指针的常驻内存，堆目标远大于单轮垃圾时差值是否还在。
for c in 1 2; do
	echo "### after C=$c ballast=64MB"
	"$r/bin/ab" "$@" -scene after -c "$c" -pairs "$groups" -extra "-ballast-mb=64" -out "$r/ab-ballast.jsonl"
done > "$r/ab-ballast.txt"
# 3. after 场景：远区请求撞上 GC 标记的占比，延迟 0（城战一结束就发）和空闲 100 µs、600 µs 之后。
"$r/bin/sweep" "$@" -gc -c 1,2 -delays 0,100,600 -pairs "$groups" -out "$r/sweep-gc.jsonl" > "$r/sweep-gc.txt" 2>/dev/null
uptime >> "$r/host.txt"
gzip -9 "$r/ab.jsonl" "$r/ab-ballast.jsonl" "$r/sweep-gc.jsonl"
rm -rf "$r/bin"
(cd "$r" && shasum -a 256 *.gz *.txt > SHA256.txt)
echo "done: $r"
