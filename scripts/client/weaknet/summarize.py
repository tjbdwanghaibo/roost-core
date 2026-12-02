#!/usr/bin/env python3
"""Offline raw-sample summary for compare.py; never runs binaries or changes networking."""
import argparse
from collections import defaultdict
import json
import math
from pathlib import Path
import re

NS = 1_000_000_000
PERIOD_NS = 50_000_000
QUANTILES = (("p50", .5), ("p95", .95), ("p99", .99), ("p999", .999))


def field(value, *names, default=None):
    if isinstance(value, dict):
        for name in names:
            if name in value:
                return value[name]
    return default


def integer(value, default=0):
    if isinstance(value, bool):
        return default
    try:
        return int(value)
    except (TypeError, ValueError, OverflowError):
        return default


def objects(value):
    return [item for item in value if isinstance(item, dict)] if isinstance(value, list) else []


def strings(value):
    return [str(item) for item in value] if isinstance(value, list) else ([str(value)] if value else [])


def reject_nonfinite(value):
    raise ValueError(f"non-finite JSON value: {value}")


def read_json(path, warnings, required=False):
    try:
        return json.loads(path.read_text(), parse_constant=reject_nonfinite)
    except FileNotFoundError:
        if required:
            warnings.append(f"missing {path.name}")
    except (OSError, ValueError, UnicodeError) as error:
        warnings.append(f"cannot read {path.name}: {error}")
    return None


def quantiles(values):
    """Empirical nearest-rank quantiles of pooled observations, not per-player percentiles."""
    ordered = sorted(value for value in values if math.isfinite(value))
    result = {"count": len(ordered)}
    for label, probability in QUANTILES:
        result[label] = ordered[math.ceil(len(ordered) * probability) - 1] if ordered else None
    result["max"] = ordered[-1] if ordered else None
    return result


