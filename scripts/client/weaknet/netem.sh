#!/usr/bin/env bash
set -euo pipefail

# 只在任务专属 Linux VM 操作固定 netns/veth；不触碰 SSH 所在网卡的 qdisc/default route。
namespace=roost-dual-client
host_dev=rdwn-host
client_dev=rdwn-client
client_ip=10.237.83.2
router_ip=10.237.83.1
subnet=10.237.83.0/30
state_dir=/run/roost-dual-weaknet
state_file=$state_dir/state
forward_chain=RDWN_FORWARD
nat_chain=RDWN_NAT
drop_pref=49150

fail() { echo "weaknet: $*" >&2; exit 1; }
[[ $(uname -s) == Linux && $EUID == 0 ]] || fail 'must run as root inside the isolated Linux VM'
[[ -f /etc/roost-dual-weaknet-profile ]] && \
  grep -qx roost-dual-weaknet /etc/roost-dual-weaknet-profile || fail 'dedicated VM marker is missing; run vm.sh start'

load_state() {
  [[ -f $state_file ]] || fail 'namespace not configured; use setup HOST_IPV4 DUAL_PORT [TCP_PORT]'
  # 本文件由 root 的 setup 用 declare -p 生成，不读取外部传入 shell 内容。
  source "$state_file"
}

# VM-local 目标走 INPUT/OUTPUT，不经过 FORWARD。两个方向都在接收端 veth
# ingress 丢包，避免 OUTPUT DROP 让 UDP send 返回 EPERM。clsact 与根 netem 并存。
local_target() { [[ $host_ip == "$router_ip" ]]; }
local_blackhole_on() {
  local kind=$1
  local up=(dst_ip "$host_ip") down=(src_ip "$host_ip")
  if [[ $kind == udp ]]; then
    up+=(ip_proto udp dst_port "$target_port")
    down+=(ip_proto udp src_port "$target_port")
  fi
  tc filter add dev "$host_dev" ingress protocol ip pref "$drop_pref" flower skip_hw "${up[@]}" action drop
  ip netns exec "$namespace" tc filter add dev "$client_dev" ingress protocol ip pref "$drop_pref" flower skip_hw "${down[@]}" action drop
}

# Mac 远端仍在既有转发点丢包；规则只匹配专属 veth 与目标。
blackhole_off() {
  if local_target; then
    if tc filter show dev "$host_dev" ingress | grep -q "pref $drop_pref"; then
      { date -Ins; tc -s filter show dev "$host_dev" ingress; ip netns exec "$namespace" tc -s filter show dev "$client_dev" ingress; } >> "$state_dir/faults.log"
    fi
    tc filter del dev "$host_dev" ingress protocol ip pref "$drop_pref" 2>/dev/null || true
    ip netns exec "$namespace" tc filter del dev "$client_dev" ingress protocol ip pref "$drop_pref" 2>/dev/null || true
    return
  fi
  if iptables -w -S "$forward_chain" | grep -q 'roost-.*-blackhole'; then
    { date -Ins; iptables -w -L "$forward_chain" -v -n -x; } >> "$state_dir/faults.log"
  fi
  iptables -w -D "$forward_chain" -i "$host_dev" -d "$host_ip" -m comment --comment roost-all-blackhole -j DROP 2>/dev/null || true
  iptables -w -D "$forward_chain" -o "$host_dev" -s "$host_ip" -m comment --comment roost-all-blackhole -j DROP 2>/dev/null || true
  iptables -w -D "$forward_chain" -i "$host_dev" -p udp -d "$host_ip" --dport "$target_port" -m comment --comment roost-udp-blackhole -j DROP 2>/dev/null || true
  iptables -w -D "$forward_chain" -o "$host_dev" -p udp -s "$host_ip" --sport "$target_port" -m comment --comment roost-udp-blackhole -j DROP 2>/dev/null || true
}
blackhole_on() {
  blackhole_off
  { echo "udp-blackhole-start"; date -Ins; } >> "$state_dir/faults.log"
  if local_target; then local_blackhole_on udp; return; fi
  iptables -w -I "$forward_chain" 1 -i "$host_dev" -p udp -d "$host_ip" --dport "$target_port" -m comment --comment roost-udp-blackhole -j DROP
  iptables -w -I "$forward_chain" 1 -o "$host_dev" -p udp -s "$host_ip" --sport "$target_port" -m comment --comment roost-udp-blackhole -j DROP
}
all_blackhole_on() {
  blackhole_off
  { echo "all-packet-blackhole-start"; date -Ins; } >> "$state_dir/faults.log"
  if local_target; then local_blackhole_on all; return; fi
  iptables -w -I "$forward_chain" 1 -i "$host_dev" -d "$host_ip" -m comment --comment roost-all-blackhole -j DROP
  iptables -w -I "$forward_chain" 1 -o "$host_dev" -s "$host_ip" -m comment --comment roost-all-blackhole -j DROP
}

