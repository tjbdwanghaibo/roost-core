#!/usr/bin/env python3
"""Fail-closed revalidation, process-level summary and archival of two FINISHED labs.

No Go, tests, benchmarks, subprocesses, locks, deletion or binary execution.
Run once after all writers have stopped. A partial output is never reusable.
"""
import argparse
import csv
import datetime as dt
import gzip
import hashlib
import importlib.util
import json
import math
from pathlib import Path
import statistics
import sys
import tarfile
from types import SimpleNamespace

sys.dont_write_bytecode = True
HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[2]
SCHEMA = "worldtbs.effects.comparison-summary.v1"
# groups, runtime samples, warmup, expected pairs, expected processes
SUITES = {"smoke": (1, 2, 1, 19, 38), "runtime": (3, 100, 3, 72, 144),
          "scale": (1, 5, 1, 8, 16), "fairness": (2, 20, 1, 28, 56),
          "storage": (1, 1, 1, 10, 20)}
GO_VERSION = "go1.27.3"
SOURCE_CHANGES = {"gameplay/worldtbs/effects_cache.go", "gameplay/worldtbs/effects_cache_empty_test.go"}
LOG_KINDS = ("build", "generated", "smoke", "matrix", "empty-build", "empty-matrix")
PROFILE_ROOTS = ("gameplay/worldtbs/", "gameplay/skill/combat/", "scripts/perf/worldtbs/")
LIMITS = ("Independent processes, not pooled requests. Medians/min/max are observed process statistics, "
          "not confidence intervals or production SLOs. Diagnostic profiles are excluded from latency tables. "
          "Source hashes identify snapshots, NOT build provenance; scripts/logs are retained for human verification.")


def require(ok, message):
    if not ok:
        raise ValueError(message)


def sha_stream(f):
    h = hashlib.sha256()
    for block in iter(lambda: f.read(1024 * 1024), b""):
        h.update(block)
    return h.hexdigest()


def file_sha(path):
    with path.open("rb") as f:
        return sha_stream(f)


def stable_stat(path):
    require(not path.is_symlink() and path.is_file(), f"regular non-symlink file required: {path}")
    s = path.stat()
    return (s.st_dev, s.st_ino, s.st_size, s.st_mtime_ns, s.st_ctime_ns)


class Inputs:
    """Freeze content + stat/inventory; refuse any changed input during packaging."""
    def __init__(self):
        self.files = {}
        self.trees = {}
        self.selected_logs = {}

    def track(self, path):
        path = Path(path).absolute()
        before = stable_stat(path)
        if path in self.files:
            require(before == self.files[path]["stat"], f"input changed or still running: {path}")
            return self.files[path]
        digest = file_sha(path)
        require(before == stable_stat(path), f"input changed while hashing: {path}")
        item = {"stat": before, "sha256": digest, "bytes": before[2]}
        self.files[path] = item
        return item

    def read(self, path):
        path = Path(path).absolute()
        info = self.track(path)
        data = path.read_bytes()
        require(hashlib.sha256(data).hexdigest() == info["sha256"] and stable_stat(path) == info["stat"],
                f"input changed while reading: {path}")
        return data

    def json(self, path):
        value = C.strict_json(self.read(path))
        require(isinstance(value, dict), f"JSON object required: {path}")
        return value

    def lines(self, path):
        rows = [C.strict_json(line) for line in self.read(path).splitlines() if line.strip()]
        require(all(isinstance(x, dict) for x in rows), f"JSONL objects required: {path}")
        return rows

    def tree(self, root):
        root = Path(root).absolute()
        require(root.is_dir() and not root.is_symlink(), f"missing/unsafe finished evidence tree: {root}")
        paths = []
        for path in sorted(root.rglob("*")):
            require(not path.is_symlink(), f"symlink in evidence tree: {path}")
            require(path.is_file() or path.is_dir(), f"special file in evidence tree: {path}")
            if path.is_file():
                relative = path.relative_to(root)
                require(not set(relative.parts) & {"tmp", "bin", "candidate-bin", "cache", "__pycache__"}
                        and path.suffix not in (".pyc", ".tmp") and path.name not in ("effects", "effectsledger"),
                        f"binary/cache/tmp is not archival evidence: {path}")
                self.track(path)
                paths.append(path)
        require(paths, f"empty evidence tree: {root}")
        names = tuple(str(p.relative_to(root)) for p in paths)
        if root in self.trees:
            require(names == self.trees[root], f"tree changed: {root}")
        self.trees[root] = names
        return paths

    def audit(self):
        prefixes = tuple(f"tbs-effects-cache-{kind}-" for kind in LOG_KINDS)
        for root, expected in self.selected_logs.items():
            found = tuple(sorted(p.name for p in root.iterdir() if p.is_dir() and p.name.startswith(prefixes)))
            require(found == expected, "new/removed matching log attempt during packaging; writers must stop")
        for root, expected in self.trees.items():
            found = tuple(str(p.relative_to(root)) for p in sorted(root.rglob("*")) if p.is_file())
            require(found == expected, f"evidence inventory changed: {root}")
        for path, item in self.files.items():
            require(stable_stat(path) == item["stat"] and file_sha(path) == item["sha256"],
                    f"input changed after validation; do not archive running evidence: {path}")


def save_json(path, value):
    with path.open("x", encoding="utf-8") as f:
        json.dump(value, f, indent=2, sort_keys=True, ensure_ascii=False, allow_nan=False)
        f.write("\n")


def save_text(path, value):
    with path.open("x", encoding="utf-8") as f:
        f.write(value)


def load_validator(inputs):
    path = HERE / "compare_effects.py"
    digest = inputs.track(path)["sha256"]
    spec = importlib.util.spec_from_file_location("effects_comparison_validator", path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)  # __main__ guard is NOT entered; static functions only.
    return module, digest


def sources_only(table):
    require(isinstance(table, dict), "missing source hash table")
    for name, value in table.items():
        C.digest(value, f"source {name}")
    return {k: v for k, v in table.items() if k.endswith(".go") or k in ("go.mod", "go.sum")}


def comparison_counts(tables):
    return {category: {"unique_keys": len(table), "matched_comparisons": sum(x["comparisons"] for x in table.values())}
            for category, table in tables.items()}


