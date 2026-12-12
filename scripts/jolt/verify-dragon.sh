#!/usr/bin/env bash
# Re-extract the untouched FBX, check real native contacts, and optionally run the Unity client.
# Arguments: existing/new dedicated out-of-tree Jolt SDK directory; NEW results directory; [--unity|--play].
set -euo pipefail
if [[ $# -lt 2 || $# -gt 3 || (${3:-} != '' && ${3:-} != '--unity' && ${3:-} != '--play') ]]; then
  echo 'usage: bash scripts/jolt/verify-dragon.sh SDK_WORKDIR NEW_RESULTS [--unity|--play]' >&2; exit 2
fi
repo=$(cd "$(dirname "$0")/../.." && pwd -P)
sdk=$(python3 -c 'import os,sys; print(os.path.realpath(sys.argv[1]))' "$1")
out=$(python3 -c 'import os,sys; print(os.path.realpath(sys.argv[1]))' "$2")
[[ ! -e "$out" && ! -L "$out" ]] || { echo 'Results path already exists; choose a new directory.' >&2; exit 2; }
mkdir -p "$(dirname "$out")"; mkdir "$out"; cd "$repo"
export GOWORK=off PYTHONDONTWRITEBYTECODE=1
asset="$repo/scripts/jolt/testdata/dragon"
bash scripts/jolt/build-native.sh "$sdk" >"$out/native.log" 2>&1 || { tail -40 "$out/native.log" >&2; exit 1; }
source "$sdk/env.sh"
python3 tools/battleasset/cli.py extract "$asset/Dragon@TailSweep.fbx" --map "$asset/extract.fbx.json" --out "$out/clip.json" 2>"$out/extract.log" || { tail -40 "$out/extract.log" >&2; exit 1; }
go run -tags=jolt ./scripts/jolt/dragon-drill -clip "$out/clip.json" -scene "$asset/encounter.json" -trace "$out/trace.jsonl" >"$out/drill.json" || { cat "$out/drill.json" >&2; exit 1; }
echo "Native dragon drill passed: $out/drill.json"
if [[ ${3:-} == '--unity' || ${3:-} == '--play' ]]; then
  # No dependency on a pre-existing game or a fixed, possibly occupied port. Stop ONLY our child.
  go build -tags=jolt -o "$out/dungeon-host" ./scripts/jolt/dungeon-host
  export DUNGEON_UNITY_PROJECT="$out/Unity" DUNGEON_FBX="$asset/Dragon.fbx" DUNGEON_ANIM_FBX="$asset/Dragon@TailSweep.fbx" DUNGEON_PACKAGE="$out/clip.json" DUNGEON_MAP="$asset/extract.fbx.json" DUNGEON_TEXTURE_DIR="$asset/red" DUNGEON_UNITY_CLIP=TailSweep
  viewer="$repo/client/dungeon-viewer/viewer.sh"
  bash "$viewer" prepare
  scene="$asset/encounter.json"
  # The single-swipe reference fixture is not guaranteed cover on subsequent recovery/attack cycles.
  if [[ ${3:-} == '--play' ]]; then scene="$asset/encounter.play.json"; fi
  "$out/dungeon-host" -clip "$out/clip.json" -scene "$scene" -listen 127.0.0.1:0 >"$out/host.log" 2>&1 &
  pid=$!
  cleanup(){ if kill -0 "$pid" 2>/dev/null; then kill -TERM "$pid" 2>/dev/null || true; fi; wait "$pid" 2>/dev/null || true; }
  trap cleanup EXIT; trap 'exit 130' INT; trap 'exit 143' TERM
  url=''; for ((i=0;i<100;i++)); do
    url=$(awk '$1=="dungeon-host" && $2 ~ /^http:\/\/127\.0\.0\.1:[0-9]+$/ {print $2;exit}' "$out/host.log")
    [[ -z "$url" ]] || break; kill -0 "$pid" 2>/dev/null || break; sleep 0.1
  done
  [[ -n "$url" ]] || { cat "$out/host.log" >&2; exit 1; }
  if [[ ${3:-} == '--play' ]]; then
    echo "Joining live dungeon at $url; close this Unity Editor to stop its local host."
    bash "$viewer" play "$url"
  else
    bash "$viewer" smoke "$url"
    echo "Unity smoke completed: $out/Unity/smoke.log"
  fi
fi