cleanup() {
  [[ -f $state_file ]] || return 0
  load_state
  # 只终止本工具创建的 namespace 里的进程；不杀 VM/宿主的其他测试。
  local processes
  processes=$(ip netns pids "$namespace" 2>/dev/null || true)
  if [[ -n $processes ]]; then
    kill $processes 2>/dev/null || true
    sleep 0.2
    processes=$(ip netns pids "$namespace" 2>/dev/null || true)
    [[ -z $processes ]] || kill -KILL $processes 2>/dev/null || true
  fi
  iptables -w -D FORWARD -i "$host_dev" -j "$forward_chain" 2>/dev/null || true
  iptables -w -D FORWARD -o "$host_dev" -j "$forward_chain" 2>/dev/null || true
  iptables -w -t nat -D POSTROUTING -s "$subnet" -d "$host_ip" -j "$nat_chain" 2>/dev/null || true
  iptables -w -F "$forward_chain" 2>/dev/null || true
  iptables -w -X "$forward_chain" 2>/dev/null || true
  iptables -w -t nat -F "$nat_chain" 2>/dev/null || true
  iptables -w -t nat -X "$nat_chain" 2>/dev/null || true
  ip netns del "$namespace" 2>/dev/null || true
  ip link del "$host_dev" 2>/dev/null || true
  sysctl -q -w "net.ipv4.ip_forward=$previous_forwarding"
  rm -f "$state_file"
}