def check_observations(rec):
    for key in ("wall_s", "process_cpu_user_s", "process_cpu_system_s"):
        value = rec.get(key)
        require(type(value) in (int, float) and math.isfinite(value) and value >= 0, f"invalid child observation {key}")
    for key in ("load_before", "load_after"):
        values = rec.get(key)
        require(isinstance(values, list) and len(values) == 3 and
                all(type(x) in (int, float) and math.isfinite(x) and x >= 0 for x in values), f"invalid load observation: {key}")


def check_binary(inputs, path, expected):
    C.digest(expected, "binary hash")
    require(inputs.track(path)["sha256"] == expected, f"binary bytes do not match frozen evidence: {path}")


def reconstruct_pair(cell, group, arms, old, new):
    require(old["semantic_witness"] == new["semantic_witness"], "raw adjacent pair semantics differ")
    return {"group": group, "cell": cell, "arm_order": list(arms),
            "baseline_process": old["name"], "candidate_process": new["name"],
            "baseline_samples": len(old["result"]["samples"]), "candidate_samples": len(new["result"]["samples"]),
            "semantic_equal": True, "semantic_witness": old["semantic_witness"],
            "metrics": C.paired_metrics(C.metrics(old["result"], cell), C.metrics(new["result"], cell)),
            "clock": "Step" if cell.get("mode") == "campaign" else "Submit-to-Wait: main for solo, far for non-solo runtime; accepted/resumed round for storage",
            "allocation_scope": old["result"].get("metric_scope", "not measured by storage CLI; mean allocations are null")}


def validate_storage_files(inputs, lab, rec, config):
    r = rec["result"]
    mode = config["mode"]
    if mode == "capacity" and not config["file"]:
        require(config["dir"] == "" and rec["scratch_dir"] is None, "memory capacity unexpectedly has a directory")
        return
    leaf = Path(config["dir"])
    require(leaf == lab / "storage-artifacts" / rec["name"], "storage scratch is not unique to arm/group")
    wal, head = leaf / "ledger/ledger.wal", leaf / "ledger/ledger.head"
    wi, hi = inputs.track(wal), inputs.track(head)
    last_bytes = r["samples"][-1].get("bytes")
    require(last_bytes == {"wal_bytes": wi["bytes"], "head_bytes": hi["bytes"]}, "retained WAL/head size differs from report")
    if mode in ("capacity", "recovery"):
        boundary = r["refusal"]["after"] if mode == "capacity" else r["recovery"]["complete_replay_after"]
        require(boundary["wal_sha256"] == wi["sha256"] and boundary["head_sha256"] == hi["sha256"],
                "retained final WAL/head differs from within-arm proof")
    if mode == "campaign":
        x = r["campaign"]
        require(Path(x["checkpoint_path"]) == leaf / "checkpoint.json" and Path(x["ledger_dir"]) == leaf / "ledger", "wrong campaign artifact paths")
        info = inputs.track(leaf / "checkpoint.json")
        require((info["bytes"], info["sha256"]) == (x["restored_checkpoint"]["bytes"], x["restored_checkpoint"]["sha256"]),
                "retained checkpoint differs from restored checkpoint")


