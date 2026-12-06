"""Validate one SDK/platform workload; this does not certify the measurement host."""

import argparse
import json
import math
import re
from pathlib import Path
from statistics import median

MATCH_FIELDS = (
    "platform", "runtime", "workload", "payload_bytes", "payload_sha256",
    "transport", "concurrency", "warmup_calls", "connection_mode",
)
PAIRED_CLIENTS = ("luxo", "grpc")
SWIFT_CLIENTS = ("urlsession", "luxonio", "grpc")
SWIFT_ORDERS = (
    ("urlsession", "luxonio", "grpc"),
    ("luxonio", "grpc", "urlsession"),
    ("grpc", "urlsession", "luxonio"),
    ("urlsession", "grpc", "luxonio"),
    ("grpc", "luxonio", "urlsession"),
    ("luxonio", "urlsession", "grpc"),
)


def require(condition, message):
    if not condition:
        raise ValueError(message)


def integer(value, minimum=0):
    return type(value) is int and minimum <= value <= (1 << 63) - 1


def measurement_orders(clients, rounds, platform):
    require(integer(rounds, 3), "at least three rounds required")
    if set(clients) == set(PAIRED_CLIENTS):
        return (PAIRED_CLIENTS[::-1] if index % 2 else PAIRED_CLIENTS for index in range(rounds))
    require(set(clients) == set(SWIFT_CLIENTS) and platform == "swift-macos",
            "expected paired clients or all three Swift transports")
    require(rounds % len(SWIFT_ORDERS) == 0, "Swift rounds must be a multiple of six")
    return (SWIFT_ORDERS[index % len(SWIFT_ORDERS)] for index in range(rounds))


def validate(row):
    require(isinstance(row, dict), "run must be an object")
    name = row.get("implementation")
    swift = row.get("platform") == "swift-macos"
    require(name in PAIRED_CLIENTS or (swift and name in SWIFT_CLIENTS), "unknown implementation")
    if name in ("urlsession", "luxonio"):
        require(row.get("transport_backend") == name, "Swift transport backend mismatch")
    for field in ("round", "concurrency", "warmup_calls", "elapsed_ns", "verified_calls"):
        require(integer(row.get(field), 1), "invalid " + field)
    require(integer(row.get("payload_bytes")), "invalid payload size")
    require(integer(row.get("position")) and row["position"] < (3 if swift else 2), "invalid position")
    require(type(row.get("failed_calls")) is int and row["failed_calls"] == 0, "failed calls")
    require(row.get("transport") == "h2-tls", "comparison requires verified TLS HTTP/2")
    require(row.get("connection_mode") == "warm", "cold connections require a separate experiment")
    for field in ("platform", "runtime", "workload"):
        require(isinstance(row.get(field), str) and bool(row[field]), "missing " + field)
    for field in ("payload_sha256", "artifact_sha256"):
        require(isinstance(row.get(field), str) and re.fullmatch(r"[0-9a-f]{64}", row[field]),
                "invalid " + field)
    start, end = row.get("measurement_started_unix_ms"), row.get("measurement_finished_unix_ms")
    require(integer(start, 1) and integer(end, 1) and end >= start, "invalid measurement window")
    # Allow millisecond endpoint quantization, not subsecond VM clock steps.
    require(abs((end - start) * 1_000_000 - row["elapsed_ns"]) <= 2_000_000,
            "wall/monotonic measurement clocks diverged")
    samples = row.get("latencies_ns")
    require(isinstance(samples, list) and len(samples) == row["verified_calls"],
            "every measured call requires a verified response and latency")
    require(all(integer(n) and n <= row["elapsed_ns"] for n in samples), "invalid latency")


def statistics(row):
    values = sorted(row["latencies_ns"])
    result = {"calls": len(values), "elapsed_ns": row["elapsed_ns"],
              "qps": len(values) * 1_000_000_000 / row["elapsed_ns"]}
    for name, percentile in (("p50_ns", 0.50), ("p95_ns", 0.95), ("p99_ns", 0.99)):
        result[name] = values[math.ceil(len(values) * percentile) - 1]
    return result


def group_runs(rows):
    require(isinstance(rows, list) and len(rows) >= 6, "at least three paired rounds required")
    grouped, artifacts = {}, {}
    for row in rows:
        validate(row)
        require(all(row[field] == rows[0][field] for field in MATCH_FIELDS), "workload/config mismatch")
        require(row["verified_calls"] == rows[0]["verified_calls"], "measured call count mismatch")
        name = row["implementation"]
        require(artifacts.setdefault(name, row["artifact_sha256"]) == row["artifact_sha256"],
                "artifact changed between rounds")
        pair = grouped.setdefault(row["round"], {})
        require(name not in pair, "duplicate run")
        pair[name] = row
    require(sorted(grouped) == list(range(1, len(grouped) + 1)), "non-contiguous rounds")
    return grouped


