#!/usr/bin/env python3
"""Compare frozen effects/effectsledger binaries INSIDE the existing serial.py lock.

Never builds, invokes Go, downloads, profiles, takes a lock, or deletes evidence.
The caller owns the build-to-source provenance and exclusive measurement lock.
"""
import argparse
import datetime as dt
import hashlib
import json
import math
import os
from pathlib import Path
import platform
import resource
import statistics
import subprocess as sp
import sys
import time

ROOT = Path(__file__).resolve().parents[3]
# Current executable comparisons are runtime-only. Storage validators below
# remain available for inspecting the immutable pre-removal evidence archives.
TOOLS = ("effects",)
SCHEMA = "worldtbs.effects.compare.v1"
FIXED_ENV = {
    "GOMAXPROCS": "2", "GOGC": "100", "GOMEMLIMIT": "off",
    "GOWORK": "off", "GOPROXY": "off", "GOSUMDB": "off",
    "GOTOOLCHAIN": "local", "GOFLAGS": "", "GOENV": "off", "GOVCS": "*:off",
}
DRIVER_ROOTS = (
    "scripts/perf/worldtbs/effects/", "scripts/perf/worldtbs/effectsledger/",
    "scripts/perf/worldtbs/internal/effectsbench/",
)
RUNTIME_CHECKS = (
    "results_equal", "lookups_equal", "final_rounds_members_handoffs", "no_pending",
    "identical_repeated_inputs", "identical_repeated_receipts",
)
RECOVERY_CHECKS = (
    "partial_receipts_and_lookup_survive_reopen", "resume_equals_complete_single_worker_json",
    "earlier_published_prefix_immutable", "complete_replay_zero_compute",
    "complete_replay_all_bytes_unchanged",
)
CAMPAIGN_CHECKS = (
    "round0_seeds_and_actual_atomic_fsync_save", "step_results_checked",
    "checkpoint_matches_saved_file_each_boundary", "immutable_prior_checkpoint_and_receipt_prefixes",
    "restore_checkpoint_bytes_and_latest_lookup_equal", "restore_did_not_call_save",
    "charges_unchanged_without_casts",
)
BOUNDARY_KEYS = ("world_sha256", "pending_sha256", "retained_receipts_sha256")
LIMITS = ("Local closed-loop paired processes, NOT a production SLO or capacity acceptance. "
          "No sample censoring/pooling across processes; whole-child CPU includes setup and checks. "
          "Host background work is observed, not suppressed. All scratch artifacts are retained.")


class EvidenceError(Exception):
    def __init__(self, message, status="validation_failed"):
        super().__init__(message)
        self.status = status


def require(condition, message, status="validation_failed"):
    if not condition:
        raise EvidenceError(message, status)


def utc():
    return dt.datetime.now(dt.timezone.utc).isoformat()


def sha_bytes(data):
    return hashlib.sha256(data).hexdigest()


def sha_file(path):
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


def save_bytes(path, data):
    with path.open("xb") as f:
        f.write(data)


def save_json(path, value):
    with path.open("x", encoding="utf-8") as f:
        json.dump(value, f, ensure_ascii=False, sort_keys=True, indent=2, allow_nan=False)
        f.write("\n")


def strict_json(data):
    def pairs(items):
        out = {}
        for key, value in items:
            require(key not in out, f"duplicate JSON key: {key}")
            out[key] = value
        return out

    def invalid_constant(value):
        raise EvidenceError(f"nonfinite JSON constant: {value}")

    return json.loads(data, object_pairs_hook=pairs, parse_constant=invalid_constant)


def integer(value, label, minimum=0):
    require(type(value) is int and value >= minimum, f"invalid integer {label}: {value!r}")
    return value


def digest(value, label):
    require(isinstance(value, str) and len(value) == 64 and
            all(c in "0123456789abcdef" for c in value), f"missing/invalid SHA-256: {label}")
    return value


def object_at(obj, name):
    value = obj.get(name)
    require(isinstance(value, dict), f"missing object: {name}")
    return value


def true_checks(obj, names):
    for name in names:
        require(obj.get(name) is True, f"missing successful verification: {name}")


def git(args, commands):
    argv = ["git", "--no-pager", *args]
    env = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_TERMINAL_PROMPT="0")
    result = sp.run(argv, cwd=ROOT, env=env, stdout=sp.PIPE, stderr=sp.PIPE, timeout=60)
    allowed = (0, 1) if "--no-index" in args else (0,)
    commands.append({"argv": argv, "cwd": str(ROOT), "exit_code": result.returncode,
                     "stdout_sha256": sha_bytes(result.stdout),
                     "stderr": result.stderr.decode("utf-8", errors="replace")})
    require(result.returncode in allowed, f"provenance command failed: {argv}")
    return result.stdout