def validate_suite(inputs, label, lab, suite, validator_sha, global_tables):
    path = lab / suite
    require((path / "complete.json").is_file(), f"suite is unfinished: {path}")
    m = inputs.json(path / "metadata.json")
    done = inputs.json(path / "complete.json")
    saved = inputs.json(path / "pair-summary.json")
    index = inputs.lines(path / "index.jsonl")
    groups, samples, warmup, expected_pairs, expected_processes = SUITES[suite]
    cells = C.make_cells(suite)
    for obj in (m, done, saved):
        require(obj.get("schema") == C.SCHEMA, f"wrong paired schema in {path}")
        require(obj.get("expected_paired_count") == expected_pairs, f"wrong expected pair count: {path}")
    require(m.get("suite") == suite == saved.get("suite") and m.get("cells") == cells, "suite/matrix mismatch")
    require(m.get("root") == str(ROOT), "measurement source root differs from this worktree")
    require((m.get("groups"), m.get("samples"), m.get("warmup")) == (groups, samples, warmup), "unexpected sample/group/warmup settings")
    require(m.get("runner_sha256") == validator_sha, "validator/runner bytes differ from measurement runner")
    require(m.get("fixed_env") == C.FIXED_ENV and m.get("unset_env") == ["GODEBUG"] and m.get("offline") is True, "wrong paired fixed environment")
    require(m.get("per_operation_timeout_s") == 60 and m.get("process_timeout_s") == 240, "unexpected timeout configuration")
    require(Path(m["scratch"]) == lab / f"{suite}-artifacts", "unexpected suite scratch root")
    for obj in (done, saved):
        require(obj.get("complete") is True and obj.get("failure") is None and obj.get("actual_paired_count") == expected_pairs,
                f"incomplete/failed paired suite: {path}")
        require(obj.get("production_performance_accepted") is False, "unexpected production acceptance claim")
    require(done.get("status") == "complete" and done.get("all_exit_zero") is True and
            done.get("actual_process_count") == done.get("expected_process_count") == done.get("validated_process_count") == expected_processes,
            "complete/process count inconsistency")
    require(m.get("expected_process_count") == expected_processes and len(index) == expected_processes, "metadata/index count mismatch")
    require(done.get("binary_sha256") == m.get("binary_sha256"), "complete/metadata binary hashes differ")
    frozen = inputs.json(path / "baseline-manifest.json")
    require(frozen.get("schema") == "worldtbs.effects.runner.v1" and frozen.get("suite") == "baseline", "wrong old baseline manifest")
    require(inputs.track(path / "baseline-manifest.json")["sha256"] == m["baseline_manifest_sha256"], "baseline manifest hash mismatch")
    require(inputs.track(Path(m["baseline_manifest"]))["sha256"] == m["baseline_manifest_sha256"], "original frozen baseline manifest changed")
    require(m["binary_sha256"]["baseline"] == frozen["binary_sha256"] and m["baseline_source_sha256"] == frozen["source_sha256"], "baseline binary/source identity mismatch")
    sources = sources_only(m["candidate_source_sha256"])
    drivers = C.check_driver_sources(frozen, sources)
    require(drivers == m["unchanged_driver_go_sha256"], "driver-source table differs from reconstructed frozen source check")
    driver_files = lambda table: {k: v for k, v in table.items() if k.startswith(C.DRIVER_ROOTS) and k.endswith(".go")}
    require(driver_files(sources) == driver_files(frozen["source_sha256"]), "leaf CLI/fixture source (including tests) changed from old baseline")
    for name, value in m["diff_sha256"].items():
        require(name in {"candidate-git.diff", "candidate-index.diff", "candidate-worktree.diff", "candidate-untracked.diff"}, "unexpected diff member")
        require(inputs.track(path / name)["sha256"] == value, "candidate diff hash mismatch")
    require(len(m["diff_sha256"]) == 4, "missing full candidate diff components")
    args = SimpleNamespace(samples=samples, warmup=warmup, budget=m["budget_s"])
    expected_names, records, pairs, local = [], {}, [], {}
    ordinal = 0
    for group in range(1, groups + 1):
        arms = ("baseline", "candidate") if group % 2 else ("candidate", "baseline")
        for cell in cells:
            by_arm = {}
            for arm in arms:
                name = f"g{group:02}-{cell['id']}-{arm}"
                expected_names.append(name)
                leaf = path / name
                rec = inputs.json(leaf / "process.json")
                ordinal += 1
                require(rec.get("schema") == C.SCHEMA and rec.get("name") == name and rec.get("cell") == cell and
                        rec.get("group") == group and rec.get("arm") == arm and rec.get("ordinal") == ordinal, "process identity/order mismatch")
                require(rec.get("status") == "validated" and rec.get("exit_code") == 0 and not rec.get("error"), "failed process in complete suite")
                require(index[ordinal - 1] == {k: v for k, v in rec.items() if k not in ("result", "semantic_witness")}, "index and process record differ")
                require(rec.get("fixed_env") == C.FIXED_ENV and rec.get("unset_env") == ["GODEBUG"] and rec.get("cwd") == str(ROOT), "per-process environment/cwd differs")
                check_observations(rec)
                raw = inputs.json(leaf / "stdout.json")
                require(raw == rec.get("result"), "process.result differs from raw stdout")
                for filename, key in (("stdout.json", "stdout_sha256"), ("stderr.txt", "stderr_sha256")):
                    require(inputs.track(leaf / filename)["sha256"] == rec.get(key), f"{key} mismatch")
                require(raw.get("go_version") == GO_VERSION, "all old/new raw reports must use go1.27.3")
                config = C.process_config(cell, args, lab / f"{suite}-artifacts" / name)
                argv = rec.get("argv")
                require(isinstance(argv, list) and len(argv) > 1 and argv[1:] == C.flags_for(config), "full process argv differs from reconstructed configuration")
                binary = Path(argv[0])
                require(binary.name == cell["tool"], "wrong binary tool")
                if arm == "candidate":
                    require(binary == lab / "candidate-bin" / cell["tool"], "wrong candidate binary path")
                binary_sha = m["binary_sha256"][arm][cell["tool"]]
                require(rec.get("binary_sha256") == binary_sha, "per-process binary SHA mismatch")
                check_binary(inputs, binary, binary_sha)
                semantic = C.validate_result(raw, cell, config)
                require(semantic == rec.get("semantic_witness"), "recorded semantic witness differs from raw reconstruction")
                C.cross_process(local, cell, raw, semantic, name)
                C.cross_process(global_tables, cell, raw, semantic, f"{label}/{suite}/{name}")
                if suite == "storage":
                    validate_storage_files(inputs, lab, rec, config)
                records[name] = rec
                by_arm[arm] = rec
            pairs.append(reconstruct_pair(cell, group, arms, by_arm["baseline"], by_arm["candidate"]))
    require(set(p.name for p in path.iterdir() if p.is_dir()) == set(expected_names), "extra/missing process directories")
    require(len(pairs) == expected_pairs and len(records) == expected_processes, "actual validated counts differ")
    require(saved.get("pairs") == pairs, "saved pair-summary differs from full raw reconstruction")
    counts = comparison_counts(local)
    require(saved.get("comparisons") == counts == done.get("comparisons"), "cross-process comparison counts differ")
    inputs.tree(path)
    return {"metadata": m, "frozen": frozen, "sources": sources, "records": records, "pairs": pairs,
            "completion": {"pairs": len(pairs), "processes": len(records), "groups": groups,
                           "comparisons": counts, "complete_revalidated": True}}


def go_flags(argv):
    flags = {}
    for item in argv[1:]:
        require(isinstance(item, str) and item.startswith("-"), "bad profile argv")
        key, sep, value = item[1:].partition("=")
        require(key not in flags, "duplicate profile flag")
        flags[key] = value if sep else "true"
    return flags