setup() {
  [[ $# == 2 || $# == 3 ]] || fail 'setup HOST_IPV4 DUAL_PORT [TCP_PORT]'
  host_ip=$1
  target_port=$2
  tcp_port=${3:-$2}
  python3 - "$host_ip" "$target_port" "$tcp_port" <<'PY'
import ipaddress, sys
ipaddress.IPv4Address(sys.argv[1])
for port in sys.argv[2:]:
    assert 0 < int(port) < 65536
PY
  [[ ! -e $state_file ]] || fail 'namespace already configured; cleanup first to change the target'
  ! ip netns list | grep -q "^$namespace\b" || fail 'namespace name already in use'
  ! ip link show "$host_dev" >/dev/null 2>&1 || fail 'veth name already in use'
  [[ -z $(ip route show exact "$subnet") ]] || fail 'test subnet already in use'
  ! iptables -w -S "$forward_chain" >/dev/null 2>&1 || fail 'filter chain already in use'
  ! iptables -w -t nat -S "$nat_chain" >/dev/null 2>&1 || fail 'NAT chain already in use'
  uplink=$(ip -j route get "$host_ip" | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["dev"])')
  previous_forwarding=$(sysctl -n net.ipv4.ip_forward)
  mkdir -p "$state_dir"
  declare -p host_ip target_port tcp_port uplink previous_forwarding | sed 's/^declare /declare -g /' > "$state_file"
  trap 'cleanup' ERR
  ip netns add "$namespace"
  ip link add "$host_dev" type veth peer name "$client_dev"
  ip link set "$host_dev" alias roost-dual-weaknet
  ip link set "$client_dev" netns "$namespace"
  ip addr add "$router_ip/30" dev "$host_dev"
  ip link set "$host_dev" up
  ip netns exec "$namespace" ip addr add "$client_ip/30" dev "$client_dev"
  ip netns exec "$namespace" ip link set "$client_dev" up
  ip netns exec "$namespace" ip link set lo up
  # 仅目标 Mac /32 路由，没有 namespace default route，更不改 VM default route。
  ip netns exec "$namespace" ip route add "$host_ip/32" via "$router_ip" dev "$client_dev"
  ethtool -K "$host_dev" tso off gso off gro off >/dev/null
  ip netns exec "$namespace" ethtool -K "$client_dev" tso off gso off gro off >/dev/null
  if local_target; then
    tc qdisc add dev "$host_dev" clsact
    ip netns exec "$namespace" tc qdisc add dev "$client_dev" clsact
  fi
  iptables -w -N "$forward_chain"
  iptables -w -A "$forward_chain" -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
  iptables -w -A "$forward_chain" -i "$host_dev" -d "$host_ip" -p tcp -m multiport --dports "$target_port,$tcp_port" -j ACCEPT
  iptables -w -A "$forward_chain" -i "$host_dev" -d "$host_ip" -p udp --dport "$target_port" -j ACCEPT
  iptables -w -A "$forward_chain" -j DROP
  iptables -w -I FORWARD 1 -i "$host_dev" -j "$forward_chain"
  iptables -w -I FORWARD 1 -o "$host_dev" -j "$forward_chain"
  iptables -w -t nat -N "$nat_chain"
  iptables -w -t nat -A "$nat_chain" -o "$uplink" -j MASQUERADE
  iptables -w -t nat -A POSTROUTING -s "$subnet" -d "$host_ip" -j "$nat_chain"
  sysctl -q -w net.ipv4.ip_forward=1
  trap - ERR
  shape baseline
  echo "namespace=$namespace target=$host_ip:$target_port uplink=$uplink"
}

shape() {
  local profile=${1:?profile required}
  local args=(limit "${QUEUE_PACKETS:-1000}")
  case "$profile" in
    baseline|blackhole1500|blackhole4000) ;;
    loss0|delay20) args+=(delay 20ms 5ms distribution normal rate "${RATE_MBIT:-20}mbit") ;;
    loss1) args+=(delay 20ms 5ms distribution normal loss random 1% rate "${RATE_MBIT:-20}mbit") ;;
    loss5) args+=(delay 20ms 5ms distribution normal loss random 5% rate "${RATE_MBIT:-20}mbit") ;;
    rate2|rate5|rate20) args+=(delay 20ms 5ms distribution normal rate "${profile#rate}mbit") ;;
    rate2-loss1|rate5-loss1|rate20-loss1)
      local speed=${profile#rate}; speed=${speed%-loss1}
      args+=(delay 20ms 5ms distribution normal loss random 1% rate "${speed}mbit") ;;
    *) fail "unknown profile: $profile" ;;
  esac
  # 旧 iproute2/kernel 不支持 seed 时明确记录，不把概率轨迹说成可重放。
  if [[ -n ${NETEM_SEED:-} ]]; then args+=(seed "$NETEM_SEED"); fi
  # 删除后重建：清掉上一档的延迟/限速和计数，不能依赖 replace 清除省略参数。
  tc qdisc del dev "$host_dev" root 2>/dev/null || true
  ip netns exec "$namespace" tc qdisc del dev "$client_dev" root 2>/dev/null || true
  tc qdisc add dev "$host_dev" root handle 1: netem "${args[@]}"
  ip netns exec "$namespace" tc qdisc add dev "$client_dev" root handle 1: netem "${args[@]}"
  printf '%s\n' "$profile" > "$state_dir/profile"
  blackhole_off
}