def source_hashes(commands, excluded):
    paths = git(["ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go", "go.mod", "go.sum"], commands)
    hashes = {}
    for raw in sorted(set(paths.split(b"\0")) - {b""}):
        name = os.fsdecode(raw)
        path = ROOT / name
        if any(path.resolve().is_relative_to(p) for p in excluded):
            continue
        if path.is_file():
            hashes[name] = sha_file(path)
    require(any(name.endswith(".go") for name in hashes), "no candidate Go source found")
    return hashes


def candidate_diff(commands):
    # HEAD diff contains both staged and unstaged changes. Keep the two component
    # diffs too, and append full binary-capable patches for every untracked file.
    parts = {"candidate-git.diff": git(["diff", "--no-ext-diff", "--no-textconv", "--binary", "HEAD", "--"], commands),
             "candidate-index.diff": git(["diff", "--no-ext-diff", "--no-textconv", "--binary", "--cached", "--"], commands),
             "candidate-worktree.diff": git(["diff", "--no-ext-diff", "--no-textconv", "--binary", "--"], commands)}
    names = git(["ls-files", "-z", "--others", "--exclude-standard"], commands)
    untracked = bytearray()
    for raw in sorted(set(names.split(b"\0")) - {b""}):
        name = os.fsdecode(raw)
        untracked.extend(git(["diff", "--no-index", "--no-ext-diff", "--no-textconv", "--binary", "--", "/dev/null", name], commands))
    parts["candidate-untracked.diff"] = bytes(untracked)
    parts["candidate-git.diff"] += bytes(untracked)
    return parts


def check_driver_sources(manifest, sources):
    old = object_at(manifest, "source_sha256")

    def selected(table):
        return {name: value for name, value in table.items()
                if name.startswith(DRIVER_ROOTS) and name.endswith(".go") and not name.endswith("_test.go")}

    frozen, current = selected(old), selected(sources)
    require(frozen and frozen == current,
            "CLI/fixture Go sources differ from frozen baseline manifest; do not modify the old measurement driver")
    return current


def make_cells(suite):
    cells = []

    def runtime(shape, n, d, scene="solo", hops=0, workers=(1, 2)):
        for c in workers:
            cells.append({"tool": "effects", "shape": shape, "units": n, "states": d,
                          "scenario": scene, "chain_hops": hops, "c": c,
                          "id": f"{shape}-n{n}-d{d}-{scene}-h{hops}-c{c}"})

    if suite in ("smoke", "runtime"):
        for shape in ("ring", "pairs"):
            for n in ((16,) if suite == "smoke" else (64, 128)):
                for d in (0, 8, 16):
                    runtime(shape, n, d)
        if suite == "smoke":
            runtime("ring", 16, 8, hops=4, workers=(2,))
            for scene in ("far", "mixed", "after"):
                runtime("ring", 16, 8, scene)
    elif suite == "scale":
        for shape in ("ring", "pairs"):
            for n in (512, 2048):
                for d in (0, 16):
                    runtime(shape, n, d, workers=(2,))
    elif suite == "fairness":
        for shape in ("ring", "pairs"):
            for scene in ("far", "mixed", "after"):
                runtime(shape, 512, 8, scene)
        runtime("ring", 128, 8, hops=4)
    elif suite == "storage":
        specs = [("growth", "ring", 128, d, 4, "half", False) for d in (0, 16)]
        specs += [("recovery", shape, 64, 16, 8, str(prefix), False)
                  for shape in ("ring", "pairs") for prefix in (0, 32)]
        specs += [("campaign", "ring", n, 16, 6, "half", False) for n in (64, 128)]
        specs += [("capacity", "ring", 64, 0, 90, "half", False),
                  ("capacity", "ring", 128, 16, 90, "half", True)]
        for mode, shape, n, d, rounds, prefix, file in specs:
            cells.append({"tool": "effectsledger", "mode": mode, "shape": shape, "units": n,
                          "states": d, "c": 2, "rounds": rounds, "prefix": prefix, "file": file,
                          "id": f"{mode}-{shape}-n{n}-d{d}-r{rounds}-prefix{prefix}-{'file' if mode != 'capacity' or file else 'memory'}"})
    require(len(cells) == {"smoke": 19, "runtime": 24, "scale": 8, "fairness": 14, "storage": 10}[suite], "matrix count mismatch")
    return cells


