#!/usr/bin/env bash
# Copies only managed sources to an isolated project. No Hub/package installs or global configuration.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
project=${DUNGEON_UNITY_PROJECT:?Set DUNGEON_UNITY_PROJECT to the absolute path of an isolated, generated Unity project}
[[ $project = /* ]] || { echo 'DUNGEON_UNITY_PROJECT must be absolute' >&2; exit 2; }
unity=${UNITY_EDITOR:-/Applications/Unity/Hub/Editor/6000.3.12f1/Unity.app/Contents/MacOS/Unity}
cmd=${1:-prepare}; shift || true
case "$cmd" in stage|prepare|smoke|capture|wire|play|build) ;; *) echo 'usage: viewer.sh stage|prepare|smoke|capture|wire|play|build [http://127.0.0.1:port]' >&2; exit 2;; esac
if [[ -e "$project" && ! -f "$project/.roost-dungeon-viewer" ]]; then echo "Refusing unowned project: $project" >&2; exit 2; fi
if [[ -e "$project/Temp/UnityLockfile" ]] && lsof -t "$project/Temp/UnityLockfile" >/dev/null 2>&1; then echo "Project locked. Close its Editor before running this script: $project" >&2; exit 2; fi
a="$project/Assets/Dungeon"; r="$a/Resources"; mkdir -p "$a/Editor" "$r" "$project/ProjectSettings" "$project/Packages"
touch "$project/.roost-dungeon-viewer"
cp "$here"/*.cs "$a/"; cp "$here"/Editor/*.cs "$a/Editor/"; cp "$here"/*.shader "$r/"
printf '%s\n' 'm_EditorVersion: 6000.3.12f1' > "$project/ProjectSettings/ProjectVersion.txt"
printf '%s\n' '{"dependencies":{"com.unity.modules.imageconversion":"1.0.0","com.unity.modules.animation":"1.0.0","com.unity.modules.imgui":"1.0.0","com.unity.modules.jsonserialize":"1.0.0","com.unity.modules.physics":"1.0.0"}}' > "$project/Packages/manifest.json"
fixture="$here/../../scripts/jolt/testdata/dragon"
if [[ -z ${DUNGEON_FBX:-} && -f "$fixture/TailSweep.battle.json" && ${DUNGEON_NO_ASSET:-0} != 1 ]]; then
 DUNGEON_FBX="$fixture/Dragon.fbx"; DUNGEON_ANIM_FBX="$fixture/Dragon@TailSweep.fbx"; DUNGEON_PACKAGE="$fixture/TailSweep.battle.json"; DUNGEON_MAP="$fixture/extract.fbx.json"; DUNGEON_TEXTURE_DIR="$fixture/red"; DUNGEON_UNITY_CLIP=${DUNGEON_UNITY_CLIP:-TailSweep}
fi
if [[ -n ${DUNGEON_FBX:-} || -n ${DUNGEON_PACKAGE:-} || -n ${DUNGEON_MAP:-} ]]; then
  : "${DUNGEON_FBX:?supply FBX, package and mapping together}" "${DUNGEON_PACKAGE:?}" "${DUNGEON_MAP:?}"
  # Verify the raw animation source (not the base rig) in split-FBX mode.
  python3 - "$DUNGEON_FBX" "${DUNGEON_ANIM_FBX:-$DUNGEON_FBX}" "$DUNGEON_PACKAGE" "$DUNGEON_MAP" "$r" "${DUNGEON_UNITY_CLIP:-}" <<'PY'
import hashlib,json,shutil,sys
from pathlib import Path
fbx,src,pkg,mapping,dst=map(Path,sys.argv[1:6]); sha=lambda f:hashlib.sha256(f.read_bytes()).hexdigest()
p=json.loads(pkg.read_bytes()); m=json.loads(mapping.read_bytes()); assert fbx.suffix.lower()=='.fbx'; assert sha(src)==p['sourceSHA256'], 'source/package SHA256 mismatch'
assert m['clip']==p['clip'] and m['hz']==p['hz']; assert [{k:v for k,v in x.items() if k!='offset'} for x in m['parts']]==p['parts']
assert all(not any(x.get('offset',[])) for x in m['parts']), 'v1 viewer requires bone-origin markers (zero offsets); do not treat an offset proxy as the joint'
for f,n in [(fbx,'Dragon.fbx'),(pkg,'BattleClip.json')]: shutil.copyfile(f,dst/n)
motion='Dragon'
if src.resolve()!=fbx.resolve():
    assert src.suffix.lower()=='.fbx'; (dst/'Motion').mkdir(exist_ok=True); shutil.copyfile(src,dst/'Motion'/src.name); motion='Motion/'+src.stem
(dst/'SourceHashes.json').write_text(json.dumps({'source':sha(src),'mesh':sha(fbx),'unityClip':sys.argv[6] or p['clip'],'motionPath':motion}))
PY
else
  # A project is staged again and again. With no asset this time, drop what an earlier stage copied (and Unity's .meta
  # for it), or a no-asset comparison still loads the old dragon.
  for n in Dragon.fbx BattleClip.json SourceHashes.json Motion; do rm -rf "${r:?}/$n" "${r:?}/$n.meta"; done
fi
# Original diffuse maps for DragonBody and DragonWingMembrane.
for n in T_Dragon T_DragonWing T_Dragon_Normal T_DragonWing_Normal; do
 if [[ -n ${DUNGEON_TEXTURE_DIR:-} ]]; then cp "$DUNGEON_TEXTURE_DIR/$n.png" "$r/$n.png"; else rm -f "${r:?}/$n.png" "${r:?}/$n.png.meta"; fi
done
if [[ "$cmd" == stage ]]; then echo "$project"; exit; fi
[[ -x "$unity" ]] || { echo "Missing Unity: $unity" >&2; exit 2; }
url=${1:-${DUNGEON_URL:-http://127.0.0.1:7777}}
# Bee uses macOS domain sockets (104-byte paths). No temp alias, lock or write in the source package.
# Callers can supply their own short existing temporary directory. Nothing in it is removed by this script.
tmp=${DUNGEON_SHORT_TMP:-${TMPDIR:-/tmp}}; tmp=${tmp%/}
if [[ $tmp != /* || ! -d $tmp || ! -w $tmp ]] || (( $(LC_ALL=C printf %s "$tmp" | wc -c) > 62 )); then
 echo 'Set DUNGEON_SHORT_TMP to an existing short absolute temporary path, e.g. $(getconf DARWIN_USER_TEMP_DIR) on macOS.' >&2; exit 2
fi
export TMPDIR="$tmp/" TMP="$tmp/" TEMP="$tmp/"
common=(-projectPath "$project" -dungeonUrl "$url" -logFile "$project/$cmd.log")
case "$cmd" in
 prepare) exec "$unity" -batchmode -nographics -quit "${common[@]}" -executeMethod DungeonProject.Prepare;;
 capture) exec "$unity" -batchmode "${common[@]}" -dungeonMode capture -executeMethod DungeonProject.Smoke;;
 wire|smoke) exec "$unity" -batchmode -nographics "${common[@]}" -dungeonMode "$cmd" -executeMethod DungeonProject.Smoke;;
 play) exec "$unity" "${common[@]}" -executeMethod DungeonProject.Play;;
 build) exec "$unity" -batchmode -nographics -quit "${common[@]}" -executeMethod DungeonProject.Build;;
esac
