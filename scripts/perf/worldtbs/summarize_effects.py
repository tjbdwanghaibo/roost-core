#!/usr/bin/env python3
"""Summarize saved v2 process.json files; independent processes are summary units.

Never pools percentiles from different processes into an apparent request-level
confidence interval. All requested output paths must be new; raw evidence stays.
"""
import argparse
import csv
import hashlib
import json
from pathlib import Path
import statistics as st


def med(xs):
    return st.median(xs) if xs else None


def quantile_summary(rs, path):
    xs = []
    for r in rs:
        v = r
        for key in path:
            v = v.get(key, {}) if isinstance(v, dict) else None
        if isinstance(v, (int, float)):
            xs.append(v / 1e6)
    return (med(xs), min(xs) if xs else None, max(xs) if xs else None)


def milliseconds(value):
    return value / 1e6 if isinstance(value, (int, float)) else None


def summarize(paths, allow_partial=False):
    groups, storage, diagnostics, failures, suites = {}, [], [], [], []
    if len({p.resolve() for p in paths}) != len(paths):
        raise ValueError("duplicate input suite paths")
    for path in paths:
        if not path.is_dir():
            raise ValueError(f"missing suite directory: {path}")
        files = sorted(path.glob("*/process.json"))
        complete_path = path / "complete.json"
        complete = json.loads(complete_path.read_text()) if complete_path.is_file() else None
        valid = bool(files and complete and complete.get("all_exit_zero") is True and complete.get("processes") == len(files))
        if not allow_partial and not valid:
            raise ValueError(f"suite missing complete successful process evidence: {path}")
        suites.append({"path": str(path), "processes_found": len(files), "complete_verified": valid})
        for file in files:
            p = json.loads(file.read_text())
            if p.get("exit_code") != 0:
                failures.append({"path": str(file), "exit_code": p.get("exit_code"), "error": p.get("error")})
                continue
            r = p.get("result")
            if not isinstance(r, dict):
                raise ValueError(f"missing result: {file}")
            if r.get("sample_count") != len(r.get("samples", [])):
                raise ValueError(f"inconsistent sample count: {file}")
            c = r["config"]
            if r["schema"] == "worldtbs.effects.runtime.v1":
                if r.get("diagnostic"):
                    stages = {}
                    for name in ("begin", "seal_effects", "commit"):
                        xs = [s["stages"][name]["sum_ns"] / 1e6 for s in r["samples"] if s.get("stages")]
                        cs = [s["stages"][name]["count"] for s in r["samples"] if s.get("stages")]
                        stages[name] = {"median_sum_ms": med(xs), "median_calls": med(cs)}
                    diagnostics.append({"path": str(file), "config": c, "samples": len(r["samples"]), "stage_sums_overlap": stages,
                                        "warning": "diagnostic only; stage intervals overlap across workers; never add them as wall-time percentages"})
                    continue
                key = tuple(c[k] for k in ("shape", "units", "states", "scenario", "chain_hops", "p", "z", "c"))
                groups.setdefault(key, []).append((p, r, str(file)))
            elif r["schema"] == "worldtbs.effects.storage.v1":
                times = [s.get("step_ns", s.get("submit_wait_ns", 0)) / 1e6 for s in r["samples"]]
                last = r["samples"][-1] if r["samples"] else {}
                row = {"path": str(file), "mode": c["mode"], "shape": c["shape"], "units": c["units"], "states": c["states"],
                       "file": c.get("file", False) or c["mode"] != "capacity", "no_orders": c.get("no_orders", False),
                       "prefix": c.get("prefix"), "accepted_samples": len(times), "stop_reason": r["stop_reason"],
                       "last_accepted_round": r.get("last_accepted_round"), "attempted_round": r.get("attempted_round"),
                       "first_ms": times[0] if times else None, "last_ms": times[-1] if times else None, "median_ms": med(times),
                       "max_ms": max(times) if times else None, "final_wal_bytes": last.get("bytes", {}).get("wal_bytes"),
                       "reopen_ms": milliseconds(r.get("reopen_ns")), "verification": r["verification"],
                       "budget_prediction": r.get("reference_budget_prediction"), "sample_times_ms": times}
                if r.get("refusal"):
                    row["refusal"] = r["refusal"]
                if r.get("recovery"):
                    row["recovery"] = r["recovery"]
                    row["reopen_ms"] = milliseconds(r["recovery"].get("file_reopen_ns"))
                if r.get("campaign"):
                    x = r["campaign"]
                    row["campaign"] = x
                    row["checkpoint_bytes"] = last.get("checkpoint", {}).get("bytes")
                    row["reopen_ms"] = milliseconds(x.get("file_reopen_ns"))
                    row["restore_ms"] = milliseconds(x.get("campaign_restore_ns"))
                    row["ordinary_step_median_ms"] = med(times[1:])
                storage.append(row)
            else:
                raise ValueError(f"unknown schema: {file}")
    runtime = []
    for key, entries in sorted(groups.items()):
        rs = [x[1] for x in entries]
        row = dict(zip(("shape", "units", "states", "scenario", "chain_hops", "p", "z", "c"), key))
        row.update({"processes": len(rs), "samples_per_process": [r["sample_count"] for r in rs],
                    "stop_reasons": [r["stop_reason"] for r in rs], "sources": [x[2] for x in entries]})
        for summary in ("primary", "main", "main_submit", "whole_sample"):
            for q in ("p50_ns", "p95_ns", "p99_ns"):
                v, lo, hi = quantile_summary(rs, ("summary", summary, q))
                name = f"{summary}_{q[:-3]}_ms"
                row[name], row[name+"_min"], row[name+"_max"] = v, lo, hi
        row["hot_alloc_bytes_per_sample_process_median"] = med([st.mean(s["alloc_bytes"] for s in r["samples"]) for r in rs])
        row["hot_alloc_objects_per_sample_process_median"] = med([st.mean(s["alloc_objects"] for s in r["samples"]) for r in rs])
        row["hot_gc_cycles_total"] = sum(s["gc_cycles"] for r in rs for s in r["samples"])
        row["whole_child_cpu_seconds_median"] = med([x[0]["process_cpu_user_s"] + x[0]["process_cpu_system_s"] for x in entries])
        row["whole_child_wall_seconds_median"] = med([x[0]["wall_s"] for x in entries])
        row["input_sha256"] = rs[0]["input_sha256"]
        row["receipt_sha256"] = rs[0]["receipt_sha256"]
        if any(r["input_sha256"] != row["input_sha256"] or r["receipt_sha256"] != row["receipt_sha256"] for r in rs):
            raise ValueError("digest changed across summarized same-cell processes")
        runtime.append(row)
    if failures and not allow_partial:
        raise ValueError(f"failed process evidence present: {failures}")
    return {"schema": "worldtbs.effects.summary.v1", "suite_completion": suites, "partial_allowed": allow_partial,
            "summarizer_sha256": hashlib.sha256(Path(__file__).read_bytes()).hexdigest(), "unit_of_summary": "independent process; reported percentile is median of process percentiles, ranges are observed process range, not confidence intervals",
            "runtime": runtime, "storage": storage, "diagnostics": diagnostics, "failures": failures,
            "production_performance_accepted": False}


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("paths", nargs="+", type=Path)
    p.add_argument("--out", required=True, type=Path)
    p.add_argument("--allow-partial", action="store_true", help="diagnostic only; permit unfinished suites or recorded failures")
    a = p.parse_args()
    if a.out.exists():
        p.error("output directory must be new")
    result = summarize(a.paths, a.allow_partial)
    a.out.mkdir(parents=True)
    (a.out / "summary.json").write_text(json.dumps(result, ensure_ascii=False, indent=2)+"\n")
    cols = ["shape", "units", "states", "scenario", "chain_hops", "c", "processes", "samples_per_process", "primary_p50_ms", "primary_p95_ms", "primary_p95_ms_min", "primary_p95_ms_max", "primary_p99_ms", "main_p50_ms", "main_submit_p50_ms", "hot_alloc_bytes_per_sample_process_median", "hot_alloc_objects_per_sample_process_median"]
    with (a.out / "runtime.csv").open("x", newline="") as f:
        w = csv.DictWriter(f, fieldnames=cols, extrasaction="ignore", lineterminator="\n")
        w.writeheader()
        w.writerows(result["runtime"])
    print(json.dumps({"runtime_cells": len(result["runtime"]), "storage_processes": len(result["storage"]), "diagnostic_processes": len(result["diagnostics"]), "failed_processes": len(result["failures"]), "out": str(a.out)}, ensure_ascii=False))


if __name__ == "__main__":
    main()
