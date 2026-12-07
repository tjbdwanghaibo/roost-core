#!/usr/bin/env bash
# Build the pinned MIT-licensed Jolt SDK and the cgo C ABI bridge out of tree.
# Usage: scripts/jolt/build-native.sh /absolute/path/to/workdir
# Then: source /absolute/path/to/workdir/env.sh && go test -count=1 -tags=jolt ./infra/physics/jolt
set -euo pipefail
repo=$(cd "$(dirname "$0")/../.." && pwd -P)
root=${1:-}
if [[ -z "$root" ]]; then echo 'Supply a dedicated build directory outside the repository.' >&2; exit 2; fi
mkdir -p "$root"; root=$(cd "$root" && pwd -P)
case "$root/" in "$repo/"*) echo 'Build directory must be outside the project.' >&2; exit 2;; esac
rev=0373ec0dd762e4bc2f6acdb08371ee84fa23c6db
src=$root/src
if [[ ! -e "$src" ]]; then
  git clone --single-branch --depth 1 --branch v5.3.0 https://github.com/jrouwe/JoltPhysics.git "$src"
fi
[[ -e "$src/.git" ]] || { echo 'Expected an existing SDK Git checkout at src/; refusing to fetch over it.' >&2; exit 1; }
[[ $(git -C "$src" rev-parse HEAD) == "$rev" ]] || { echo 'Unexpected Jolt revision; use a fresh workdir.' >&2; exit 1; }
[[ -z $(git -C "$src" status --porcelain --untracked-files=normal) ]] || { echo 'Jolt checkout is not clean.' >&2; exit 1; }
# No install step, no shared library or rpath. Disable optional x86 extensions for portability.
cmake -S "$repo/infra/physics/jolt/native" -B "$root/build" -G 'Unix Makefiles' \
  -DJOLT_SRC="$src" -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF \
  -DCPP_RTTI_ENABLED=ON -DCPP_EXCEPTIONS_ENABLED=ON -DENABLE_INSTALL=OFF \
  -DGENERATE_DEBUG_SYMBOLS=OFF -DINTERPROCEDURAL_OPTIMIZATION=OFF \
  -DENABLE_ALL_WARNINGS=OFF -DPROFILER_IN_DEBUG_AND_RELEASE=OFF \
  -DDEBUG_RENDERER_IN_DEBUG_AND_RELEASE=OFF -DENABLE_OBJECT_STREAM=OFF \
  -DUSE_AVX512=OFF -DUSE_AVX2=OFF -DUSE_AVX=OFF -DUSE_SSE4_2=OFF -DUSE_SSE4_1=OFF \
  -DUSE_LZCNT=OFF -DUSE_TZCNT=OFF -DUSE_F16C=OFF -DUSE_FMADD=OFF
cmake --build "$root/build" --target roost_jolt --parallel "${JOLT_BUILD_JOBS:-4}"
[[ -s "$root/build/lib/libJolt.a" && -s "$root/build/lib/libroost_jolt.a" ]]
cp "$src/LICENSE" "$root/Jolt-LICENSE.txt"
printf 'JoltPhysics v5.3.0\n%s\nMIT — see Jolt-LICENSE.txt\n' "$rev" > "$root/Jolt-REVISION.txt"
# Go does not track changes to externally linked archives. Include their digest
# in the cgo action key so rebuilt bridges cannot silently reuse stale binaries.
lib="$root/build/lib"
digest=$(cd "$lib" && cmake -E sha256sum libJolt.a libroost_jolt.a | awk '{printf "%s",$1}')
# %q safely quotes for Bash source; cgo's own flag parser needs a quoted -L argument.
printf 'export CGO_ENABLED=1\nexport CGO_LDFLAGS=%q\nexport CGO_CFLAGS=%q\n' \
  "\"-L$lib\"" "-O2 -g -DROOST_JOLT_BUILD_$digest=1" > "$root/env.sh"
printf 'Built MIT Jolt %s. In Bash: source %q\n' "$rev" "$root/env.sh"
