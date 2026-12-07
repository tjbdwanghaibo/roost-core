#!/usr/bin/env bash
# One private host, a kernel-assigned loopback port, a single live Editor run, then orderly shutdown.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); action=${1:-smoke}
case "$action" in smoke|capture|wire) ;; *) echo 'usage: with-host.sh smoke|capture|wire' >&2; exit 2;; esac
: "${DUNGEON_HOST:?set to an already-built native dungeon-host executable}"
s="$here/../../scripts/jolt/testdata/dragon"; project=${DUNGEON_UNITY_PROJECT:?Set DUNGEON_UNITY_PROJECT to an isolated project path}
"$here/viewer.sh" stage >/dev/null
log=$(mktemp "$project/native-host.XXXXXXXX"); "$DUNGEON_HOST" -clip "$s/TailSweep.battle.json" -scene "$s/encounter.json" -listen 127.0.0.1:0 >"$log" 2>&1 &
pid=$!; cleanup(){ kill -TERM "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; }; trap cleanup EXIT; trap 'exit 130' INT; trap 'exit 143' TERM HUP
url=''; for ((i=0;i<100;i++)); do url=$(sed -n 's/^dungeon-host \(http:\/\/127\.0\.0\.1:[0-9][0-9]*\) .*/\1/p' "$log" | head -1); [[ -z $url ]] || break; kill -0 "$pid" 2>/dev/null || break; sleep .05; done
if [[ -z $url ]]; then cat "$log" >&2; exit 1;fi
echo "Owned local host $url (pid $pid); Editor: $action"
"$here/viewer.sh" "$action" "$url"