stats() {
  echo 'DOWNLINK: VM router -> client namespace'
  tc -s qdisc show dev "$host_dev"
  echo 'UPLINK: client namespace -> VM router'
  ip netns exec "$namespace" tc -s qdisc show dev "$client_dev"
  iptables -w -L "$forward_chain" -v -n -x
  if local_target; then
    echo 'LOCAL FAULT FILTERS: router ingress (uplink), then client ingress (downlink)'
    tc -s filter show dev "$host_dev" ingress
    ip netns exec "$namespace" tc -s filter show dev "$client_dev" ingress
  fi
  ip netns exec "$namespace" nstat -az
}

snapshot() {
  local destination=$1
  mkdir -p "$destination"
  tc -s -j qdisc show dev "$host_dev" > "$destination/downlink-qdisc.json"
  ip netns exec "$namespace" tc -s -j qdisc show dev "$client_dev" > "$destination/uplink-qdisc.json"
  ip netns exec "$namespace" cat /proc/net/snmp > "$destination/snmp.txt"
  ip netns exec "$namespace" cat /proc/net/netstat > "$destination/netstat.txt"
  iptables -w -L "$forward_chain" -v -n -x > "$destination/iptables.txt"
  if local_target; then
    tc -s -j filter show dev "$host_dev" ingress > "$destination/uplink-ingress-filters.json"
    ip netns exec "$namespace" tc -s -j filter show dev "$client_dev" ingress > "$destination/downlink-ingress-filters.json"
  fi
  [[ ! -f $state_dir/faults.log ]] || cp "$state_dir/faults.log" "$destination/faults.log"
}

