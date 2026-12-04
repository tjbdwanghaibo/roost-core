#!/usr/bin/env python3
"""Serial v2 measurement runner; invoke INSIDE the project's existing measure lock.

Build effects first. Storage helpers are retained only to read historical evidence; This script never builds, downloads, changes
production configuration, deletes artifacts, or takes a second measurement lock.
Each result keeps argv, environment, load before/after, raw stdout and stderr.
"""
import argparse
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import platform
import resource
import subprocess as sp
import sys
import time

ROOT = Path(__file__).resolve().parents[3]


def capture(argv):
    try:
        return sp.check_output(argv, cwd=ROOT, stderr=sp.STDOUT, text=True).strip()
    except (OSError, sp.CalledProcessError) as e:
        return str(e)


def save_json(path, obj):
    with path.open("x") as f:
        json.dump(obj, f, ensure_ascii=False, sort_keys=True, indent=2)
        f.write("\n")


def runtime_cases(suite):
    # Cases describe different workloads, not mutually equivalent battle inputs.
    if suite == "pilot":
        cells = [(shape, 16, d, "solo", 0) for shape in ("ring", "pairs") for d in (0, 8, 16)]
        cells += [("ring", 16, 8, "solo", h) for h in (1, 4)]
        cells += [("ring", 16, 8, s, 0) for s in ("far", "mixed", "after")]
    elif suite == "baseline":
        cells = [(shape, n, d, "solo", 0) for shape in ("ring", "pairs") for n in (64, 128) for d in (0, 8, 16)]
    elif suite == "scale":
        cells = [(shape, n, d, "solo", 0) for shape in ("ring", "pairs") for n in (256, 512, 1024, 2048) for d in (0, 16)]
        cells += [("star", n, 0, "solo", 0) for n in (128, 512)]
    elif suite == "fairness":
        cells = [(shape, n, 8, s, 0) for shape in ("ring", "pairs") for n in (128, 512) for s in ("far", "mixed", "after")]
        cells += [("ring", 128, 8, "solo", h) for h in (1, 4)]
    elif suite == "profiles":
        cells = [("ring", 128, 16, "solo", 0), ("pairs", 128, 16, "solo", 0), ("ring", 512, 0, "solo", 0)]
    else:
        return []
    return cells


