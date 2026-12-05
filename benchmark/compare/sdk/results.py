"""Validate one SDK/platform workload; this does not certify the measurement host."""

import argparse
import json
import math
import re
from pathlib import Path

MATCH_FIELDS = (
    "platform", "runtime", "workload", "payload_bytes", "payload_sha256",
    "transport", "concurrency", "warmup_calls", "connection_mode",
)


def require(condition, message):
    if not condition:
        raise ValueError(message)


def integer(value, minimum=0):
    return type(value) is int and minimum <= value <= (1 << 63) - 1


def validate(row):
    require(isinstance(row, dict), "run must be an object")
    require(row.get("implementation") in ("luxo", "grpc"), "unknown implementation")
    for field in ("round", "concurrency", "warmup_calls", "elapsed_ns", "verified_calls"):
        require(integer(row.get(field), 1), "invalid " + field)
    require(integer(row.get("payload_bytes")), "invalid payload size")
    require(type(row.get("position")) is int and row["position"] in (0, 1), "invalid position")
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
    pairs, previous_first = [], None
    for number, pair in sorted(grouped.items()):
        require(set(pair) == {"luxo", "grpc"}, "incomplete pair")
        require({r["position"] for r in pair.values()} == {0, 1}, "duplicate order position")
        first = next(name for name, row in pair.items() if row["position"] == 0)
        require(first != previous_first, "run order must alternate")
        previous_first = first
        luxo, grpc = statistics(pair["luxo"]), statistics(pair["grpc"])
        pairs.append({"round": number, "first": first, "luxo": luxo, "grpc": grpc,
                      "qps_ratio": luxo["qps"] / grpc["qps"],
                      "p99_delta_ns": luxo["p99_ns"] - grpc["p99_ns"]})
    return {
        "scope": "One platform/workload, warm TLS H2; no cross-platform ranking or performance approval",
        "quantiles": "nearest-rank from per-call durations; elapsed is whole batch monotonic duration",
        "configuration": {field: rows[0][field] for field in MATCH_FIELDS},
        "artifacts": {name: row["artifact_sha256"] for name, row in grouped[1].items()},
        "pairs": pairs,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("input", type=Path, help="JSON array of raw paired runs")
    args = parser.parse_args()
    try:
        result = compare(json.loads(args.input.read_text()))
    except (ValueError, OSError) as error:
        parser.exit(1, str(error) + "\n")
    print(json.dumps(result, indent=2, allow_nan=False))


if __name__ == "__main__":
    main()