def process_config(cell, args, scratch):
    common = {"shape": cell["shape"], "units": cell["units"], "states": cell["states"],
              "c": cell["c"], "z": 2, "p": 2, "max_seconds": args.budget, "timeout_seconds": 60}
    if cell["tool"] == "effects":
        return dict(common, scenario=cell["scenario"], chain_hops=cell["chain_hops"],
                    samples=args.samples, warmup=args.warmup, cpu_profile="", alloc_profile="", trace_stages=False)
    file_mode = cell["mode"] != "capacity" or cell["file"]
    return dict(common, mode=cell["mode"], rounds=cell["rounds"], prefix=cell["prefix"],
                file=cell["file"], no_orders=False, dir=str(scratch) if file_mode else "")


def flags_for(config):
    flags = []
    for key, value in config.items():
        # File-mode CLI creates this new directory itself; memory never gets -dir.
        if key == "dir" and not value:
            continue
        if key in ("cpu_profile", "alloc_profile", "trace_stages"):
            continue
        if isinstance(value, bool):
            value = "true" if value else "false"
        flags.append(f"-{key.replace('_', '-')}={value}")
    return flags


def check_boundary(before, after, file):
    require(isinstance(before, dict) and isinstance(after, dict), "missing before/after boundaries")
    keys = BOUNDARY_KEYS + (("wal_sha256", "head_sha256") if file else ())
    for key in keys:
        digest(before.get(key), key)
        digest(after.get(key), key)
    require(before == after, "operation changed its protected byte boundaries")
    return {key: before[key] for key in BOUNDARY_KEYS}


def check_checkpoint(cp, expected_calls):
    require(isinstance(cp, dict), "missing checkpoint evidence")
    integer(cp.get("bytes"), "checkpoint.bytes", 1)
    digest(cp.get("sha256"), "checkpoint.sha256")
    integer(cp.get("encode_and_owned_copy_ns"), "checkpoint encode time")
    require(cp.get("save_call_count") == expected_calls, "wrong checkpoint Save count")
    saves = cp.get("saves")
    if expected_calls == 0 and saves is None:
        saves = []  # Go append-to-nil encodes the no-Save Restore slice as null.
    check_saves(saves, expected_calls, cp)
    return {"bytes": cp["bytes"], "sha256": cp["sha256"], "save_call_count": expected_calls}


def check_saves(saves, count, owner):
    require(isinstance(saves, list) and len(saves) == count, "Save array/count mismatch")
    for s in saves:
        require(isinstance(s, dict) and s.get("success") is True and not s.get("error"), "failed/missing durable Save")
        integer(s.get("bytes"), "Save bytes", 1)
        integer(s.get("elapsed_ns"), "Save elapsed")
    require(owner.get("save_bytes") == sum(s["bytes"] for s in saves), "Save byte total mismatch")
    require(owner.get("save_elapsed_ns") == sum(s["elapsed_ns"] for s in saves), "Save time total mismatch")


def validate_runtime(r, config, samples, v):
    true_checks(v, RUNTIME_CHECKS)
    require(v.get("warmups_checked") == config["warmup"], "not all warmups were checked")
    require(v.get("samples_checked") == len(samples), "not all measured samples were checked")
    if r.get("stop_reason") == "time_budget":
        raise EvidenceError(f"needs_more_budget: received {len(samples)}/{config['samples']} samples; never truncate either arm", "needs_more_budget")
    require(r.get("stop_reason") == "samples" and len(samples) == config["samples"], "requested full runtime sample count not obtained")
    require(r.get("diagnostic") is False and r.get("official_latency_eligible") is True,
            "profiles/diagnostic instrumentation must be disabled")
    scene = config["scenario"]
    for i, s in enumerate(samples):
        require(isinstance(s, dict) and s.get("index") == i, "runtime sample index mismatch")
        for key in ("submit_wait_ns", "whole_sample_ns", "alloc_bytes", "alloc_objects", "gc_cycles"):
            integer(s.get(key), key)
        require(not s.get("stages"), "unexpected stage tracing")
        for key in ("main_ns", "main_submit_ns"):
            if scene == "far":
                require(s.get(key) is None, f"unexpected {key} in far-only scenario")
            else:
                integer(s.get(key), key)
        for key in ("far_ns", "far_start_offset_ns"):
            if scene == "solo":
                require(s.get(key) is None, f"unexpected {key} in solo scenario")
            else:
                integer(s.get(key), key)
        require(s["submit_wait_ns"] == s["main_ns" if scene == "solo" else "far_ns"], "wrong primary clock")
    if scene != "far":
        digest(r.get("main_receipt_sha256"), "main receipt")
    if scene != "solo":
        digest(r.get("far_receipt_sha256"), "far receipt")
    if scene in ("solo", "far"):
        require(r["receipt_sha256"] == r["main_receipt_sha256" if scene == "solo" else "far_receipt_sha256"], "primary receipt mismatch")
    return {key: r.get(key) for key in ("input_sha256", "receipt_sha256", "main_receipt_sha256", "far_receipt_sha256")}