def expected_count(player, players, begin, end, input_end):
    if players <= 0 or player <= 0 or end <= begin:
        return 0
    offset = (player - 1) * PERIOD_NS // players
    begin, end = max(0, begin), min(end, input_end)
    ceil_div = lambda value: -(-value // PERIOD_NS)
    return max(0, ceil_div(end - offset) - max(0, ceil_div(begin - offset)))


def sample_metrics(samples, expected=None, cutoff=None):
    offered = len(samples)
    acknowledged = sum(sample["ack_ns"] > 0 for sample in samples)
    applied = sum(sample["applied_ns"] > 0 for sample in samples)
    written = sum(sample["write_end_ns"] > 0 and not sample["write_error"] for sample in samples)
    rejected = sum(sample["rejected"] for sample in samples)
    write_failed = sum(bool(sample["write_error"]) for sample in samples)
    result = {
        "expected": expected, "offered": offered, "written": written,
        "acknowledged": acknowledged, "applied": applied,
        "producer_rejected": rejected, "write_failed": write_failed,
        "not_generated": max(0, expected - offered) if expected is not None else None,
        "unacknowledged_offered": offered - acknowledged, "unapplied_offered": offered - applied,
        "missing_ack": max(0, expected - acknowledged) if expected is not None else offered - acknowledged,
        "missing_applied": max(0, expected - applied) if expected is not None else offered - applied,
        "ack_complete": (expected is None or offered == expected) and acknowledged == offered and not rejected and not write_failed,
        "applied_complete": (expected is None or offered == expected) and applied == offered,
        "ack_fraction_expected": acknowledged / expected if expected else None,
        "applied_fraction_expected": applied / expected if expected else None,
    }
    if expected is None and offered == 0:
        result["ack_complete"] = result["applied_complete"] = None
    for event, label in (("ack_ns", "ack"), ("applied_ns", "applied")):
        for origin, clock in (("enqueued_ns", "enqueue"), ("planned_ns", "planned")):
            result[f"{label}_{clock}_ms"] = quantiles([
                (sample[event] - sample[origin]) / 1e6 for sample in samples
                if sample[event] > 0 and sample[event] >= sample[origin]
            ])
    result["scheduler_late_ms"] = quantiles([(s["enqueued_ns"] - s["planned_ns"]) / 1e6 for s in samples])
    result["send_queue_ms"] = quantiles([(s["write_start_ns"] - s["enqueued_ns"]) / 1e6 for s in samples if s["write_start_ns"] > 0])
    if cutoff is not None:
        result["acknowledged_by_window_end"] = sum(0 < s["ack_ns"] <= cutoff for s in samples)
        result["pending_ack_at_window_end"] = offered - result["acknowledged_by_window_end"]
    return result


def normalize_samples(rows, warnings):
    all_samples = []
    seen = set()
    for row in rows:
        player = integer(field(row, "Player", "player"))
        for raw in objects(field(row, "Samples", "samples", default=[])):
            sequence = integer(field(raw, "sequence", "Sequence"))
            identity = (player, sequence)
            if player <= 0 or sequence <= 0 or identity in seen:
                warnings.append(f"invalid/duplicate raw sample player={player} sequence={sequence}")
                continue
            seen.add(identity)
            sample = {"player": player, "sequence": sequence}
            for name, alias in (("planned_ns", "PlannedNS"), ("enqueued_ns", "EnqueuedNS"),
                                ("write_start_ns", "WriteStartNS"), ("write_end_ns", "WriteEndNS"),
                                ("ack_ns", "AckNS"), ("applied_ns", "AppliedNS")):
                sample[name] = integer(field(raw, name, alias))
            sample["write_error"] = field(raw, "write_error", "WriteError", default="") or ""
            sample["rejected"] = bool(field(raw, "rejected", "Rejected", default=False))
            if sample["planned_ns"] < 0 or sample["enqueued_ns"] < sample["planned_ns"]:
                warnings.append(f"invalid producer timestamps player={player} sequence={sequence}")
            if any(0 < sample[key] < sample["enqueued_ns"] for key in ("ack_ns", "applied_ns", "write_start_ns", "write_end_ns")):
                warnings.append(f"invalid delivery timestamps player={player} sequence={sequence}")
            all_samples.append(sample)
    return all_samples


def server_arrivals(events):
    arrivals = defaultdict(list)
    for event in events:
        if field(event, "kind", "Kind") == "input_received":
            player = integer(field(event, "player", "Player"))
            sequence = integer(field(event, "sequence", "Sequence"))
            arrivals[player].append((integer(field(event, "ns", "NS")), sequence))
    for values in arrivals.values():
        values.sort()
    return arrivals


def arrival_metrics(arrivals, identities):
    """Select by input identity, then subtract only two timestamps on the server clock."""
    gaps, selected, per_player = [], 0, []
    wanted_players = sorted({player for player, _ in identities})
    for player in wanted_players:
        player_gaps, received = [], 0
        previous = None
        for timestamp, sequence in arrivals.get(player, []):
            if (player, sequence) in identities:
                received += 1
                if previous is not None:
                    player_gaps.append((timestamp - previous) / 1e6)
            previous = timestamp
        selected += received
        gaps.extend(player_gaps)
        per_player.append({"player": player, "received": received, "interarrival_ms": quantiles(player_gaps)})
    return {"clock": "server monotonic only", "cohort": "matched client player+sequence; gap to preceding arrival of the same player",
            "cohort_inputs": len(identities), "received": selected,
            "interarrival_ms": quantiles(gaps), "per_player": per_player}


def identities(samples):
    return {(sample["player"], sample["sequence"]) for sample in samples}


def frame_metrics(rows, begin, end):
    pooled, silences, per_player = [], [], []
    for row in rows:
        frames = sorted(integer(field(frame, "ns", "NS")) for frame in objects(field(row, "Frames", "frames", default=[])))
        gaps = [(after - before) / 1e6 for before, after in zip(frames, frames[1:]) if after >= begin and before < end]
        last = max([begin] + [timestamp for timestamp in frames if begin <= timestamp <= end])
        silence = max(0, end - last) / 1e6
        pooled.extend(gaps)
        silences.append(silence)
        per_player.append({"player": integer(field(row, "Player", "player")), "frame_gap_ms": quantiles(gaps),
                           "end_silence_ms": silence, "observed_frames": sum(begin <= value < end for value in frames)})
    return {"frame_gap_ms": quantiles(pooled), "end_silence_ms": quantiles(silences), "per_player": per_player,
            "boundary_note": "gaps crossing measured boundaries are retained; end silence reports right censoring separately"}


def snapshot_metrics(rows, samples, arrivals, events, expected_request, measured_begin, input_end, observed_end):
    target = next((row for row in rows if integer(field(row, "Player", "player")) == 1), {})
    request = integer(field(target, "SnapshotRequestedNS", "snapshot_requested_ns"))
    completions = sorted((integer(field(item, "ns", "NS")), integer(field(item, "bytes", "Bytes")))
                         for item in objects(field(target, "Snapshots", "snapshots", default=[])))
    later = [(timestamp, size) for timestamp, size in completions if request > 0 and timestamp >= request]
    complete, size = later[0] if later else (None, None)
    resumed = integer(field(target, "RecoveryResumedNS", "recovery_resumed_ns"))
    result = {"target_player": 1, "expected_request": expected_request, "requested_ns": request or None,
              "complete_ns": complete, "actual_bytes": size,
              "first_live_after_restore_ns": resumed or None,
              "requested_to_live_ms": (resumed - request) / 1e6 if resumed > 0 and request > 0 else None,
              "snapshot_to_live_ms": (resumed - complete) / 1e6 if resumed > 0 and complete is not None else None,
              "requested_to_complete_ms": (complete - request) / 1e6 if complete is not None else None,
              "complete_after_request": complete is not None,
              "ignored_pre_request_completions": sum(timestamp < request for timestamp, _ in completions) if request else len(completions)}
    if request <= 0:
        return result
    requested_end = complete if complete is not None else request + 8 * NS
    capture_end = integer(field(target, "CaptureEndNS", "capture_end_ns")) or observed_end
    during_end = min(requested_end, capture_end) if capture_end > 0 else requested_end
    result["capture_end_ns"] = capture_end or None
    pre_begin = max(measured_begin, request - 2 * NS)
    windows = {"pre": (min(pre_begin, request), request), "during": (request, max(request, during_end)),
               "post": (max(request, during_end), min(input_end, max(request, during_end) + 2 * NS))}
    result["during_censored"] = complete is None
    result["window_note"] = "cohorts use client enqueue time; during=request→completion, or at most 8s if missing; pre/post use 2s, clipped to measured input window. ACK latency includes eventual ACKs; pending_at_end is separate."
    result["windows"] = {}
    for label, (begin, end) in windows.items():
        end = max(begin, end)
        cohort = [sample for sample in samples if begin <= sample["enqueued_ns"] < end]
        groups = {}
        for group, predicate in (("target", lambda s: s["player"] == 1), ("others", lambda s: s["player"] != 1)):
            selected = [sample for sample in cohort if predicate(sample)]
            groups[group] = {"input": sample_metrics(selected, cutoff=end),
                             "server_arrivals_same_inputs": arrival_metrics(arrivals, identities(selected))}
        result["windows"][label] = {"begin_ns": begin, "end_ns": end, "span_ms": (end - begin) / 1e6, **groups}
    target_events = [event for event in events if integer(field(event, "player", "Player")) == 1]
    requests = sorted(integer(field(event, "ns", "NS")) for event in target_events if field(event, "kind", "Kind") == "snapshot_requested")
    if requests:
        server_request = requests[0]
        sent = sorted(integer(field(event, "ns", "NS")) for event in target_events
                      if field(event, "kind", "Kind") == "snapshot_sent" and integer(field(event, "ns", "NS")) >= server_request)
        result["server_snapshot"] = {"requested_ns": server_request, "sent_ns": sent[0] if sent else None,
                                     "request_to_sent_ms": (sent[0] - server_request) / 1e6 if sent else None,
                                     "note": "server-local queue/written completion, not client receipt; never subtract this clock from client timestamps"}
    return result


def network_metrics(folder, warnings):
    network = folder / "network"
    counters = read_json(network / "transport-counters.json", warnings)
    result = {"available": network.exists(), "transport_counter_deltas": counters if isinstance(counters, dict) else None,
              "tcp_retransmitted_segments": field(counters, "Tcp:RetransSegs")}
    for direction in ("uplink", "downlink"):
        before = objects(read_json(network / "before" / f"{direction}-qdisc.json", warnings))
        after = objects(read_json(network / "after" / f"{direction}-qdisc.json", warnings))
        old = {str(item.get("handle")): item for item in before}
        rows = []
        for item in after:
            if item.get("kind") != "netem":
                continue
            previous = old.get(str(item.get("handle")), {})
            delta = {key: integer(item.get(key)) - integer(previous.get(key)) for key in ("bytes", "packets", "drops", "overlimits", "requeues")}
            if any(value < 0 for value in delta.values()):
                warnings.append(f"{direction} qdisc counters reset during case")
            rows.append({"handle": item.get("handle"), "options": item.get("options"), "delta": delta,
                         "end_backlog": item.get("backlog"), "end_qlen": item.get("qlen")})
        result[direction] = rows if after else None
    # off 可能已移除规则：从 faults.log 的删除前快照取每条规则最大计数，避免重复相加。
    rules, fault_lines = {}, []
    for path in (network / "after/faults.log", network / "after/iptables.txt", network / "blackhole-end/iptables.txt", network / "blackhole.log"):
        try:
            text = path.read_text()
        except FileNotFoundError:
            continue
        except (OSError, UnicodeError) as error:
            warnings.append(f"cannot read {path.name}: {error}")
            continue
        for line in text.splitlines():
            parts = line.split()
            if len(parts) >= 10 and parts[0].isdigit() and parts[1].isdigit() and parts[2] == "DROP" and "blackhole" in line:
                identity = " ".join(parts[2:])
                previous = rules.get(identity, {"packets": 0, "bytes": 0, "rule": identity})
                previous["packets"] = max(previous["packets"], int(parts[0]))
                previous["bytes"] = max(previous["bytes"], int(parts[1]))
                rules[identity] = previous
            elif "blackhole-start" in line or re.match(r"^(?:start |end )?\d{4}-\d\d-\d\dT", line):
                if line not in fault_lines:
                    fault_lines.append(line)
    result["fault_drop_rules"] = list(rules.values())
    result["fault_dropped_packets"] = sum(rule["packets"] for rule in rules.values()) if rules else None
    result["fault_time_lines"] = fault_lines
    result["fault_count_note"] = "maximum observed per rule across duplicate snapshots; one injection per case; missing evidence stays null"
    return result


def summarize_case(record, index_dir, environment):
    warnings, failures = [], []
    raw_folder = Path(str(record.get("folder", "")))
    folder = raw_folder if raw_folder.is_absolute() else index_dir / raw_folder
    # Evidence folders may have been copied to another machine together with index.json.
    if not folder.exists() and (index_dir / raw_folder.name).exists():
        folder = index_dir / raw_folder.name
    client = read_json(folder / "client.json", warnings, required=True)
    ready = read_json(folder / "ready.json", warnings)
    final = read_json(folder / "server-final.json", warnings)
    live = read_json(folder / "server-live.json", warnings)
    server = final if isinstance(final, dict) else (live if isinstance(live, dict) else {})
    options = field(client, "options", default={}) or {}
    env_args = field(environment, "args", default={}) or {}
    players = integer(field(options, "Players", default=record.get("players", env_args.get("players", 20))))
    begin = integer(field(options, "Warmup", default=field(ready, "warmup_ns", default=float(env_args.get("warmup", 0)) * NS)))
    duration = integer(field(options, "Duration", default=field(ready, "duration_ns", default=float(env_args.get("duration", 0)) * NS)))
    end = begin + duration
    rows = objects(field(client, "clients", default=[]))
    samples = normalize_samples(rows, warnings)
    measured = [sample for sample in samples if begin <= sample["planned_ns"] < end]
    expected = sum(expected_count(player, players, begin, end, end) for player in range(1, players + 1))
    inputs = sample_metrics(measured, expected=expected)
    events = objects(field(server, "Events", "events", default=[]))
    arrivals = server_arrivals(events)
    errors = [{"player": integer(field(row, "Player", "player")), "messages": strings(field(row, "Errors", "errors"))}
              for row in rows if field(row, "Errors", "errors")]
    disconnected = [{"player": integer(field(row, "Player", "player")), "closed_ns": integer(field(row, "ClosedNS", "closed_ns"))}
                    for row in rows if integer(field(row, "ClosedNS", "closed_ns")) > 0]
    server_errors = strings(field(server, "Errors", "errors"))
    server_details = field(server, "Details", "details", default={}) or {}
    relay_errors = strings(field(server_details, "relay_errors"))
    connect_errors = strings(field(client, "connect_errors"))
    if not isinstance(client, dict) or not rows:
        failures.append("client report missing or no connected client rows")
    if len(rows) != players:
        failures.append(f"client rows {len(rows)} != expected players {players}")
    if duration <= 0:
        failures.append("measurement duration unavailable")
    if record.get("orchestration_error"):
        failures.append(str(record["orchestration_error"]))
    if record.get("client_exit") != 0:
        failures.append(f"client exit={record.get('client_exit')}")
    if record.get("server_exit") != 0:
        failures.append(f"server exit={record.get('server_exit')}")
    if not isinstance(final, dict):
        failures.append("final server report missing; live report used if available")
    if errors or disconnected or connect_errors:
        failures.append("client errors/disconnections recorded")
    if server_errors or relay_errors or integer(field(server_details, "send_errors")) > 0:
        failures.append("server errors recorded")
    if not inputs["ack_complete"]:
        failures.append("offered/ACK sample set incomplete")
    if warnings:
        failures.append("input evidence missing or malformed")
    link_rows = []
    for row in rows:
        links = [{"ns": integer(field(item, "NS", "ns")), "active": integer(field(item, "Active", "active")),
                  "switches": integer(field(item, "Switches", "switches"))}
                 for item in objects(field(row, "Links", "links", default=[]))]
        switches, change_times = 0, []
        for link in links:
            if link["switches"] > switches:
                change_times.append(link["ns"])
                switches = link["switches"]
        link_rows.append({"player": integer(field(row, "Player", "player")), "switches": switches,
                          "switch_observed_ns": change_times, "events": links,
                          "peak_sampled_unacknowledged_bytes": integer(field(row, "PeakUnacknowledgedBytes")),
                          "peak_sampled_receive_bytes": integer(field(row, "PeakReceiveBytes"))})
    groups = {}
    for name, selected_players in (("target_player1", {1}), ("other_players", set(range(2, players + 1)))):
        cohort = [sample for sample in measured if sample["player"] in selected_players]
        group_expected = sum(expected_count(player, players, begin, end, end) for player in selected_players)
        selected_rows = [row for row in rows if integer(field(row, "Player", "player")) in selected_players]
        groups[name] = {"input": sample_metrics(cohort, expected=group_expected),
                        "frames": frame_metrics(selected_rows, begin, end),
                        "server_arrivals": arrival_metrics(arrivals, identities(cohort))}
    observation_end = integer(float(field(client, "elapsed_seconds", default=0) or 0) * NS)
    snapshots = snapshot_metrics(rows, samples, arrivals, events, "snapshot" in record, begin, end, observation_end)
    if "snapshot" in record and (not snapshots["requested_ns"] or not snapshots["complete_after_request"]):
        failures.append("requested snapshot missing or did not complete after request")
    network = network_metrics(folder, warnings)
    return {
        "case": {key: record.get(key) for key in ("scenario", "name", "mode", "repeat", "shape", "snapshot", "fault", "fault_seconds")},
        "folder": str(folder), "failed": bool(failures), "failure_reasons": failures,
        "measurement_started": record.get("measurement_started"), "client_exit": record.get("client_exit"), "server_exit": record.get("server_exit"),
        "measurement": {"players": players, "begin_ns": begin, "end_ns": end, "period_ns": PERIOD_NS,
                        "capture_end_ns_by_player": [{"player": integer(field(row, "Player", "player")),
                                                      "ns": integer(field(row, "CaptureEndNS", "capture_end_ns")) or None} for row in rows]},
        "input": inputs, "groups": groups, "frames": frame_metrics(rows, begin, end),
        "disconnected_clients": disconnected, "client_errors": errors, "connect_errors": connect_errors,
        "server_errors": server_errors, "server_relay_errors": relay_errors, "server_details": server_details,
        "server_report_source": "final" if isinstance(final, dict) else ("live" if isinstance(live, dict) else None),
        "server_arrivals": arrival_metrics(arrivals, identities(measured)),
        "snapshot": snapshots,
        "links": {"total_switches": sum(item["switches"] for item in link_rows),
                  "switched_players": sum(item["switches"] > 0 for item in link_rows), "per_player": link_rows,
                  "max_player_sampled_unacknowledged_bytes": max((item["peak_sampled_unacknowledged_bytes"] for item in link_rows), default=None),
                  "max_player_sampled_receive_bytes": max((item["peak_sampled_receive_bytes"] for item in link_rows), default=None),
                  "note": "10ms observations; event times and sampled peaks are not exact transition times or absolute maxima"},
        "network": network, "warnings": warnings,
    }


def display(value):
    return "—" if value is None else f"{value:.2f}" if isinstance(value, float) else str(value)


def markdown(summary):
    lines = ["# Weak-network raw-sample summary", "",
             f"Cases: {len(summary['cases'])}; failed/incomplete: {sum(row['failed'] for row in summary['cases'])}.", "",
             "Latency units are ms. Quantiles pool raw samples with empirical nearest rank; missing samples are never replaced with zero. Applied omissions may be domain coalescing/first-input selection, not transport loss. See JSON completeness counts before comparing percentiles.", "",
             "| Case | Failure | Expected/offered | ACK/applied | Missing ACK/applied | Reject/write fail | ACK p99 | Applied p99 | Frame p99/max/end silence | Closed/switch | Snapshot ms/bytes |",
             "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |"]
    for row in summary["cases"]:
        case, data, snapshot = row.get("case", {}), row.get("input", {}), row.get("snapshot", {})
        name = "/".join(str(case.get(key, "?")) for key in ("scenario", "name", "mode")) + f"/r{case.get('repeat', '?')}"
        gaps = row.get("frames", {}).get("frame_gap_ms", {})
        snap = f"{display(snapshot.get('requested_to_complete_ms'))}/{display(snapshot.get('actual_bytes'))}" if snapshot.get("expected_request") else "—"
        cells = [name, "FAIL" if row.get("failed") else ("NO; applied censored" if not data.get("applied_complete") else "NO"),
                 f"{data.get('expected', '?')}/{data.get('offered', '?')}", f"{data.get('acknowledged', '?')}/{data.get('applied', '?')}",
                 f"{data.get('missing_ack', '?')}/{data.get('missing_applied', '?')}", f"{data.get('producer_rejected', '?')}/{data.get('write_failed', '?')}",
                 display(data.get("ack_enqueue_ms", {}).get("p99")), display(data.get("applied_enqueue_ms", {}).get("p99")),
                 f"{display(gaps.get('p99'))}/{display(gaps.get('max'))}/{display(row.get('frames', {}).get('end_silence_ms', {}).get('max'))}",
                 f"{len(row.get('disconnected_clients', []))}/{row.get('links', {}).get('total_switches', '?')}", snap]
        lines.append("| " + " | ".join(str(cell).replace("|", "\\|").replace("\n", " ") for cell in cells) + " |")
    failed = [row for row in summary["cases"] if row.get("failed")]
    if failed:
        lines.extend(["", "Failures remain in the table:", ""])
        for row in failed:
            label = Path(row.get("folder", "unknown")).name
            reasons = "; ".join(row.get("failure_reasons", []))
            lines.append(f"- `{label}`: {reasons}")
    lines.extend(["", "Snapshot JSON separates player 1 from other players and includes pre/during/post ACK cohorts, pending ACKs at window end, and matched-input server interarrival gaps. Client and server monotonic clocks are never subtracted. UDP-only outage does not impose the same damage on TCP and Hybrid; retain the all-packet comparison separately.", ""])
    return "\n".join(lines)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("index", type=Path, help="compare.py index.json")
    parser.add_argument("--output", type=Path, help="output directory; defaults to index.json directory")
    args = parser.parse_args()
    index = args.index.resolve()
    try:
        records = json.loads(index.read_text(), parse_constant=reject_nonfinite)
    except (OSError, ValueError) as error:
        parser.error(str(error))
    if not isinstance(records, list):
        parser.error("index.json must be a list")
    warnings = []
    environment = read_json(index.parent / "environment.json", warnings) or {}
    rows = []
    for record in records:
        try:
            if not isinstance(record, dict):
                raise ValueError("case record must be an object")
            rows.append(summarize_case(record, index.parent, environment))
        except (OSError, TypeError, ValueError, KeyError, OverflowError) as error:
            # 一个损坏/中断 case 不得从汇总里消失，也不能阻断其他证据的读取。
            rows.append({"case": record if isinstance(record, dict) else {"name": repr(record)},
                         "folder": str(field(record, "folder", default="unknown")), "failed": True,
                         "failure_reasons": [f"cannot summarize case: {error}"], "warnings": []})
    summary = {"schema_version": 1, "index": str(index), "environment_file": str(index.parent / "environment.json"),
               "method": {"quantiles": "pooled raw samples, nearest-rank; no average of per-player percentiles",
                          "measured_cohort": "planned_ns in [warmup, warmup+duration); ACK/applied may arrive during bounded drain",
                          "latency_clocks": "enqueue and planned to ACK/applied on the client; server interarrival only on server",
                          "ack_semantics": "Gate handler response; applied is separate observer-confirmed state after decode/validation",
                          "censoring": "missing ACK/applied and missing clients retained; applied omissions are not assumed network loss",
                          "snapshot_windows": "enqueue cohorts: pre 2s, during request→completion (8s maximum if missing), post 2s",
                          "network": "optional counter evidence; fixed netem seed unsupported on this VM"},
               "warnings": warnings, "cases": rows}
    output = (args.output or index.parent).resolve()
    output.mkdir(parents=True, exist_ok=True)
    for name, body in (("summary.json", json.dumps(summary, indent=2, ensure_ascii=False, allow_nan=False) + "\n"),
                       ("summary.md", markdown(summary))):
        temporary = output / (name + ".tmp")
        temporary.write_text(body)
        temporary.replace(output / name)
    print(output / "summary.json")
    print(output / "summary.md")


if __name__ == "__main__":
    main()