def storage_cases(suite):
    if suite == "storage-pilot":
        return [
            ("growth", ["-units=8", "-states=8", "-rounds=2"]),
            ("recovery", ["-units=8", "-states=8", "-prefix=0"]),
            ("recovery", ["-units=8", "-states=8", "-prefix=4"]),
            ("campaign", ["-units=8", "-states=8", "-rounds=3"]),
            ("capacity", ["-units=2048", "-states=0", "-rounds=4"]),
        ]
    if suite == "storage":
        rows = []
        for n in (64, 128):
            for d in (0, 8, 16):
                rows.append(("growth", [f"-units={n}", f"-states={d}", "-rounds=8"]))
        for n in (64, 256, 1024, 2048, 2716, 2718):
            rows.append(("capacity", [f"-units={n}", "-states=0", "-rounds=90"]))
        rows += [("capacity", ["-units=128", "-states=16", "-rounds=90", "-file"]),
                 ("capacity", ["-units=4064", "-no-orders", "-rounds=2"]),
                 ("capacity", ["-units=4066", "-no-orders", "-rounds=2"])]
        for shape in ("ring", "pairs"):
            for prefix in (0, 32):
                rows.append(("recovery", [f"-shape={shape}", "-units=64", "-states=16", f"-prefix={prefix}"]))
        for n in (16, 64, 128):
            for d in (0, 16):
                rows.append(("campaign", [f"-units={n}", f"-states={d}", "-rounds=6"]))
        return rows
    return []


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--bin-dir", type=Path, required=True)
    p.add_argument("--out", type=Path, required=True, help="new evidence directory")
    p.add_argument("--scratch", type=Path, required=True, help="new directory for runtime profile artifacts")
    p.add_argument("--suite", choices=("pilot", "baseline", "scale", "fairness", "profiles"), required=True)
    p.add_argument("--groups", type=int, default=3)
    p.add_argument("--samples", type=int, default=100)
    p.add_argument("--budget", type=int, default=12, help="runtime measured-loop time budget in seconds")
    p.add_argument("--process-timeout", type=int, default=180)
    a = p.parse_args()
    if not (1 <= a.groups <= 12 and 1 <= a.samples <= 10000 and 1 <= a.budget <= 120 and 10 <= a.process_timeout <= 1200):
        p.error("bounded groups/samples/budget/timeout required")
    a.bin_dir = a.bin_dir.resolve()
    for tool in ("effects",):
        if not (a.bin_dir / tool).is_file():
            p.error(f"missing binary: {a.bin_dir / tool}")
    if a.out.exists() or a.scratch.exists() or a.out.resolve() == a.scratch.resolve():
        p.error("out and scratch must be distinct new paths")
    a.out.mkdir(parents=True)
    a.scratch.mkdir(parents=True)
    a.out, a.scratch = a.out.resolve(), a.scratch.resolve()
    env = dict(os.environ, GOMAXPROCS="2", GOGC="100", GOMEMLIMIT="off", GODEBUG="", GOWORK="off", GOPROXY="off", GOSUMDB="off", GOTOOLCHAIN="local", GOFLAGS="")
    explicit_env = {k: env[k] for k in ("GOMAXPROCS", "GOGC", "GOMEMLIMIT", "GODEBUG", "GOWORK", "GOPROXY", "GOSUMDB", "GOTOOLCHAIN", "GOFLAGS")}
    sources = {}
    for base in ("gameplay/worldtbs", "gameplay/skill/combat", "scripts/perf/worldtbs"):
        for f in sorted((ROOT / base).rglob("*")):
            if f.is_file() and f.suffix in (".go", ".py", ".sh", ".md"):
                sources[str(f.relative_to(ROOT))] = hashlib.sha256(f.read_bytes()).hexdigest()
    meta = {"schema": "worldtbs.effects.runner.v1", "suite": a.suite, "groups": a.groups,
            "start_utc": dt.datetime.now(dt.timezone.utc).isoformat(), "git_head": capture(["git", "rev-parse", "HEAD"]),
            "git_status": capture(["git", "status", "--porcelain=v1"]), "go": capture(["go", "version"]),
            "platform": platform.platform(), "machine": platform.machine(), "cpu_count": os.cpu_count(),
            "host_cpu": capture(["sysctl", "-n", "machdep.cpu.brand_string", "hw.ncpu", "hw.memsize"]),
            "environment": explicit_env, "source_sha256": sources,
            "binary_sha256": {t: hashlib.sha256((a.bin_dir / t).read_bytes()).hexdigest() for t in ("effects",)},
            "limits": "closed-loop local developer machine; no production SLO; host background work not suppressed; scratch files retained"}
    save_json(a.out / "metadata.json", meta)
    known = {}
    far_known = {}
    main_known = {}
    records = []
    comparisons = {"same_fixture": 0, "far_across_scenarios": 0, "main_mixed_after": 0}

    def witness(table, key, value, category):
        if key not in table:
            table[key] = value
            return "baseline_recorded"
        if table[key] != value:
            raise ValueError(f"{category}: input/receipt mismatch")
        comparisons[category] += 1
        return "matched_existing_baseline"

    def validate_result(result, tool, flags):
        expected = "worldtbs.effects.runtime.v1" if tool == "effects" else "worldtbs.effects.storage.v1"
        if result.get("schema") != expected or result.get("error"):
            raise ValueError("wrong result schema or nonempty error")
        samples = result.get("samples")
        if not isinstance(samples, list) or result.get("sample_count") != len(samples):
            raise ValueError("sample_count does not match raw sample array")
        if result.get("gomaxprocs") != 2:
            raise ValueError("actual GOMAXPROCS does not match fixed P=2")
        v = result.get("verification", {})
        if tool == "effects":
            required = ("results_equal", "lookups_equal", "final_rounds_members_handoffs", "no_pending", "identical_repeated_inputs", "identical_repeated_receipts")
            if not samples or v.get("samples_checked") != len(samples) or result.get("stop_reason") not in ("samples", "time_budget"):
                raise ValueError("missing checked runtime samples or wrong stop reason")
        else:
            mode = next(x.split("=", 1)[1] for x in flags if x.startswith("-mode="))
            if result.get("config", {}).get("mode") != mode:
                raise ValueError("storage result mode differs from requested mode")
            required = {"growth": ("accepted_rounds_checked", "reopen_latest_lookup_and_all_retained_results"),
                        "capacity": ("accepted_rounds_checked",),
                        "recovery": ("partial_receipts_and_lookup_survive_reopen", "resume_equals_complete_single_worker_json", "earlier_published_prefix_immutable", "complete_replay_zero_compute", "complete_replay_all_bytes_unchanged"),
                        "campaign": ()}[mode]
            if mode == "capacity":
                if result.get("stop_reason") == "store_full":
                    required += ("refusal_has_no_side_effects", "observed_capacity_matches_reference_formula", "capacity_reached")
                elif result.get("stop_reason") not in ("rounds", "time_budget") or v.get("capacity_reached"):
                    raise ValueError("inconsistent capacity stop evidence")
            elif not samples:
                raise ValueError("no accepted storage samples")
            if mode == "campaign":
                cp = result.get("campaign", {})
                if not cp.get("restored_checkpoint", {}).get("sha256") or not v or not all(v.values()):
                    raise ValueError("missing campaign restoration checks")
        if any(v.get(k) is not True for k in required):
            raise ValueError("missing successful required verification: " + ", ".join(k for k in required if v.get(k) is not True))

    def run(name, tool, flags, group, equivalence_key=None):
        dest = a.out / name
        dest.mkdir()
        argv = [str(a.bin_dir / tool), *flags]
        rec = {"name": name, "tool": tool, "argv": argv, "group": group,
               "load_before": os.getloadavg(), "started_utc": dt.datetime.now(dt.timezone.utc).isoformat()}
        t = time.monotonic()
        cpu_before = resource.getrusage(resource.RUSAGE_CHILDREN)
        try:
            with (dest / "stdout.json").open("xb") as stdout, (dest / "stderr.txt").open("xb") as stderr:
                child = sp.run(argv, env=env, cwd=ROOT, stdout=stdout, stderr=stderr, timeout=a.process_timeout)
            rec["exit_code"] = child.returncode
        except sp.TimeoutExpired:
            rec["exit_code"] = -1
            rec["error"] = "process timeout; child terminated; partial evidence retained"
        rec["wall_s"] = time.monotonic() - t
        cpu_after = resource.getrusage(resource.RUSAGE_CHILDREN)
        rec["process_cpu_user_s"] = cpu_after.ru_utime - cpu_before.ru_utime
        rec["process_cpu_system_s"] = cpu_after.ru_stime - cpu_before.ru_stime
        rec["cpu_scope"] = "whole child process including setup/verification; not hot-clock CPU"
        rec["load_after"] = os.getloadavg()
        if rec["exit_code"] == 0:
            try:
                result = json.loads((dest / "stdout.json").read_text())
                rec["schema"] = result.get("schema")
                validate_result(result, tool, flags)
                if equivalence_key:
                    pair = (result.get("input_sha256"), result.get("receipt_sha256"))
                    if not all(isinstance(x, str) and len(x) == 64 for x in pair):
                        raise ValueError("missing input/receipt SHA-256 witnesses")
                    rec["cross_process_comparison"] = witness(known, equivalence_key, pair, "same_fixture")
                    shape, n, d, scene, hops = equivalence_key
                    if scene != "solo":
                        cross_key = (shape, n, d, hops)
                        far_digest = result.get("far_receipt_sha256")
                        if not isinstance(far_digest, str) or len(far_digest) != 64:
                            raise ValueError("missing far receipt witness")
                        rec["far_cross_scenario_comparison"] = witness(far_known, cross_key, (pair[0], far_digest), "far_across_scenarios")
                        if scene in ("mixed", "after"):
                            main_digest = result.get("main_receipt_sha256")
                            if not isinstance(main_digest, str) or len(main_digest) != 64:
                                raise ValueError("missing main receipt witness")
                            rec["main_cross_scenario_comparison"] = witness(main_known, cross_key, (pair[0], main_digest), "main_mixed_after")
                if tool == "effectsledger" and result.get("config", {}).get("mode") == "capacity":
                    rec["capacity_boundary_verified"] = result.get("stop_reason") == "store_full"
                rec["result"] = result
            except (ValueError, TypeError) as e:
                rec["exit_code"] = -2
                rec["error"] = str(e)
        save_json(dest / "process.json", rec)
        records.append(rec)
        with (a.out / "index.jsonl").open("a") as f:
            f.write(json.dumps({k: v for k, v in rec.items() if k != "result"}, ensure_ascii=False) + "\n")
        print(f"{name}: rc={rec['exit_code']} wall={rec['wall_s']:.2f}s", flush=True)
        if rec["exit_code"]:
            raise RuntimeError(f"failed {name}; inspect {dest}")

    for g in range(a.groups):
        for cell in runtime_cases(a.suite):
            shape, n, d, scene, hops = cell
            workers = (1, 2) if g % 2 == 0 else (2, 1)
            if a.suite == "profiles":
                workers = (2,)
            for c in workers:
                name = f"g{g:02}-{shape}-n{n}-d{d}-{scene}-h{hops}-c{c}"
                flags = [f"-shape={shape}", f"-units={n}", f"-states={d}", f"-scenario={scene}", f"-chain-hops={hops}",
                         f"-c={c}", "-z=2", "-p=2", f"-samples={a.samples}", "-warmup=3", f"-max-seconds={a.budget}", "-timeout-seconds=60"]
                if a.suite == "profiles":
                    flags += [f"-cpu-profile={a.scratch / (name + '.cpu.pprof')}", f"-alloc-profile={a.scratch / (name + '.alloc.pprof')}", "-trace-stages"]
                run(name, "effects", flags, g, cell)
    save_json(a.out / "complete.json", {"completed_utc": dt.datetime.now(dt.timezone.utc).isoformat(), "processes": len(records),
              "all_exit_zero": all(r["exit_code"] == 0 for r in records), "source_sha256": sources,
              "unique_fixtures": len(known), "completed_comparisons": comparisons,
              "capacity_processes": sum("capacity_boundary_verified" in r for r in records),
              "capacity_boundaries_verified": sum(r.get("capacity_boundary_verified", False) for r in records),
              "production_performance_accepted": False})
    print(f"completed {len(records)} processes; evidence {a.out}", flush=True)


if __name__ == "__main__":
    main()