def validate_storage(r, config, samples, v):
    mode = config["mode"]
    require(r.get("effective_engine_max_active") == 1, "wrong effective storage MaxActive")
    if r.get("stop_reason") == "time_budget":
        raise EvidenceError("needs_more_budget: incomplete storage workload", "needs_more_budget")
    require(samples, "no accepted storage rounds")
    clock = "step_ns" if mode == "campaign" else "submit_wait_ns"
    first_round = 1 if mode == "campaign" else 2
    for i, s in enumerate(samples):
        require(isinstance(s, dict), "storage sample must be an object")
        require(s.get("round") == i + first_round, "accepted round sequence mismatch")
        require(isinstance(s.get("plan_id"), str) and s["plan_id"], "missing accepted plan ID")
        require(s.get("owner_receipts") == config["units"] and s.get("input_members") == config["units"], "incomplete owner receipts")
        integer(s.get(clock), clock)
        digest(s.get("receipt_sha256"), "accepted-round receipt")
    require(r.get("last_accepted_round") == samples[-1]["round"], "last accepted round mismatch")
    require(r["receipt_sha256"] == samples[-1]["receipt_sha256"], "final receipt differs from last accepted round")
    semantic = {"input_sha256": r["input_sha256"], "receipt_sha256": r["receipt_sha256"],
                "stop_reason": r["stop_reason"], "last_accepted_round": r["last_accepted_round"],
                "attempted_round": r.get("attempted_round"),
                "accepted": [{k: s[k] for k in ("plan_id", "round", "receipt_sha256")} for s in samples]}
    if mode in ("growth", "capacity"):
        true_checks(v, ("accepted_rounds_checked",))
        if mode == "growth" or config["file"]:
            true_checks(v, ("reopen_latest_lookup_and_all_retained_results",))
    if mode in ("growth", "campaign"):
        require(r.get("stop_reason") == "rounds" and len(samples) == config["rounds"], "incomplete round workload")
        require(r.get("attempted_round") == samples[-1]["round"], "unexpected attempted round")
    if mode == "growth":
        require(v.get("capacity_reached") is False, "growth unexpectedly reached capacity")
    elif mode == "capacity":
        require(r.get("stop_reason") == "store_full", "capacity not reached: rounds limit is not an accepted capacity result")
        true_checks(v, ("refusal_has_no_side_effects", "observed_capacity_matches_reference_formula", "capacity_reached"))
        pred = object_at(r, "reference_budget_prediction")
        require(pred.get("expected_accepted_rounds") == len(samples), "capacity accepted count differs from prediction")
        refusal = object_at(r, "refusal")
        require(refusal.get("expected_error") == "worldtbs: retained ledger history full", "wrong capacity refusal; expected ErrStoreFull")
        true_checks(refusal, ("world_bytes_unchanged", "pending_bytes_unchanged", "retained_receipt_bytes_unchanged"))
        if config["file"]:
            true_checks(refusal, ("wal_head_bytes_unchanged",))
        require(r.get("attempted_round") == samples[-1]["round"] + 1 == refusal.get("attempted_round"), "capacity refusal round mismatch")
        stable_boundary = check_boundary(refusal.get("before"), refusal.get("after"), config["file"])
        semantic["capacity"] = {"accepted_count": len(samples), "prediction": pred,
                                "expected_error": refusal["expected_error"], "no_side_effects": True,
                                "stable_boundary": stable_boundary}
    elif mode == "recovery":
        true_checks(v, RECOVERY_CHECKS)
        require(r.get("stop_reason") == "recovered" and len(samples) == 1 and r.get("attempted_round") == 2, "incomplete recovery")
        x = object_at(r, "recovery")
        prefix = int(config["prefix"])
        require(x.get("requested_successful_owner_commits") == prefix == x.get("actual_successful_owner_commits"), "wrong recovery prefix length")
        owners = x.get("prefix_owner_ids")
        require(isinstance(owners, list) and len(owners) == prefix, "wrong prefix owners array length")
        require(all(type(o) is int and 1 <= o <= config["units"] for o in owners) and len(set(owners)) == prefix, "invalid prefix owners")
        digest(x.get("prefix_receipts_sha256"), "prefix receipt")
        require(x.get("pending_before_close") is True and x.get("complete_replay_compute_calls") == 0, "missing recovery/replay proof")
        require("effectsledger: controlled owner-commit prefix reached" in x.get("injected_error", ""), "wrong injected error")
        calls = object_at(x, "injection_api_calls")
        require(calls.get("commit_success_calls") == prefix and integer(calls.get("seal_effects_success_calls"), "successful seals", 1) > 0, "injection did not reach sealed prefix")
        require(digest(x.get("single_worker_memory_receipt_sha256"), "recovery oracle receipt") == r["receipt_sha256"], "recovery differs from single-worker oracle")
        stable_boundary = check_boundary(x.get("complete_replay_before"), x.get("complete_replay_after"), True)
        # Prefix IDs, prefix SHA, WAL/head SHA and commit scheduling are NOT
        # cross-process equality requirements. Only deterministic final state is.
        semantic["recovery"] = {"prefix_count": prefix, "stable_final_boundary": stable_boundary,
                                "single_worker_receipt": x["single_worker_memory_receipt_sha256"]}
    elif mode == "campaign":
        true_checks(v, CAMPAIGN_CHECKS)
        x = object_at(r, "campaign")
        require(not x.get("failed_step"), "campaign has a failed Step")
        require(x.get("effective_zone_and_compute_workers") == 2 and x.get("effective_max_active") == 1, "wrong campaign worker profile")
        require(x.get("save_call_count") == 13, "six-round campaign must make exactly 13 Save calls")
        check_saves(x.get("saves"), 13, x)
        initial = check_checkpoint(x.get("initial_checkpoint"), 1)
        checkpoints = [check_checkpoint(s.get("checkpoint"), 2) for s in samples]
        restored = check_checkpoint(x.get("restored_checkpoint"), 0)
        require((restored["bytes"], restored["sha256"]) == (checkpoints[-1]["bytes"], checkpoints[-1]["sha256"]), "Restore changed final checkpoint")
        require(x["save_bytes"] == x["initial_checkpoint"]["save_bytes"] + sum(s["checkpoint"]["save_bytes"] for s in samples), "campaign Save totals differ from boundaries")
        semantic["campaign"] = {"initial_checkpoint": initial, "checkpoints": checkpoints,
                                "restored_checkpoint": restored, "save_call_count": 13,
                                "save_bytes": x["save_bytes"], "workers": 2}
    return semantic