def validate_profiles(inputs, label, lab, source_snapshot, binaries, global_tables, validator_sha, run_sha):
    path = lab / "profiles"
    require((path / "complete.json").is_file(), f"profiles still running or missing: {path}")
    m, done = inputs.json(path / "metadata.json"), inputs.json(path / "complete.json")
    require(m.get("schema") == "worldtbs.effects.runner.v1" and m.get("suite") == "profiles" and m.get("groups") == 1, "wrong profile runner schema/config")
    require(done.get("all_exit_zero") is True and done.get("processes") == 3 and done.get("source_sha256") == m.get("source_sha256"), "incomplete profile evidence")
    require(m.get("binary_sha256") == binaries, "profile and paired candidate binary hashes differ")
    expected_sources = {k: v for k, v in source_snapshot.items() if k.endswith(".go") and k.startswith(PROFILE_ROOTS)}
    profile_sources = {k: v for k, v in m["source_sha256"].items() if k.endswith(".go")}
    require(profile_sources == expected_sources, "profile Go source snapshot differs from paired suites")
    require(m["source_sha256"].get("scripts/perf/worldtbs/compare_effects.py") == validator_sha and
            m["source_sha256"].get("scripts/perf/worldtbs/run_effects.py") == run_sha, "profile driver/runner source hash mismatch")
    expected_env = {k: C.FIXED_ENV[k] for k in ("GOMAXPROCS", "GOGC", "GOMEMLIMIT", "GOWORK", "GOPROXY", "GOSUMDB", "GOTOOLCHAIN", "GOFLAGS")}
    expected_env["GODEBUG"] = ""
    require(m.get("environment") == expected_env, "wrong diagnostic profile environment")
    index = inputs.lines(path / "index.jsonl")
    require(len(index) == 3, "profile index count differs")
    specs = (("ring", 128, 16), ("pairs", 128, 16), ("ring", 512, 0))
    results, expected_names, refs = [], [], set()
    for ix, (shape, n, d) in enumerate(specs):
        name = f"g00-{shape}-n{n}-d{d}-solo-h0-c2"
        expected_names.append(name)
        rec = inputs.json(path / name / "process.json")
        raw = inputs.json(path / name / "stdout.json")
        inputs.track(path / name / "stderr.txt")
        require(rec.get("name") == name and rec.get("tool") == "effects" and rec.get("group") == 0 and rec.get("exit_code") == 0 and not rec.get("error"), "failed/wrong profile process")
        require(index[ix] == {k: v for k, v in rec.items() if k != "result"} and rec.get("result") == raw, "profile index/process/raw mismatch")
        check_observations(rec)
        require(raw.get("schema") == "worldtbs.effects.runtime.v1" and rec.get("schema") == raw["schema"] and not raw.get("error"), "profile raw schema/error")
        require(raw.get("go_version") == GO_VERSION and raw.get("gomaxprocs") == 2, "profile actual runtime/toolchain mismatch")
        require(raw.get("diagnostic") is True and raw.get("official_latency_eligible") is False, "profile must be diagnostic only")
        cfg = raw["config"]
        base_cfg = {"shape": shape, "units": n, "states": d, "c": 2, "z": 2, "p": 2,
                    "warmup": 3, "samples": 100, "max_seconds": 15, "timeout_seconds": 60,
                    "scenario": "solo", "chain_hops": 0, "trace_stages": True}
        require({k: cfg.get(k) for k in base_cfg} == base_cfg and set(cfg) == set(base_cfg) | {"cpu_profile", "alloc_profile"}, "unexpected profile config")
        expected_flags = {k.replace("_", "-"): ("true" if v is True else str(v)) for k, v in cfg.items()}
        argv = rec["argv"]
        require(go_flags(argv) == expected_flags and Path(argv[0]) == lab / "candidate-bin/effects", "profile argv/config mismatch")
        check_binary(inputs, Path(argv[0]), binaries["effects"])
        samples = raw.get("samples")
        require(isinstance(samples, list) and samples and raw.get("sample_count") == len(samples), "profile raw sample count mismatch")
        require(raw.get("stop_reason") in ("samples", "time_budget") and len(samples) <= cfg["samples"], "wrong profile stop/count")
        require((raw["stop_reason"] == "samples") == (len(samples) == cfg["samples"]), "profile budget/sample completion mismatch")
        v = raw["verification"]
        C.true_checks(v, C.RUNTIME_CHECKS)
        require(v.get("warmups_checked") == 3 and v.get("samples_checked") == len(samples), "profile checks omit samples/warmups")
        for i, s in enumerate(samples):
            require(s.get("index") == i, "profile sample index mismatch")
            for k in ("submit_wait_ns", "whole_sample_ns", "main_ns", "main_submit_ns", "alloc_bytes", "alloc_objects", "gc_cycles"):
                C.integer(s.get(k), f"profile {k}")
            require(s["submit_wait_ns"] == s["main_ns"] and s.get("far_ns") is None and s.get("far_start_offset_ns") is None, "wrong profile solo clock")
            stages = s.get("stages")
            require(isinstance(stages, dict), "missing enabled diagnostic stages")
            expected_calls = {"begin": 1, "seal_effects": raw["fixture"]["main_front_count"], "commit": n}
            for stage, count in expected_calls.items():
                require(isinstance(stages.get(stage), dict) and stages[stage].get("count") == count, "diagnostic stage call count mismatch")
                C.integer(stages[stage].get("sum_ns"), "diagnostic stage time")
        for k in ("input_sha256", "receipt_sha256", "main_receipt_sha256"):
            C.digest(raw.get(k), f"profile {k}")
        require(raw["receipt_sha256"] == raw["main_receipt_sha256"], "profile solo receipt mismatch")
        semantic = {k: raw.get(k) for k in ("input_sha256", "receipt_sha256", "main_receipt_sha256", "far_receipt_sha256")}
        cell = {"tool": "effects", "shape": shape, "units": n, "states": d, "scenario": "solo", "chain_hops": 0, "c": 2}
        C.cross_process(global_tables, cell, raw, semantic, f"{label}/profiles/{name}")
        files = []
        for key in ("cpu_profile", "alloc_profile"):
            ref = Path(cfg[key])
            require(ref.is_relative_to(path) or ref.is_relative_to(lab / "profiles-artifacts"), "profile reference escapes its lab profile trees")
            info = inputs.track(ref)
            require(info["bytes"] > 0 and ref.suffix == ".pprof", "missing/empty referenced pprof")
            require(ref not in refs, "profile processes share an artifact")
            refs.add(ref)
            files.append({"path": str(ref), "archive_member": f"{label}/{ref.relative_to(lab)}", "sha256": info["sha256"], "bytes": info["bytes"]})
        results.append({"name": name, "samples": len(samples), "stop_reason": raw["stop_reason"], "diagnostic": True,
                        "input_sha256": raw["input_sha256"], "receipt_sha256": raw["receipt_sha256"], "artifacts": files,
                        "stdout_sha256": inputs.track(path / name / "stdout.json")["sha256"]})
    require(set(p.name for p in path.iterdir() if p.is_dir()) == set(expected_names), "extra/missing profile process directories")
    require(done.get("unique_fixtures") == 3 and done.get("completed_comparisons") == {"same_fixture": 0, "far_across_scenarios": 0, "main_mixed_after": 0}, "profile comparison count mismatch")
    inputs.tree(path)
    artifacts = lab / "profiles-artifacts"
    if artifacts.is_dir():
        inputs.tree(artifacts)
    actual_pprof = set(path.rglob("*.pprof")) | (set(artifacts.rglob("*.pprof")) if artifacts.is_dir() else set())
    require(actual_pprof == refs and len(refs) == 6, "orphan/missing profile artifact")
    return {"processes": 3, "diagnostic_only": True, "results": results}