run_client() {
  local output=${1:?output directory required} profile=${2:?profile required}
  shift 2
  [[ ${1:-} == -- ]] || fail 'run OUTPUT PROFILE -- COMMAND [ARGS...]'
  shift
  [[ $# -gt 0 ]] || fail 'client command missing'
  mkdir -p "$output"
  # 一个 VM 中串行测量；SSH 和故障控制进程在 namespace 外运行。
  exec 9> "$state_dir/run.lock"
  flock -n 9 || fail 'another weaknet measurement is active'
  shape "$profile"
  : > "$state_dir/faults.log"
  snapshot "$output/before"
  {
    uname -srm
    tc -V
    cat /etc/os-release
    ip route
    ip netns exec "$namespace" ip route
    ip netns exec "$namespace" sysctl net.ipv4.tcp_congestion_control
    echo "profile=$profile host=$host_ip:$target_port queue_packets=${QUEUE_PACKETS:-1000} seed=${NETEM_SEED:-unsupported-or-unset} rate_mbit=${RATE_MBIT:-20}"
    printf 'command='; printf '%q ' "$@"; printf '\n'
  } > "$output/environment.txt"
  local fault_pid='' sampler_pid='' status
  local capture_pids=()
  finish() {
    local pid
    for pid in "${capture_pids[@]}"; do kill -INT "$pid" 2>/dev/null || true; done
    for pid in "${capture_pids[@]}"; do wait "$pid" 2>/dev/null || true; done
    capture_pids=()
    [[ -z $fault_pid ]] || kill "$fault_pid" 2>/dev/null || true
    [[ -z $sampler_pid ]] || kill "$sampler_pid" 2>/dev/null || true
    [[ -z $fault_pid ]] || wait "$fault_pid" 2>/dev/null || true
    [[ -z $sampler_pid ]] || wait "$sampler_pid" 2>/dev/null || true
    blackhole_off
  }
  trap finish EXIT
  trap 'exit 130' INT TERM
  if [[ ${PACKET_CAPTURE:-0} == 1 ]]; then
    command -v tcpdump >/dev/null || fail 'packet capture requires tcpdump'
    # Local servers use the router veth; Mac servers enter through the VM uplink.
    # Capture only this case's TCP ports. The Mac uplink sees downstream packets
    # before netem; a local server's veth egress tap may run after qdisc drops.
    # Header-sized snapshots retain TCP options without full business payloads.
    local capture_dev=$uplink
    if local_target; then capture_dev=$host_dev; fi
    local filter="tcp and host $host_ip and (port $target_port or port $tcp_port)"
    tcpdump -Z root -n -U --immediate-mode -B 4096 -i "$capture_dev" -s 128 -w "$output/router.pcap" "$filter" 2> "$output/router-tcpdump.log" &
    capture_pids+=("$!")
    ip netns exec "$namespace" tcpdump -Z root -n -U --immediate-mode -B 4096 -i "$client_dev" -s 128 -w "$output/client.pcap" "$filter" 2> "$output/client-tcpdump.log" &
    capture_pids+=("$!")
    local log attempt ready
    for log in "$output/router-tcpdump.log" "$output/client-tcpdump.log"; do
      ready=0
      for ((attempt=0; attempt<100; attempt++)); do
        if grep -q 'listening on' "$log"; then ready=1; break; fi
        sleep 0.05
      done
      [[ $ready == 1 ]] || fail "capture did not start: $log"
    done
  fi
  case "$profile" in
    blackhole1500|blackhole4000)
      local duration=1.5
      [[ $profile != blackhole4000 ]] || duration=4
      (
        trap - EXIT INT TERM
        sleep "${BLACKHOLE_AFTER:-2}"
        printf 'start '; date -Ins
        blackhole_on
        sleep "$duration"
        snapshot "$output/blackhole-end"
        blackhole_off
        printf 'end '; date -Ins
      ) > "$output/blackhole.log" 2>&1 &
      fault_pid=$!
      ;;
  esac
  (
    trap - EXIT INT TERM
    while true; do
      date -Ins
      ip netns exec "$namespace" ss -tin
      if [[ ${PACKET_CAPTURE:-0} == 1 ]] && local_target; then
        { date -Ins; ss -tin dst "$client_ip"; } >> "$output/server-tcp-samples.txt"
      fi
      sleep 0.25
    done
  ) > "$output/tcp-samples.txt" 2>&1 &
  sampler_pid=$!
  set +e
  ip netns exec "$namespace" timeout --signal=TERM --kill-after=5s "${MAX_SECONDS:-90}s" "$@" > "$output/client.stdout" 2> "$output/client.stderr"
  status=$?
  set -e
  for pid in "${capture_pids[@]}"; do
    kill -0 "$pid" 2>/dev/null || fail 'packet capture exited before client completion'
  done
  snapshot "$output/after"
  printf '%s\n' "$status" > "$output/exit-status.txt"
  python3 - "$output" <<'PY'
import json, pathlib, sys
root = pathlib.Path(sys.argv[1])
def counters(path):
    rows = path.read_text().splitlines()
    result = {}
    for header, values in zip(rows[::2], rows[1::2]):
        h, v = header.split(), values.split()
        result.update({h[0] + key: int(value) for key, value in zip(h[1:], v[1:])})
    return result
before = counters(root / 'before/snmp.txt')
after = counters(root / 'after/snmp.txt')
(root / 'transport-counters.json').write_text(json.dumps({key: value - before.get(key, 0) for key, value in after.items()}, indent=2) + '\n')
PY
  finish
  trap - EXIT INT TERM
  return "$status"
}

command=${1:-}
shift || true
case "$command" in
  setup) setup "$@" ;;
  cleanup) cleanup ;;
  shape) load_state; shape "$@" ;;
  blackhole) load_state; case "${1:-}" in on) blackhole_on ;; all-on) all_blackhole_on ;; off) blackhole_off ;; *) fail 'blackhole on|all-on|off' ;; esac ;;
  stats) load_state; stats ;;
  exec) load_state; exec ip netns exec "$namespace" "$@" ;;
  run) load_state; run_client "$@" ;;
  *) fail 'usage: netem.sh setup HOST_IPV4 DUAL_PORT [TCP_PORT] | shape PROFILE | run OUTPUT PROFILE -- COMMAND... | blackhole on|all-on|off | stats | exec COMMAND... | cleanup' ;;
esac