def validate_result(r, cell, config):
    require(isinstance(r, dict), "result is not a JSON object")
    schema = "worldtbs.effects.runtime.v1" if cell["tool"] == "effects" else "worldtbs.effects.storage.v1"
    require(r.get("schema") == schema, "wrong result schema")
    require(not r.get("error"), f"driver error: {r.get('error')}")
    require(r.get("gomaxprocs") == 2, "actual GOMAXPROCS differs from P=2")
    require(object_at(r, "config") == config, "returned config/mode differs from exact requested flags")
    require(isinstance(r.get("go_version"), str) and r["go_version"], "missing binary Go version")
    samples = r.get("samples")
    require(isinstance(samples, list), "samples is not an array")
    require(integer(r.get("sample_count"), "sample_count") == len(samples), "sample_count/raw array mismatch")
    digest(r.get("input_sha256"), "input")
    digest(r.get("receipt_sha256"), "final receipt")
    v = object_at(r, "verification")
    if cell["tool"] == "effects":
        return validate_runtime(r, config, samples, v)
    return validate_storage(r, config, samples, v)


def witness(tables, category, key, value, name):
    table = tables.setdefault(category, {})
    if key in table:
        require(table[key]["value"] == value, f"{category}: {name} differs from {table[key]['first_process']}")
        table[key]["comparisons"] += 1
    else:
        table[key] = {"value": value, "first_process": name, "comparisons": 0}


def cross_process(tables, cell, r, semantic, name):
    if cell["tool"] == "effects":
        key = (cell["shape"], cell["units"], cell["states"], cell["scenario"], cell["chain_hops"])
        witness(tables, "same_fixture_all_arms_groups_and_c", key, semantic, name)
        if cell["scenario"] != "solo":
            key = (cell["shape"], cell["units"], cell["states"], cell["chain_hops"])
            witness(tables, "far_across_scenes", key, (r["input_sha256"], r["far_receipt_sha256"]), name)
            if cell["scenario"] in ("mixed", "after"):
                witness(tables, "main_mixed_after", key, (r["input_sha256"], r["main_receipt_sha256"]), name)
    else:
        witness(tables, "storage_all_arms_and_groups", cell["id"], semantic, name)
        if cell["mode"] == "recovery":
            key = (cell["shape"], cell["units"], cell["states"])
            value = (r["input_sha256"], r["receipt_sha256"], semantic["recovery"]["stable_final_boundary"])
            witness(tables, "recovery_final_across_prefixes", key, value, name)


def nearest(values, q):
    ordered = sorted(values)
    return ordered[max(0, math.ceil(q * len(ordered)) - 1)]