def scan_log(inputs, path, kind):
    lines = inputs.read(path).decode("utf-8").splitlines()
    sections, markers, section = {}, [], "preamble"
    for number, line in enumerate(lines, 1):
        if line.startswith("###"):
            section = line
        if line.startswith("###") or "complete:" in line or line.startswith("completed ") or "Summary" in line or GO_VERSION in line:
            markers.append({"line": number, "text": line})
        if line.startswith("{"):
            event = C.strict_json(line)
            action = event.get("Action")
            if action in ("pass", "fail", "skip"):
                counts = sections.setdefault(section, {"test_pass": 0, "test_fail": 0, "test_skip": 0, "package_pass": 0, "package_fail": 0, "package_skip": 0})
                counts[("test_" if event.get("Test") else "package_") + action] += 1
    text = "\n".join(lines)
    complete = {"build": "### Build complete", "empty-build": "### Final build complete",
                "matrix": "### matrix complete", "empty-matrix": "### final matrix complete",
                "smoke": "complete: 19/19 pairs; evidence"}.get(kind)
    if kind == "generated":
        complete_present = any('"Action":"pass"' in line and '"Package":"github.com/tjbdwanghaibo/roost-core/codegen/internal/roost"' in line and '"Test"' not in line for line in lines)
    else:
        complete_present = complete in text
    failures = sum(s["test_fail"] + s["package_fail"] for s in sections.values())
    state = "completed_with_marker" if complete_present and not failures else "failed" if failures else "no_completion_marker_prior_attempt"
    return {"source": str(path), "kind": kind, "sha256": inputs.track(path)["sha256"], "bytes": inputs.track(path)["bytes"],
            "status": state, "completion_marker": complete_present, "event_counts_by_section": sections, "grep_summary": markers}


def provenance(inputs, work):
    scripts = [(work / f"tbs-effects-cache{suffix}-{phase}.sh", f"scripts/tbs-effects-cache{suffix}-{phase}.sh")
               for suffix in ("", "-empty") for phase in ("build", "matrix")]
    old = work / "oldperfbuild.sh"
    if not old.is_file():
        old = work / "tbs-effects-perf-build.sh"
    scripts += [(old, "scripts/oldperfbuild.sh"), (work / "m-series-fixes/serial.py", "scripts/serial.py")]
    members, script_rows = {}, []
    for source, arcname in scripts:
        info = inputs.track(source)
        members[arcname] = source
        script_rows.append({"source": str(source), "archive_member": arcname, "sha256": info["sha256"],
                            "alias": source.name != Path(arcname).name})
    roots, logs = {}, []
    for kind in LOG_KINDS:
        prefix = f"tbs-effects-cache-{kind}-"
        dirs = sorted(p for p in (work / "m-series-fixes").iterdir() if p.is_dir() and p.name.startswith(prefix))
        require(dirs, f"missing build/test/matrix provenance logs: {prefix}")
        for directory in dirs:
            row = scan_log(inputs, directory / "run.log", kind)
            logs.append(row)
            for file in inputs.tree(directory):
                require(file.suffix in (".log", ".txt", ".json", ".jsonl"), f"unexpected non-log artifact in selected log directory: {file}")
                members[f"logs/{directory.name}/{file.relative_to(directory)}"] = file
        roots[kind] = dirs[-1]
        latest = next(x for x in logs if x["source"] == str(dirs[-1] / "run.log"))
        require(latest["status"] == "completed_with_marker", f"latest {kind} log incomplete/failed; do not package running evidence")
    inputs.selected_logs[work / "m-series-fixes"] = tuple(sorted(Path(row["source"]).parent.name for row in logs))
    return members, {"scripts": script_rows, "logs": logs, "selected_log_directories": len(logs),
                     "scope": "only six named cache build/generated/smoke/matrix prefixes, including their prior attempts",
                     "human_verification": "main must add verification.json confirming test totals, zero skips, generated orders, vet/build and script-to-binary provenance; source hashes are not that proof"}


def dist(values):
    if not values or all(x is None for x in values):
        return {"median": None, "min": None, "max": None}
    require(all(x is not None and math.isfinite(x) for x in values), "mixed missing/nonfinite metric")
    return {"median": statistics.median(values), "min": min(values), "max": max(values)}


def process_metrics(rec, cell):
    values = C.metrics(rec["result"], cell)
    if cell.get("mode") == "campaign":
        ordinary = [s["step_ns"] for s in rec["result"]["samples"][1:]]
        require(len(ordinary) == 5, "campaign ordinary Step count must be five")
        values["ordinary_step_p50_ns"] = C.nearest(ordinary, .5)
        values["ordinary_step_p95_ns"] = C.nearest(ordinary, .95)
    return values


