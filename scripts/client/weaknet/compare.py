#!/usr/bin/env python3
"""Serial real-IP weak-network comparison; preserves failed and incomplete rows."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import signal
import shlex
import subprocess
import time
import urllib.request

ROOT = Path(__file__).resolve().parents[3]
VM = ROOT / "scripts/client/weaknet/vm.sh"
BIN = ROOT / "artifacts/gate-weaknet/bin"
BENCH_SCHEMA = "weaknet-ordinary-v2"
CONTRACTS = {"hybrid": "native-kcp-rd05-v1", "tcp": "plain-tcp"}
STUDY_ROOT = ROOT / "artifacts/gate-weaknet/single-room-runtime100"
PROTECTED_ROOTS = (STUDY_ROOT, STUDY_ROOT.with_name("single-room-tuning-1-20"), ROOT / "docs/performance/benchmarks")


def current_output(output):
    output = output.resolve()
    return not output.exists() and not any(output.is_relative_to(p) for p in PROTECTED_ROOTS) and not any(
        (p/k).is_file() for p in (output, *output.parents)
        for k in ('index.json', 'environment.json', 'study.json', 'frozen/build-id.json', 'build-id.json'))


def native_build_pin(build_info, actual_sha):
    """The official builder links this exact pin into the independently verified client."""
    flags = [s.get('Value', '') for s in build_info.get('Settings', []) if s.get('Key') == '-ldflags']
    words = shlex.split(flags[0]) if len(flags) == 1 else []
    prefix = 'main.nativeKCPArtifactSHA256='
    pins = [v[len(prefix):] for i, v in enumerate(words) if v.startswith(prefix) and i and words[i-1] == '-X']
    if len(actual_sha) != 64 or pins != [actual_sha]:
        raise ValueError('Native KCP requires the exact SDK just built with client-native-linux; rebuild via build-native-bench.sh')
    return actual_sha


def shown(path, base=ROOT):
    """写进证据 JSON 的路径：在 base 之下写相对路径，否则只写文件名。

    证据会随文档提交到公开仓库，不能带本机用户目录或临时目录。"""
    path = Path(path).resolve()
    try:
        return str(path.relative_to(Path(base).resolve()))
    except ValueError:
        return path.name


def command(args, *, log=None, env=None, check=True, timeout=60):
    result = subprocess.run([str(x) for x in args], cwd=ROOT, env=env,
                            stdout=log or subprocess.PIPE, stderr=subprocess.STDOUT,
                            text=True, timeout=timeout)
    if check and result.returncode:
        raise RuntimeError(f"command failed ({result.returncode}): {args}: {result.stdout or 'see log'}")
    return result


def wait_json(path, process, timeout=20):
    until = time.monotonic() + timeout
    while time.monotonic() < until:
        if path.exists():
            return json.loads(path.read_text())
        if process.poll() is not None:
            raise RuntimeError(f"process exited before {path.name}: {process.returncode}")
        time.sleep(.05)
    raise TimeoutError(f"waiting for {path}")


def stop(process):
    if process is None or process.poll() is not None:
        return
    process.send_signal(signal.SIGTERM)
    try:
        process.wait(timeout=15)
    except subprocess.TimeoutExpired:
        process.kill()
        process.wait()


def cases(suite, repeats, scenario_filter="all", profile_filter=None):
    profiles = [
        dict(name="baseline", shape="baseline"),
        dict(name="rtt40", shape="loss0"),
        dict(name="loss1", shape="loss1"),
        dict(name="loss5", shape="loss5"),
        dict(name="udp_outage4", shape="loss0", fault="on", fault_seconds=4),
        dict(name="all_outage1p5", shape="loss0", fault="all-on", fault_seconds=1.5),
        dict(name="snapshot", shape="rate20-loss1", snapshot=1 << 20),
    ]
    if suite == "smoke":
        profiles = [dict(name="smoke", shape="baseline", snapshot=1 << 20)]
    for repeat in range(1, repeats + 1):
        for scenario in ("lockstep", "room"):
            if scenario_filter != "all" and scenario != scenario_filter:
                continue
            selected = list(profiles)
            if suite != "smoke" and scenario == "lockstep":
                selected.append(dict(name="snapshot4m", shape="rate20-loss1", snapshot=4 << 20))
                selected.append(dict(name="download4m", shape="rate20-loss1", snapshot=4 << 20, download=True))
            for profile in selected:
                if profile_filter is not None and profile["name"] not in profile_filter:
                    continue
                # Alternate A/B order to reduce warm-cache and temperature bias.
                modes = ("tcp", "hybrid") if repeat % 2 else ("hybrid", "tcp")
                for mode in modes:
                    yield dict(profile, scenario=scenario, mode=mode, repeat=repeat)


def server_control(location, control, path, method="GET", output=None, log=None):
    """Control requests stay outside the impaired client namespace."""
    url = "http://" + control + path
    if location == "linux":
        # 写共享路径，避免把 SSH 的诊断输出混进 JSON；参数不经过 shell 拼接。
        helper = (
            "import pathlib,sys,urllib.request; "
            "request=urllib.request.Request(sys.argv[1],method=sys.argv[2]); "
            "response=urllib.request.urlopen(request,timeout=8); "
            "body=response.read(); response.close(); "
            "pathlib.Path(sys.argv[3]).write_bytes(body) if sys.argv[3] != '-' else None"
        )
        command([VM, "exec", "python3", "-c", helper, url, method, str(output) if output else "-"],
                log=log, timeout=15)
        return
    request = urllib.request.Request(url, method=method)
    with urllib.request.urlopen(request, timeout=8 if method == "POST" else 5) as response:
        body = response.read()
    if output is not None:
        output.write_bytes(body)


def signal_linux_server(pid, info_path, signum, log, server_binary):
    # PID 文件在 exec 前写入；再次核对命令行中的本 case 信息路径，避免 PID 复用时误杀。
    verify = (
        "import pathlib,sys; "
        "path=pathlib.Path('/proc')/sys.argv[1]/'cmdline'; "
        "parts=path.read_bytes().split(bytes([0])) if path.exists() else []; "
        "owned=sys.argv[2].encode() in parts and sys.argv[3].encode() in parts "
        "and b'-role' in parts and b'server' in parts; "
        "sys.exit(0 if owned else (3 if not parts else 4))"
    )
    checked = command([VM, "exec", "python3", "-c", verify, str(pid), str(server_binary), str(info_path)],
                      log=log, check=False, timeout=10)
    if checked.returncode == 0:
        sent = command([VM, "exec", "kill", "-" + signum, str(pid)], log=log, check=False, timeout=10)
        return sent.returncode == 0
    # colima 可能折叠远端退出码。无论如何不对未核实的 PID 发信号；由调用者等待 SSH 退出。
    return False


def stop_linux_server(process, pid_file, info_path, record, log):
    if process is None:
        return
    if not pid_file.exists():
        if process.poll() is not None:
            return
        stop(process)
        raise RuntimeError("Linux server PID file missing; graceful remote shutdown could not be verified")
    raw_pid = pid_file.read_text().strip()
    if not raw_pid.isascii() or not raw_pid.isdigit() or int(raw_pid) <= 1:
        stop(process)
        raise RuntimeError("invalid Linux server PID file; remote process was not signalled")
    pid = int(raw_pid)
    record["server_pid"] = pid
    record["server_term_sent"] = signal_linux_server(pid, info_path, "TERM", log, record["server_binary"])
    try:
        if process.poll() is not None and record["server_term_sent"]:
            # SSH 已提前断开时仍等待 Go 自己写出最终报告，不能把 SSH 结束当作服务器结束。
            deadline = time.monotonic() + 15
            while not info_path.with_name("server-final.json").exists():
                if time.monotonic() >= deadline:
                    raise subprocess.TimeoutExpired("Linux server final report", 15)
                time.sleep(.05)
        else:
            process.wait(timeout=15)
    except subprocess.TimeoutExpired:
        record["server_forced_kill"] = signal_linux_server(pid, info_path, "KILL", log, record["server_binary"])
        stop(process)
        raise RuntimeError("Linux server did not finish after SIGTERM; forced cleanup attempted")


def run_case(case, output, args):
    # Only append an attempt to its own versioned batch, never a historical driver.
    if case['mode'] not in CONTRACTS or not 1 <= args.players <= 20 or any(output.resolve().is_relative_to(p) for p in PROTECTED_ROOTS):
        raise ValueError('not an ordinary benchmark case or output root')
    contract = CONTRACTS[case['mode']]
    env = json.loads((output / 'environment.json').read_bytes())
    if env.get('benchmark_schema') != BENCH_SCHEMA or env.get('transport_contracts', {}).get(case['mode']) != contract:
        raise ValueError('batch did not register this transport contract')
    name = f"{case['scenario']}-{case['name']}-{case['mode']}-r{case['repeat']}"
    folder = output / name
    folder.mkdir()
    linux_server = args.server_location == "linux"
    target_host = "10.237.83.1" if linux_server else "192.168.5.2"
    bind_host = "0.0.0.0" if linux_server else "127.0.0.1"
    server_binary = BIN / ("server-linux" if linux_server else "server")
    client_binary = BIN / ("client-native-linux" if args.sdk == "native" else "client-linux")
    flags = ['-benchmark-schema', BENCH_SCHEMA]
    record = dict(case, folder=shown(folder, output), started=time.time(), players=args.players,
                  benchmark_schema=BENCH_SCHEMA, transport_contract=contract,
                  kcp_tuning={'policy_id': contract} if case['mode'] == 'hybrid' else None,
                  server_location=args.server_location, server_bind_host=bind_host,
                  client_target_host=target_host, server_binary=shown(server_binary))
    record.update(client_sdk=args.sdk, client_binary=shown(client_binary))
    (folder / "case.json").write_text(json.dumps(record, indent=2) + "\n")
    server = client = None
    server_log = (folder / "server.log").open("w")
    orchestration = (folder / "orchestration.log").open("w")
    started = False
    try:
        command([VM, "netem", "cleanup"], log=orchestration)
        # 只记服务端在哪类机器上，不记主机名：本机主机名会随证据进入公开仓库。
        record["server_host"] = "linux-vm" if linux_server else "local"
        server_args = [
            str(server_binary), "-role", "server", "-scenario", case["scenario"], "-mode", case["mode"], *flags,
            "-players", str(args.players), "-host", bind_host,
            "-snapshot-bytes", str(case.get("snapshot", 1 << 20)),
            "-info", str(folder / "server-info.json"), "-out", str(folder / "server-final.json"),
        ]
        if args.diagnostic:
            server_args.append("-diagnostic")
        if case.get("download"):
            server_args.append("-snapshot-download")
        if linux_server:
            # PID 是 exec 后同一个 Go 进程；SSH 退出不替代向此 PID 发送 SIGTERM。
            launch = "\n".join([
                "set -e",
                "printf '%s\\n' \"$$\" > " + shlex.quote(str(folder / "server.pid")),
                "exec " + shlex.join(server_args),
            ])
            server_args = [str(VM), "exec", "bash", "-c", launch]
        server = subprocess.Popen(server_args, cwd=ROOT, stdout=server_log, stderr=subprocess.STDOUT)
        info = wait_json(folder / "server-info.json", server)
        if (info.get('benchmark_schema'), info.get('transport_contract')) != (BENCH_SCHEMA, contract):
            raise RuntimeError('server benchmark schema or transport mismatch')
        tcp_port = info["tcp"].rsplit(":", 1)[1]
        dual_port = info["dual"].rsplit(":", 1)[1]
        command([VM, "netem", "setup", target_host, dual_port, tcp_port], log=orchestration)
        port = tcp_port if case["mode"] == "tcp" else dual_port
        snapshot_after = args.warmup + (0.5 if args.suite == "smoke" else 4)
        client_args = [
            str(client_binary), "-role", "client", "-scenario", case["scenario"], *flags,
            "-mode", case["mode"], "-host", target_host, "-port", port,
            "-key", info["public_key"], "-ticket", info["ticket"],
            "-players", str(args.players), "-duration", f"{args.duration}s",
            "-warmup", f"{args.warmup}s", "-drain", f"{args.drain}s",
            "-out", str(folder / "client.json"), "-ready", str(folder / "ready.json"),
        ]
        if args.sdk == "native":
            client_args += ["-sdk", "native", "-native-library", str(args.native_library),
                            "-native-poll", f"{args.native_poll_ms}ms"]
        if "snapshot" in case:
            client_args += ["-snapshot-after", f"{snapshot_after}s"]
        if args.diagnostic:
            client_args.append("-diagnostic")
        client = subprocess.Popen([str(VM), "netem", "run", str(folder / "network"),
                                   case["shape"], "--", *client_args], cwd=ROOT,
                                  env={**os.environ, "MAX_SECONDS": "75", "RATE_MBIT": "20",
                                       "PACKET_CAPTURE": "1" if args.capture else "0"},
                                  stdout=orchestration, stderr=subprocess.STDOUT)
        ready = wait_json(folder / "ready.json", client, 18)
        if (ready.get('benchmark_schema'), ready.get('transport_contract')) != (BENCH_SCHEMA, contract):
            raise RuntimeError('client benchmark schema or transport mismatch')
        record["client_start_unix_ns"] = ready["started_unix_ns"]
        started = True
        seen_ready = time.monotonic()
        fault_started = fault_ended = False
        fault_begin = None
        while client.poll() is None:
            elapsed = time.monotonic() - seen_ready
            drained = folder / "ready.json.drained"
            stopped = folder / "ready.json.stopped"
            if drained.exists() and not stopped.exists():
                server_control(args.server_location, info["control"], "/finish", "POST", log=orchestration)
                stopped.write_text("scene stopped\n")
            if case.get("fault") and not fault_started and elapsed >= args.warmup + 4:
                record["fault_requested_host_unix_ns"] = time.time_ns()
                command([VM, "netem", "blackhole", case["fault"]], log=orchestration)
                fault_started, fault_begin = True, time.monotonic()
            if fault_started and not fault_ended and time.monotonic() - fault_begin >= case["fault_seconds"]:
                command([VM, "netem", "blackhole", "off"], log=orchestration)
                record["fault_removed_host_unix_ns"] = time.time_ns()
                fault_ended = True
            if elapsed > args.warmup + args.duration + args.drain + 25:
                raise TimeoutError("client matrix deadline")
            time.sleep(.05)
        record["client_exit"] = client.returncode
        if case.get("fault") and not (fault_started and fault_ended):
            record["orchestration_error"] = "fault did not complete"
        server_control(args.server_location, info["control"], "/stats", output=folder / "server-live.json", log=orchestration)
    except Exception as error:
        record["orchestration_error"] = repr(error)
    finally:
        # 清理失败也要留下 case，不让后续异常抹掉原始失败行。
        cleanup_errors = []
        actions = [
            lambda: stop(client),
            lambda: command([VM, "netem", "blackhole", "off"], log=orchestration, check=False),
            (lambda: stop_linux_server(server, folder / "server.pid", folder / "server-info.json", record, orchestration))
            if linux_server else (lambda: stop(server)),
            lambda: command([VM, "netem", "cleanup"], log=orchestration, check=False),
        ]
        for action in actions:
            try:
                action()
            except Exception as error:
                cleanup_errors.append(repr(error))
        record.setdefault("client_exit", client.returncode if client else None)
        record["server_exit"] = server.returncode if server else None
        if cleanup_errors:
            record["cleanup_errors"] = cleanup_errors
            record["orchestration_error"] = "; ".join(filter(None, [record.get("orchestration_error"), *cleanup_errors]))
        server_log.close()
        orchestration.close()
        record["elapsed_seconds"] = time.time() - record["started"]
        record["measurement_started"] = started
        (folder / "case.json").write_text(json.dumps(record, indent=2) + "\n")
    return record


def main():
    parser = argparse.ArgumentParser(allow_abbrev=False)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--suite", choices=("smoke", "full"), default="full")
    parser.add_argument("--server-location", choices=("macos", "linux"), default="linux",
                        help="linux uses kernel TCP for both scenes; macos retains the Colima usernet diagnostic path")
    parser.add_argument("--scenario", choices=("all", "lockstep", "room"), default="all")
    parser.add_argument("--mode", choices=("all", "tcp", "hybrid"), default="all")
    parser.add_argument("--sdk", choices=("go", "native"), default="go")
    parser.add_argument("--native-library", type=Path, help="native SDK shared library in the repository mount")
    parser.add_argument("--native-poll-ms", type=float, default=1.0,
                        help="C ABI event polling cadence; included in measured latency and metadata")
    parser.add_argument("--diagnostic", action="store_true", help="capture bounded per-connection progress; use outside formal performance runs")
    parser.add_argument("--capture", action="store_true", help="capture TCP headers at the router and client interfaces; requires --diagnostic")
    parser.add_argument("--profiles", help="comma-separated existing case names; e.g. baseline,rtt40,loss1,loss5,snapshot,snapshot4m")
    parser.add_argument("--repeats", type=int, default=2)
    parser.add_argument("--duration", type=float, default=12)
    parser.add_argument("--warmup", type=float, default=3)
    parser.add_argument("--drain", type=float, default=8)
    parser.add_argument("--players", type=int, default=20)
    args = parser.parse_args()
    if args.capture and not args.diagnostic:
        parser.error("--capture requires --diagnostic; packet capture is not a formal performance run")
    if args.sdk == "native":
        if args.native_library is None or not args.native_library.is_file() or args.native_poll_ms <= 0:
            parser.error("native SDK requires --native-library and positive --native-poll-ms")
        args.native_library = args.native_library.resolve()
        if not args.native_library.is_relative_to(ROOT):
            parser.error("native library must be inside the repository mounted in the VM")
    if args.repeats < 1 or not 1 <= args.players <= 20 or args.duration <= 0 or args.warmup < 0 or args.drain < 0:
        parser.error("invalid workload limits")
    selected_profiles = None
    if args.profiles is not None:
        selected_profiles = {name.strip() for name in args.profiles.split(",") if name.strip()}
        available = {row["name"] for row in cases(args.suite, 1, args.scenario)}
        if not selected_profiles or selected_profiles - available:
            parser.error("profiles must be selected from: " + ",".join(sorted(available)))
    rows = list(cases(args.suite, args.repeats, args.scenario, selected_profiles))
    if args.mode != "all":
        rows = [row for row in rows if row["mode"] == args.mode]
    server_binary = "server-linux" if args.server_location == "linux" else "server"
    if not (BIN / server_binary).is_file():
        parser.error(f"server binary missing: {BIN / server_binary}; build the selected server before measuring")
    if not rows:
        parser.error("no cases selected")
    output = args.output.resolve()
    if not current_output(output):
        parser.error('choose a fresh output outside historical evidence or an existing batch')
    modes = sorted({case['mode'] for case in rows})
    native_sha = native_pin = None
    if args.sdk == 'native':
        native_sha = hashlib.sha256(args.native_library.read_bytes()).hexdigest()
        if 'hybrid' in modes:
            try:
                build = command(['go', 'version', '-m', '-json', BIN / 'client-native-linux'])
                native_pin = native_build_pin(json.loads(build.stdout), native_sha)
            except (ValueError, RuntimeError) as exc:
                parser.error(str(exc))
    output.mkdir(parents=True)
    metadata = {"benchmark_schema": BENCH_SCHEMA, "transport_contracts": {m: CONTRACTS[m] for m in modes},
                "head": command(["git", "rev-parse", "HEAD"]).stdout.strip(),
                "go": command(["go", "version"]).stdout.strip(),
                "uname": command(["uname", "-srm"]).stdout.strip(),
                "args": {k: shown(v) if isinstance(v, Path) else v for k, v in vars(args).items()},
                "network": ("isolated Linux arm64 namespace netem; Linux VM host server at 10.237.83.1; no Lima TCP usernet data path; both directions; no fixed netem seed support"
                            if args.server_location == "linux" else
                            "isolated Linux arm64 namespace netem; macOS server; both directions; no fixed netem seed support")}
    files = set(command(["git", "ls-files", "--modified"]).stdout.splitlines())
    files.update(command(["git", "ls-files", "--others", "--exclude-standard"]).stdout.splitlines())
    metadata["working_files_sha256"] = {f: hashlib.sha256((ROOT / f).read_bytes()).hexdigest()
                                        for f in sorted(files) if (ROOT / f).is_file()}
    metadata["binaries_sha256"] = {f: hashlib.sha256((BIN / f).read_bytes()).hexdigest() for f in (server_binary, "client-linux")}
    if args.server_location == "linux":
        library = ROOT / "infra/physics/physx/lib/libroost_physx.so"
        if library.is_file():
            metadata["physx_sha256"] = hashlib.sha256(library.read_bytes()).hexdigest()
    if args.sdk == "native":
        metadata["binaries_sha256"]["client-native-linux"] = hashlib.sha256((BIN / "client-native-linux").read_bytes()).hexdigest()
        metadata["native"] = {"library": shown(args.native_library),
                              "sha256": native_sha,
                              "poll_interval_ms": args.native_poll_ms,
                              "request_timeout_ms": 5000, "max_requests": 128, "max_events": 256,
                              "heartbeat_ms": 0,
                              "scope": "official C ABI request/admit/worker; Go domain observers; event polling included; not native renderer FPS"}
        if native_pin is not None:
            metadata['native']['kcp_artifact_sha256'] = native_pin
    metadata["selected_case_count"] = len(rows)
    metadata["server_location"] = args.server_location
    metadata["server_binary"] = shown(BIN / server_binary)
    metadata["server_binary_sha256"] = metadata["binaries_sha256"][server_binary]
    metadata["client_target_host"] = "10.237.83.1" if args.server_location == "linux" else "192.168.5.2"
    (output / "environment.json").write_text(json.dumps(metadata, indent=2) + "\n")
    records = []
    for index, case in enumerate(rows, 1):
        print(f"[{index}/{len(rows)}] {case['scenario']} {case['name']} {case['mode']} repeat={case['repeat']}", flush=True)
        row = run_case(case, output, args)
        records.append(row)
        (output / "index.json").write_text(json.dumps(records, indent=2) + "\n")
        print(f"  exit={row.get('client_exit')} error={row.get('orchestration_error')} elapsed={row['elapsed_seconds']:.1f}s", flush=True)
    print(output / "index.json", flush=True)


if __name__ == "__main__":
    main()