def metrics(result, cell):
    samples = result["samples"]
    clock = "step_ns" if cell.get("mode") == "campaign" else "submit_wait_ns"
    values = [s[clock] for s in samples]
    out = {"p50_ns": nearest(values, .50), "p95_ns": nearest(values, .95),
           "mean_alloc_bytes": None, "mean_alloc_objects": None}
    if cell["tool"] == "effects":
        out["mean_alloc_bytes"] = statistics.fmean(s["alloc_bytes"] for s in samples)
        out["mean_alloc_objects"] = statistics.fmean(s["alloc_objects"] for s in samples)
        for key in ("main_ns", "main_submit_ns", "far_ns", "whole_sample_ns"):
            values = [s[key] for s in samples if s.get(key) is not None]
            if values:
                out[f"{key}_p50"] = nearest(values, .50)
                out[f"{key}_p95"] = nearest(values, .95)
    return out


def paired_metrics(baseline, candidate):
    out = {}
    for key in baseline:
        old, new = baseline[key], candidate[key]
        ratio = new / old if old not in (None, 0) and new is not None else None
        out[key] = {"baseline": old, "candidate": new, "candidate_over_baseline": ratio,
                    "change_rate": ratio - 1 if ratio is not None else None,
                    "change_percent": (ratio - 1) * 100 if ratio is not None else None}
    return out


def run_process(args, cell, group, arm, ordinal, env, binary_hashes, records, tables):
    name = f"g{group:02}-{cell['id']}-{arm}"
    dest = args.out / name
    dest.mkdir()
    scratch = args.scratch / name  # Do not create: file driver requires nonexistent leaf.
    config = process_config(cell, args, scratch)
    binary = (args.baseline_bin if arm == "baseline" else args.candidate_bin) / cell["tool"]
    argv = [str(binary), *flags_for(config)]
    rec = {"schema": SCHEMA, "name": name, "cell": cell, "group": group, "arm": arm,
           "ordinal": ordinal, "argv": argv, "cwd": str(ROOT), "fixed_env": FIXED_ENV,
           "unset_env": ["GODEBUG"], "binary_sha256": binary_hashes[arm][cell["tool"]],
           "started_utc": utc(), "load_before": os.getloadavg(), "status": "not_started",
           "exit_code": None, "result": None, "scratch_dir": config.get("dir") or None}
    start = time.monotonic()
    try:
        require(not scratch.exists(), "scratch leaf unexpectedly exists")
        require(sha_file(binary) == rec["binary_sha256"], "binary changed before process")
        cpu_before = resource.getrusage(resource.RUSAGE_CHILDREN)
        child_start = time.monotonic()
        try:
            with (dest / "stdout.json").open("xb") as stdout, (dest / "stderr.txt").open("xb") as stderr:
                child = sp.run(argv, cwd=ROOT, env=env, stdout=stdout, stderr=stderr, timeout=args.process_timeout)
            rec["exit_code"] = child.returncode
        except sp.TimeoutExpired as e:
            raise EvidenceError("process timeout; child killed and partial evidence retained", "process_timeout") from e
        finally:
            cpu_after = resource.getrusage(resource.RUSAGE_CHILDREN)
            rec.update(wall_s=time.monotonic() - child_start,
                       process_cpu_user_s=cpu_after.ru_utime - cpu_before.ru_utime,
                       process_cpu_system_s=cpu_after.ru_stime - cpu_before.ru_stime,
                       cpu_scope="whole child including setup/warmup/verification; NOT hot-clock CPU",
                       load_after=os.getloadavg())
        raw = (dest / "stdout.json").read_bytes()
        rec["stdout_sha256"] = sha_bytes(raw)
        rec["stderr_sha256"] = sha_file(dest / "stderr.txt")
        rec["result"] = strict_json(raw)
        require(sha_file(binary) == rec["binary_sha256"], "binary changed during process")
        require(rec["exit_code"] == 0, f"unexpected driver exit {rec['exit_code']}: {rec['result'].get('error') if isinstance(rec['result'], dict) else ''}")
        semantic = validate_result(rec["result"], cell, config)
        cross_process(tables, cell, rec["result"], semantic, name)
        rec["semantic_witness"] = semantic
        rec["status"] = "validated"
    except BaseException as e:
        rec["status"] = getattr(e, "status", "interrupted" if isinstance(e, KeyboardInterrupt) else "process_failed")
        rec["error"] = f"{type(e).__name__}: {e}"
        raise
    finally:
        rec["record_wall_s"] = time.monotonic() - start
        rec.setdefault("load_after", os.getloadavg())
        for filename, key in (("stdout.json", "stdout_sha256"), ("stderr.txt", "stderr_sha256")):
            if (dest / filename).is_file():
                rec[key] = sha_file(dest / filename)
        save_json(dest / "process.json", rec)
        records.append(rec)
        with (args.out / "index.jsonl").open("a", encoding="utf-8") as f:
            f.write(json.dumps({k: v for k, v in rec.items() if k not in ("result", "semantic_witness")}, ensure_ascii=False, allow_nan=False) + "\n")
        print(f"{name}: {rec['status']} rc={rec['exit_code']} wall={rec.get('wall_s', 0):.2f}s", flush=True)
    return rec