def aggregate_cells(suite_data):
    records, pairs = suite_data["records"], suite_data["pairs"]
    grouped = {}
    for pair in pairs:
        grouped.setdefault(pair["cell"]["id"], []).append(pair)
    rows = []
    for cell_id, cell_pairs in grouped.items():
        cell = cell_pairs[0]["cell"]
        row = {"cell": cell, "paired_processes": len(cell_pairs), "arms": {}, "paired_changes": {},
               "recovery_timings_are_diagnostic_only": cell.get("mode") == "recovery"}
        arm_metrics = {}
        for arm in ("baseline", "candidate"):
            procs = [records[p[f"{arm}_process"]] for p in cell_pairs]
            ms = [process_metrics(r, cell) for r in procs]
            arm_metrics[arm] = ms
            row["arms"][arm] = {"process_count": len(procs), "process_names": [r["name"] for r in procs],
                                "samples_per_process": [len(r["result"]["samples"]) for r in procs],
                                "metrics": {key: dist([m[key] for m in ms]) for key in ms[0]}}
            if cell["tool"] == "effectsledger":
                clock = "step_ns" if cell["mode"] == "campaign" else "submit_wait_ns"
                row["arms"][arm]["round_samples"] = [[{"round": s["round"], "latency_ns": s[clock], "receipt_sha256": s["receipt_sha256"]}
                                                       for s in r["result"]["samples"]] for r in procs]
                if cell["mode"] == "campaign":
                    row["arms"][arm]["ordinary_step_samples_per_process"] = [5 for _ in procs]
                if cell["mode"] == "recovery":
                    row["arms"][arm]["prefix_owner_sets"] = [sorted(r["result"]["recovery"]["prefix_owner_ids"]) for r in procs]
        changes = [C.paired_metrics(old, new) for old, new in zip(arm_metrics["baseline"], arm_metrics["candidate"])]
        for key in changes[0]:
            row["paired_changes"][key] = {field: dist([p[key][field] for p in changes])
                                            for field in ("candidate_over_baseline", "change_rate", "change_percent")}
        if cell.get("mode") == "recovery":
            row["same_prefix_owner_sets_per_pair"] = [a == b for a, b in zip(row["arms"]["baseline"]["prefix_owner_sets"], row["arms"]["candidate"]["prefix_owner_sets"])]
            row["caveat"] = "Final receipts are equivalent, but successful owner subsets before resume may differ; resume timings are not a pure performance comparison."
        elif cell.get("mode") == "capacity":
            row["caveat"] = "Boundary-capture diagnostic, not a clean history-latency curve; ErrStoreFull and no-side-effect checks are required."
        rows.append(row)
    return rows


def write_csv(path, candidates, suite):
    rows = []
    for label in ("initial", "final"):
        for item in candidates[label]["suites"][suite]["cells"]:
            cell = item["cell"]
            base = {"candidate": label, "cell": cell["id"], "shape": cell["shape"], "units": cell["units"], "states": cell["states"],
                    "c": cell["c"], "scenario": cell.get("scenario", ""), "mode": cell.get("mode", ""), "prefix": cell.get("prefix", ""),
                    "paired_processes": item["paired_processes"],
                    "baseline_samples": json.dumps(item["arms"]["baseline"]["samples_per_process"]),
                    "candidate_samples": json.dumps(item["arms"]["candidate"]["samples_per_process"]),
                    "recovery_diagnostic_only": item["recovery_timings_are_diagnostic_only"], "caveat": item.get("caveat", "")}
            if suite == "storage":
                for arm in ("baseline", "candidate"):
                    base[f"{arm}_round_samples"] = json.dumps(item["arms"][arm]["round_samples"], separators=(",", ":"))
                    base[f"{arm}_prefix_owner_sets"] = json.dumps(item["arms"][arm].get("prefix_owner_sets"))
            for metric, change in item["paired_changes"].items():
                row = dict(base, metric=metric)
                for arm in ("baseline", "candidate"):
                    for stat, value in item["arms"][arm]["metrics"][metric].items():
                        row[f"{arm}_{stat}"] = value
                for name in ("candidate_over_baseline", "change_rate", "change_percent"):
                    for stat, value in change[name].items():
                        row[f"paired_{name}_{stat}"] = value
                rows.append(row)
    require(rows, f"empty CSV: {suite}")
    with path.open("x", newline="", encoding="utf-8") as f:
        w = csv.DictWriter(f, fieldnames=list(rows[0]), lineterminator="\n")
        w.writeheader()
        w.writerows(rows)


def add_tree(inputs, members, root, prefix):
    for path in inputs.tree(root):
        name = f"{prefix}/{path.relative_to(root).as_posix()}"
        require(name not in members, f"duplicate archive member: {name}")
        members[name] = path


def archive(inputs, out, name, members):
    require(members, f"empty archive: {name}")
    manifest = []
    for arcname, source in sorted(members.items()):
        require(not arcname.startswith("/") and ".." not in Path(arcname).parts, "unsafe archive member")
        info = inputs.track(source)
        manifest.append({"member": arcname, "source": str(source), "bytes": info["bytes"], "sha256": info["sha256"]})
    path = out / name
    with path.open("xb") as raw, gzip.GzipFile(filename="", mode="wb", fileobj=raw, mtime=0) as gz:
        with tarfile.open(mode="w", fileobj=gz, format=tarfile.PAX_FORMAT) as tar:
            for entry in manifest:
                source = Path(entry["source"])
                require(stable_stat(source) == inputs.files[source]["stat"], "source changed before archive read")
                info = tarfile.TarInfo(entry["member"])
                info.size, info.mode, info.mtime = entry["bytes"], 0o644, int(source.stat().st_mtime)
                with source.open("rb") as f:
                    tar.addfile(info, f)
    expected = {x["member"]: x for x in manifest}
    seen = set()
    with tarfile.open(path, mode="r|gz") as tar:
        for member in tar:
            require(member.isfile() and member.name in expected and member.name not in seen, "unexpected/duplicate/special archived member")
            entry = expected[member.name]
            with tar.extractfile(member) as f:
                digest = sha_stream(f)
            require(member.size == entry["bytes"] and digest == entry["sha256"], f"archive member verification failed: {name}/{member.name}")
            seen.add(member.name)
    require(seen == set(expected), f"archive missing members: {name}")
    return {"archive": name, "sha256": file_sha(path), "bytes": path.stat().st_size,
            "member_count": len(manifest), "all_member_hashes_verified": True, "members": manifest}


def parse_args():
    p = argparse.ArgumentParser(description=__doc__)
    for key in ("initial", "final", "out", "work"):
        p.add_argument("--" + key, type=Path, required=True)
    a = p.parse_args()
    require(not a.out.exists() and not a.out.is_symlink(), "--out must be a completely new directory")
    for key in ("initial", "final", "out", "work"):
        setattr(a, key, getattr(a, key).resolve())
    require(a.initial != a.final and a.initial.is_dir() and a.final.is_dir() and a.work.is_dir(), "distinct existing labs/work required")
    require(a.out.is_relative_to(ROOT) and a.out != ROOT, "--out must be inside this project worktree")
    for source in (a.initial, a.final, a.work):
        require(not a.out.is_relative_to(source) and not source.is_relative_to(a.out), "output must not overlap input/work trees")
    return a