def compare(rows):
    grouped = group_runs(rows)
    if set(grouped[1]) == set(SWIFT_CLIENTS):
        return compare_swift(grouped, rows[0])
    pairs, previous_first = [], None
    for number, pair in sorted(grouped.items()):
        require(set(pair) == set(PAIRED_CLIENTS), "incomplete pair")
        require({r["position"] for r in pair.values()} == {0, 1}, "duplicate order position")
        first = next(name for name, row in pair.items() if row["position"] == 0)
        require(first != previous_first, "run order must alternate")
        previous_first = first
        luxo, grpc = statistics(pair["luxo"]), statistics(pair["grpc"])
        pairs.append({"round": number, "first": first, "luxo": luxo, "grpc": grpc,
                      "qps_ratio": luxo["qps"] / grpc["qps"],
                      "p99_delta_ns": luxo["p99_ns"] - grpc["p99_ns"]})
    return dict(report_fields(grouped, rows[0]), pairs=pairs)


def compare_swift(grouped, first):
    orders = measurement_orders(SWIFT_CLIENTS, len(grouped), first["platform"])
    rounds = []
    for number, order in enumerate(orders, 1):
        group = grouped[number]
        require(set(group) == set(SWIFT_CLIENTS), "incomplete Swift round")
        require(all(group[name]["position"] == position for position, name in enumerate(order)),
                "unexpected Swift run order")
        rounds.append({"round": number, "order": list(order),
                       "clients": {name: statistics(group[name]) for name in order}})
    summary = {}
    for name in SWIFT_CLIENTS:
        runs = [round["clients"][name] for round in rounds]
        values = {field: median(run[field] for run in runs)
                  for field in ("qps", "p50_ns", "p95_ns", "p99_ns")}
        values["qps_range"] = [min(run["qps"] for run in runs), max(run["qps"] for run in runs)]
        summary[name] = values
    return dict(report_fields(grouped, first), rounds=rounds, summary=summary)


def compare_startup(rows):
    grouped = group_runs(rows)
    first = rows[0]
    names = tuple(grouped[1])
    require(len(grouped) % 2 == 0, "startup requires an even number of rounds")
    orders = list(measurement_orders(names, len(grouped), first["platform"]))
    require(first["concurrency"] == first["warmup_calls"] == first["verified_calls"] == 1,
            "startup requires one worker and one verified call per phase")
    for number, order in enumerate(orders, 1):
        group = grouped[number]
        require(set(group) == set(order), "incomplete startup round")
        for position, name in enumerate(order):
            run = group[name]
            require(run["position"] == position and integer(run.get("process_to_first_echo_ns"), 1),
                    "invalid first-echo timing or startup order")
    summary = {}
    for name in names:
        values = sorted(group[name]["process_to_first_echo_ns"] for group in grouped.values())
        summary[name] = {"samples": len(values), "range_ns": [values[0], values[-1]],
                         **{key: values[math.ceil(len(values) * pct) - 1]
                            for key, pct in (("p50_ns", .50), ("p95_ns", .95), ("p99_ns", .99))}}
    report = report_fields(grouped, first)
    report["configuration"]["connection_mode"] = "fresh-client-process"
    return dict(report,
                scope="Fresh client process to its first verified TLS HTTP/2 echo, with a warm server",
                quantiles="Nearest-rank percentiles across process launches", orders=orders, summary=summary)


def report_fields(grouped, first):
    return {
        "scope": "One platform/workload, warm TLS H2; no cross-platform ranking or performance approval",
        "quantiles": "nearest-rank from per-call durations; elapsed is whole batch monotonic duration",
        "configuration": {field: first[field] for field in MATCH_FIELDS},
        "artifacts": {name: row["artifact_sha256"] for name, row in grouped[1].items()},
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("input", type=Path, help="JSON array of raw SDK runs")
    parser.add_argument("--startup", action="store_true", help="summarize first-echo process timings")
    args = parser.parse_args()
    try:
        summarize = compare_startup if args.startup else compare
        result = summarize(json.loads(args.input.read_text()))
    except (ValueError, OSError) as error:
        parser.exit(1, str(error) + "\n")
    print(json.dumps(result, indent=2, allow_nan=False))


if __name__ == "__main__":
    main()