def parse_args():
    p = argparse.ArgumentParser(description=__doc__)
    for flag in ("baseline-bin", "candidate-bin", "baseline-manifest", "out", "scratch"):
        p.add_argument("--" + flag, type=Path, required=True)
    p.add_argument("--suite", choices=("smoke", "runtime", "scale", "fairness"), required=True)
    p.add_argument("--groups", type=int, default=3)
    p.add_argument("--samples", type=int, default=100)
    p.add_argument("--warmup", type=int, default=3)
    p.add_argument("--budget", type=float, default=60, help="driver wall budget, including between-sample/round checks")
    p.add_argument("--process-timeout", type=float, default=240, help="whole child timeout; fixed per-operation timeout remains 60s")
    a = p.parse_args()
    if not (1 <= a.groups <= 12 and 1 <= a.samples <= 100000 and 0 <= a.warmup <= 10000 and
            math.isfinite(a.budget) and 0 < a.budget <= 3600 and
            math.isfinite(a.process_timeout) and 0 < a.process_timeout <= 7200):
        p.error("bounded groups/samples/warmup/budget/process-timeout required")
    for key in ("baseline_bin", "candidate_bin", "baseline_manifest", "out", "scratch"):
        path = getattr(a, key)
        if key in ("out", "scratch") and (path.exists() or path.is_symlink()):
            p.error(f"{key} must be an entirely new path")
        setattr(a, key, path.resolve())
    if a.out.is_relative_to(a.scratch) or a.scratch.is_relative_to(a.out):
        p.error("out and scratch must be distinct, non-nested new paths")
    if a.baseline_bin == a.candidate_bin:
        p.error("baseline and candidate binary directories must be distinct")
    for base in (a.baseline_bin, a.candidate_bin):
        for tool in TOOLS:
            if not (base / tool).is_file() or not os.access(base / tool, os.X_OK):
                p.error(f"missing executable: {base / tool}")
    if not a.baseline_manifest.is_file():
        p.error("baseline manifest must be the prior baseline/metadata.json")
    return a