def main():
    global C
    a = parse_args()
    inputs = Inputs()
    C, validator_sha = load_validator(inputs)
    self_sha = inputs.track(Path(__file__))["sha256"]
    run_sha = inputs.track(HERE / "run_effects.py")["sha256"]
    build_members, build_info = provenance(inputs, a.work)  # Completion gate BEFORE compression/output.
    data, candidates, global_tables = {}, {}, {}
    baseline_hashes, baseline_manifest_sha = None, None
    for label, lab in (("initial", a.initial), ("final", a.final)):
        data[label] = {}
        canonical_sources, canonical_binaries = None, None
        for suite in SUITES:
            result = validate_suite(inputs, label, lab, suite, validator_sha, global_tables)
            data[label][suite] = result
            m = result["metadata"]
            if canonical_sources is None:
                canonical_sources, canonical_binaries = result["sources"], m["binary_sha256"]["candidate"]
            require(canonical_sources == result["sources"], f"{label} Go/module source SHA differs across suites")
            require(canonical_binaries == m["binary_sha256"]["candidate"], f"{label} candidate binaries differ across suites")
            if baseline_hashes is None:
                baseline_hashes, baseline_manifest_sha = m["binary_sha256"]["baseline"], m["baseline_manifest_sha256"]
            require(baseline_hashes == m["binary_sha256"]["baseline"] and baseline_manifest_sha == m["baseline_manifest_sha256"], "old frozen baseline differs across candidates/suites")
        profiles = validate_profiles(inputs, label, lab, canonical_sources, canonical_binaries, global_tables, validator_sha, run_sha)
        candidates[label] = {"lab": str(lab), "source_sha256": canonical_sources, "binary_sha256": canonical_binaries,
                             "suites": {suite: dict(row["completion"], cells=aggregate_cells(row)) for suite, row in data[label].items()},
                             "profiles": profiles,
                             "actual_paired_count": sum(len(row["pairs"]) for row in data[label].values()),
                             "actual_paired_process_count": sum(len(row["records"]) for row in data[label].values()),
                             "actual_profile_process_count": profiles["processes"]}
    before, after = candidates["initial"]["source_sha256"], candidates["final"]["source_sha256"]
    changed = {key for key in before.keys() | after.keys() if before.get(key) != after.get(key)}
    require(changed == SOURCE_CHANGES, f"initial/final Go source diff is not the two allowed files: {sorted(changed)}")
    test = "gameplay/worldtbs/effects_cache_empty_test.go"
    require(test not in before and test in after, "empty fastpath test must be newly added")
    for name, digest in after.items():
        require(inputs.track(ROOT / name)["sha256"] == digest, f"final current source differs from frozen measurements: {name}")
    empty_pairs = [p for p in data["initial"]["runtime"]["pairs"] if p["cell"]["states"] == 0]
    require(len(empty_pairs) == 24, "initial runtime D0 must contain exactly 24 pairs")
    raw_members, profile_members, storage_members = {}, {}, {}
    for label, lab in (("initial", a.initial), ("final", a.final)):
        for suite in SUITES:
            add_tree(inputs, raw_members, lab / suite, f"{label}/{suite}")
        add_tree(inputs, profile_members, lab / "profiles", f"{label}/profiles")
        if (lab / "profiles-artifacts").is_dir():
            add_tree(inputs, profile_members, lab / "profiles-artifacts", f"{label}/profiles-artifacts")
        add_tree(inputs, storage_members, lab / "storage-artifacts", f"{label}/storage-artifacts")
        expected_leaves = {r["name"] for r in data[label]["storage"]["records"].values() if r["scratch_dir"]}
        actual_leaves = {p.name for p in (lab / "storage-artifacts").iterdir() if p.is_dir()}
        require(expected_leaves == actual_leaves, "extra/missing storage fixture arm directories")
    inputs.audit()
    a.out.mkdir(parents=True, exist_ok=False)
    try:
        copied = {}
        (a.out / "sources").mkdir()
        for name in ("compare_effects.py", "run_effects.py", "summarize_effects_comparison.py", "SUMMARIZE-EFFECTS.md"):
            source = HERE / name
            content = inputs.read(source)
            with (a.out / "sources" / name).open("xb") as f:
                f.write(content)
            copied[name] = inputs.track(source)["sha256"]
        require(copied["compare_effects.py"] == validator_sha and copied["summarize_effects_comparison.py"] == self_sha, "copied source identity changed")
        archives = [archive(inputs, a.out, name, members) for name, members in (
            ("raw-results.tar.gz", raw_members), ("profiles.tar.gz", profile_members),
            ("storage-fixtures.tar.gz", storage_members), ("build-and-test-evidence.tar.gz", build_members))]
        inputs.audit()
        save_json(a.out / "archive-manifest.json", {"schema": SCHEMA, "archives": archives, "input_stability_verified": True})
        save_json(a.out / "source-manifest.json", {"copied_sources": copied, "runner_sha256_matches_all_paired_metadata": validator_sha,
                  "summarizer_sha256": self_sha, "note": "The new summarizer's own hash is recorded separately; it is not the historical measurement runner hash."})
        save_json(a.out / "build-provenance.json", build_info)
        summary = {"schema": SCHEMA, "created_utc": dt.datetime.now(dt.timezone.utc).isoformat(), "validated": True,
                   "candidates": candidates, "baseline_binary_sha256": baseline_hashes,
                   "baseline_manifest_sha256": baseline_manifest_sha, "go_version_all_raw_reports": GO_VERSION,
                   "initial_final_source_changes": {name: {"initial": before.get(name), "final": after.get(name)} for name in sorted(changed)},
                   "cross_lab_comparisons": comparison_counts(global_tables), "copied_sources": copied,
                   "actual_paired_count": sum(x["actual_paired_count"] for x in candidates.values()),
                   "actual_paired_process_count": sum(x["actual_paired_process_count"] for x in candidates.values()),
                   "actual_profile_process_count": sum(x["actual_profile_process_count"] for x in candidates.values()),
                   "archives_all_members_verified": True, "limits": LIMITS,
                   "statistics": "per cell, median/min/max of independent process nearest-rank p50/p95 and mean allocations; median/min/max of individual pair ratios and changes; no pooled requests, no p99",
                   "build_provenance": "see build-provenance.json and exact archived scripts/logs; main adds human verification.json; no test-count or build attribution invented",
                   "production_performance_accepted": False}
        save_json(a.out / "summary.json", summary)
        save_json(a.out / "initial-empty-overhead.json", {"schema": SCHEMA, "scope": "initial candidate runtime D0 only, independent process pairs",
                  "actual_paired_count": len(empty_pairs), "pairs": empty_pairs,
                  "cells": [x for x in candidates["initial"]["suites"]["runtime"]["cells"] if x["cell"]["states"] == 0],
                  "limits": "Heterogeneous cells are not pooled; this file makes no claim of a statistically established regression."})
        for suite in ("runtime", "scale", "fairness", "storage"):
            write_csv(a.out / f"{suite}.csv", candidates, suite)
        save_text(a.out / "README.md", readme(summary))
        inputs.audit()
        completion = {"schema": SCHEMA, "complete": True,
                      "actual_paired_count": summary["actual_paired_count"], "actual_paired_process_count": summary["actual_paired_process_count"],
                      "actual_profile_process_count": summary["actual_profile_process_count"], "archives_all_members_verified": True,
                      "input_stability_verified": True, "human_verification_pending": True, "production_performance_accepted": False}
        completion_bytes = (json.dumps(completion, indent=2, sort_keys=True, ensure_ascii=False, allow_nan=False) + "\n").encode("utf-8")
        files = sorted(p for p in a.out.rglob("*") if p.is_file() and p.name != "SHA256.txt")
        checksum_lines = [f"{file_sha(p)}  {p.relative_to(a.out).as_posix()}\n" for p in files]
        checksum_lines.append(f"{hashlib.sha256(completion_bytes).hexdigest()}  complete.json\n")
        save_text(a.out / "SHA256.txt", "".join(checksum_lines))
        # Publish the success marker LAST: a checksum/I/O failure cannot leave a
        # successful complete.json behind. Partial directories are never reused.
        with (a.out / "complete.json").open("xb") as f:
            f.write(completion_bytes)
    except BaseException as exc:
        save_json(a.out / "FAILED.json", {"schema": SCHEMA, "complete": False, "error": f"{type(exc).__name__}: {exc}",
                  "instruction": "Do not reuse this partial directory. Retain evidence and rerun only to a new path after correcting the cause."})
        raise
    print(json.dumps({"out": str(a.out), "paired_count": summary["actual_paired_count"],
                      "paired_process_count": summary["actual_paired_process_count"], "profiles": summary["actual_profile_process_count"],
                      "archive_members_verified": sum(x["member_count"] for x in archives)}, ensure_ascii=False))


