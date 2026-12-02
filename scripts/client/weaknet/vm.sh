#!/usr/bin/env bash
set -euo pipefail

# 只管理本任务的专属 profile；不会激活 Docker context，也不会操作 default。
profile=roost-dual-weaknet
repo_root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
case "${1:-}" in
  start)
    colima list
    colima start --profile "$profile" --activate=false --cpus 4 --memory 4 --disk 20 \
      --runtime containerd --vm-type vz --mount "$repo_root:w" --ssh-config=false \
      --binfmt=false --port-forwarder none
    colima ssh --profile "$profile" -- sudo sh -c \
      'printf "%s\n" roost-dual-weaknet > /etc/roost-dual-weaknet-profile'
    ;;
  status)
    colima status --profile "$profile"
    colima ssh --profile "$profile" -- sh -c \
      'uname -srm; getent ahostsv4 host.lima.internal; ip route; tc -V'
    ;;
  exec)
    shift
    exec colima ssh --profile "$profile" -- "$@"
    ;;
  netem)
    shift
    exec colima ssh --profile "$profile" -- sudo env \
      MAX_SECONDS="${MAX_SECONDS:-90}" BLACKHOLE_AFTER="${BLACKHOLE_AFTER:-2}" \
      QUEUE_PACKETS="${QUEUE_PACKETS:-1000}" RATE_MBIT="${RATE_MBIT:-20}" NETEM_SEED="${NETEM_SEED:-}" \
      PACKET_CAPTURE="${PACKET_CAPTURE:-0}" \
      bash "$repo_root/scripts/client/weaknet/netem.sh" "$@"
    ;;
  stop)
    # 必须由调用者明确要求，不在测试结束或失败时擅自停 VM。
    colima stop --profile "$profile"
    ;;
  *)
    echo "usage: $0 start|status|exec COMMAND...|netem COMMAND...|stop" >&2
    exit 2
    ;;
esac