def main():
    args = parse_args()
    commands, records, pairs, tables = [], [], [], {}
    cells = make_cells(args.suite)
    expected_pairs = len(cells) * args.groups
    # Read diff before creating any output so the evidence cannot include itself.
    manifest_bytes = args.baseline_manifest.read_bytes()
    manifest = strict_json(manifest_bytes)
    require(isinstance(manifest, dict) and manifest.get("schema") == "worldtbs.effects.runner.v1" and
            manifest.get("suite") == "baseline", "expected frozen prior baseline/metadata.json")
    old_hashes = object_at(manifest, "binary_sha256")
    hashes = {arm: {tool: sha_file(base / tool) for tool in TOOLS}
              for arm, base in (("baseline", args.baseline_bin), ("candidate", args.candidate_bin))}
    for tool in TOOLS:
        require(digest(old_hashes.get(tool), f"baseline manifest {tool}") == hashes["baseline"][tool],
                f"baseline {tool} SHA differs from previous frozen manifest")
    sources = source_hashes(commands, (args.out, args.scratch))
    drivers = check_driver_sources(manifest, sources)
    diffs = candidate_diff(commands)
    head = git(["rev-parse", "HEAD"], commands).decode().strip()
    status = git(["status", "--porcelain=v1", "--untracked-files=all"], commands).decode(errors="replace")
    env = dict(os.environ, **FIXED_ENV)
    env.pop("GODEBUG", None)
    runner_sha = sha_file(Path(__file__))
    args.out.mkdir(parents=True, exist_ok=False)
    args.scratch.mkdir(parents=True, exist_ok=False)
    save_bytes(args.out / "baseline-manifest.json", manifest_bytes)
    for name, data in diffs.items():
        save_bytes(args.out / name, data)
    meta = {"schema": SCHEMA, "started_utc": utc(), "runner_argv": [sys.executable, *sys.argv],
            "root": str(ROOT), "suite": args.suite, "groups": args.groups, "samples": args.samples,
            "warmup": args.warmup, "budget_s": args.budget, "process_timeout_s": args.process_timeout,
            "per_operation_timeout_s": 60, "cells": cells, "expected_paired_count": expected_pairs,
            "expected_process_count": 2 * expected_pairs, "group_order": "1-based odd baseline/candidate, even candidate/baseline; adjacent per cell",
            "fixed_env": FIXED_ENV, "unset_env": ["GODEBUG"], "offline": True,
            "baseline_manifest": str(args.baseline_manifest), "baseline_manifest_sha256": sha_bytes(manifest_bytes),
            "binary_sha256": hashes, "candidate_git_head": head, "candidate_git_status": status,
            "candidate_source_sha256": sources, "baseline_source_sha256": manifest.get("source_sha256"),
            "unchanged_driver_go_sha256": drivers, "runner_sha256": runner_sha,
            "diff_sha256": {name: sha_bytes(data) for name, data in diffs.items()},
            "provenance_commands": list(commands), "platform": platform.platform(), "uname": list(platform.uname()),
            "cpu_count": os.cpu_count(), "python": sys.version, "scratch": str(args.scratch),
            "limits": LIMITS, "lock": "caller-owned serial.py; this runner never acquires another lock",
            "build_provenance": "hashes do not prove candidate binary was built from this tree; caller must freeze its build evidence"}
    save_json(args.out / "metadata.json", meta)
    failure = None
    try:
        for group in range(1, args.groups + 1):
            arms = ("baseline", "candidate") if group % 2 else ("candidate", "baseline")
            for cell in cells:
                results = {}
                for arm in arms:
                    results[arm] = run_process(args, cell, group, arm, len(records) + 1, env, hashes, records, tables)
                old, new = results["baseline"], results["candidate"]
                require(old["semantic_witness"] == new["semantic_witness"], "adjacent pair semantic mismatch")
                pairs.append({"group": group, "cell": cell, "arm_order": list(arms),
                              "baseline_process": old["name"], "candidate_process": new["name"],
                              "baseline_samples": len(old["result"]["samples"]), "candidate_samples": len(new["result"]["samples"]),
                              "semantic_equal": True, "semantic_witness": old["semantic_witness"],
                              "metrics": paired_metrics(metrics(old["result"], cell), metrics(new["result"], cell)),
                              "clock": "Step" if cell.get("mode") == "campaign" else "Submit-to-Wait: main for solo, far for non-solo runtime; accepted/resumed round for storage",
                              "allocation_scope": old["result"].get("metric_scope", "not measured by storage CLI; mean allocations are null")})
        require(len(pairs) == expected_pairs and len(records) == 2 * expected_pairs, "actual paired/process count differs from expected matrix")
        final_sources = source_hashes(commands, (args.out, args.scratch))
        require(sources == final_sources and sha_file(Path(__file__)) == runner_sha, "candidate source changed during paired run")
        for arm, base in (("baseline", args.baseline_bin), ("candidate", args.candidate_bin)):
            require(hashes[arm] == {tool: sha_file(base / tool) for tool in TOOLS}, "binary changed during suite")
    except BaseException as e:
        failure = {"status": getattr(e, "status", "interrupted" if isinstance(e, KeyboardInterrupt) else "failed"),
                   "error": f"{type(e).__name__}: {e}"}
    success = failure is None and len(pairs) == expected_pairs and len(records) == 2 * expected_pairs and all(r["status"] == "validated" for r in records)
    comparisons = {category: {"unique_keys": len(table), "matched_comparisons": sum(x["comparisons"] for x in table.values())}
                   for category, table in tables.items()}
    summary = {"schema": SCHEMA, "suite": args.suite, "pairs": pairs, "actual_paired_count": len(pairs),
               "expected_paired_count": expected_pairs, "complete": success, "failure": failure,
               "comparisons": comparisons, "limits": LIMITS, "production_performance_accepted": False,
               "statistics": "per-process nearest-rank p50/p95, arithmetic mean hot allocations; candidate/baseline and (ratio-1); no pooled/censored samples, no SLO assertion"}
    save_json(args.out / "pair-summary.json", summary)
    save_json(args.out / "complete.json", {"schema": SCHEMA, "completed_utc": utc(), "complete": success,
              "status": "complete" if success else failure["status"] if failure else "incomplete",
              "actual_paired_count": len(pairs), "expected_paired_count": expected_pairs,
              "actual_process_count": len(records), "expected_process_count": 2 * expected_pairs,
              "validated_process_count": sum(r["status"] == "validated" for r in records),
              "all_exit_zero": bool(records) and all(r["exit_code"] == 0 for r in records),
              "failure": failure, "comparisons": comparisons, "binary_sha256": hashes,
              "post_metadata_provenance_commands": commands[len(meta["provenance_commands"]):],
              "production_performance_accepted": False})
    print(f"{'complete' if success else 'FAILED'}: {len(pairs)}/{expected_pairs} pairs; evidence {args.out}", flush=True)
    if failure:
        print(failure["error"], file=sys.stderr)
    return 0 if success else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (Exception, KeyboardInterrupt) as exc:
        print(f"compare_effects: {type(exc).__name__}: {exc}", file=sys.stderr)
        sys.exit(1)