def readme(summary):
    lines = ["# WorldTBS effects cache: revalidated paired evidence", "", LIMITS, "",
             "## Actual validated counts", "", "| Candidate | Suite | Pairs | Processes |", "|---|---|---:|---:|"]
    for label, candidate in summary["candidates"].items():
        for suite, row in candidate["suites"].items():
            lines.append(f"| {label} | {suite} | {row['pairs']} | {row['processes']} |")
        lines.append(f"| {label} | profiles (diagnostic only) | — | {candidate['actual_profile_process_count']} |")
    lines += ["", "## Validation and interpretation", "",
              "Raw stdout was reparsed through the exact hashed comparison runner's static validators. Metadata, completion, pair summaries, index, process records, configs, stdout/stderr/binary hashes, input/receipt witnesses and cross-C/group/scenario equivalence were reconstructed. All old/new raw reports identify go1.27.3.",
              "", "All five paired suites use identical Go/module source snapshots within each candidate; profile sources match the subset their old runner records. Initial/final differ only in effects_cache.go and the newly added effects_cache_empty_test.go. Later-added Python/docs/diff content is not incorrectly treated as Go-source drift.",
              "", "summary.json and CSV rows retain per-process sample counts. Each metric aggregates process statistics, never requests from different processes. Pair ratios are computed before taking their median; this differs from dividing two aggregate medians. No p99 is computed. Storage allocation fields are null because the driver does not measure them.",
              "", "Campaign summaries include all-six-round Step p50/p95 and separate last-five ordinary Step p50/p95; checkpoint hashes/sizes, exactly 13 durable Save calls and zero-Save Restore are validated. Recovery owner-prefix sets are retained and may differ even with identical final results: resume timings are diagnostic, not pure performance claims. Cross-arm WAL order is not required to match; within-arm refusal/replay byte immutability is required.",
              "", "Profiles are in separate profiles.tar.gz, including every referenced CPU/allocation pprof from profiles-artifacts. They never enter latency CSVs. CPU and load observations remain in raw process evidence, not mislabeled as hot-clock CPU.",
              "", "## Files and provenance", "",
              "raw-results.tar.gz retains both candidates' five full paired-suite directories. storage-fixtures.tar.gz retains their complete storage-artifacts, including WAL/head/checkpoints/lock files. build-and-test-evidence.tar.gz contains only the selected six log prefixes (including failed/prior attempts) and exact build/matrix/serial/old-build scripts, not shared unrelated logs or Go binaries/cache/tmp.",
              "", "archive-manifest.json records each member's original path, size and SHA-256. Every compressed member was read back and checked against its input; input file identities/content and directory inventories were rechecked for change. SHA256.txt covers output files except itself. Do not edit checksummed output in place without consciously updating checksums; these hashes are not digital signatures.",
              "", "build-provenance.json contains script identities, log completion markers and literal test-event counts by section. The old build script may be archived as scripts/oldperfbuild.sh with its actual tbs-effects-perf-build.sh source path and SHA explicitly recorded. Source hashes are NOT build provenance. Main must independently review build flags, binary attribution, race/test counts, skips, generated installation orders and vet/build results, then add verification.json; this summarizer does not invent those conclusions.",
              "", "Production default/v1/canonical-JSON compatibility is covered by separate regressions, not performance timing or only cache-nil comparison. The baseline binaries are the prior frozen manifest's exact SHA, not a temporary source reversion. No production SLO acceptance is asserted.", ""]
    return "\n".join(lines)


if __name__ == "__main__":
    try:
        main()
    except (Exception, KeyboardInterrupt) as exc:
        print(f"summarize_effects_comparison: {type(exc).__name__}: {exc}", file=sys.stderr)
        sys.exit(1)
