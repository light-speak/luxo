"""Aggregate valid measurements in their recorded units."""

from collections import Counter
import json
import math
from statistics import median


LATENCIES = ("P50Ns", "P95Ns", "P99Ns")


def read(path):
    return json.loads(path.read_bytes())


def run_metrics(directory, round_number, framework):
    row = read(directory / "result.json")
    status = read(directory / "status.json")
    if not row["Valid"] or not status["Valid"] or row["Error"] or status["Error"]:
        raise ValueError(f"{directory}: invalid case")
    if (row["Framework"], status["Framework"], status["Round"]) != (framework, framework, round_number):
        raise ValueError(f"{directory}: wrong case identity")
    for phase in ("Warmup", "Measurement"):
        numbers = row[phase]
        values = [numbers[key] for key in ("ElapsedSeconds", "Throughput", *LATENCIES)]
        if numbers["Failures"] or numbers["Success"] <= 0 or not all(math.isfinite(x) and x > 0 for x in values):
            raise ValueError(f"{directory}: invalid {phase} measurements")
        if not math.isclose(numbers["Throughput"], numbers["Success"] / numbers["ElapsedSeconds"], rel_tol=1e-9):
            raise ValueError(f"{directory}: throughput does not match the measured calls")
        if not numbers["P50Ns"] <= numbers["P95Ns"] <= numbers["P99Ns"]:
            raise ValueError(f"{directory}: quantiles are out of order")
    return row["Measurement"]


def paired(directory):
    config = read(directory / "paired.json")["Config"]
    result = {}
    for role in ("baseline", "candidate"):
        framework = config[role.capitalize() + "Framework"]
        side = directory / role
        expected = [f"{number:02d}-{framework}" for number in range(1, config["Rounds"] + 1)]
        if not expected or {entry.name for entry in side.iterdir() if entry.is_dir()} != set(expected):
            raise ValueError(f"{side}: incorrect run inventory")
        runs = [run_metrics(side / name, number, framework) for number, name in enumerate(expected, 1)]
        qps = [row["Throughput"] for row in runs]
        result[role] = {
            "framework": framework, "rounds": len(runs), "requestsPerSecond": {
                "min": min(qps), "median": median(qps), "max": max(qps)},
            "medianLatencyNs": {key: median(row[key] for row in runs) for key in LATENCIES},
        }
    return result


def browser(path, frameworks, rounds):
    runs = read(path)["rows"]
    groups = {(app, framework): [] for app in ("react", "vue") for framework in frameworks}
    inventory = Counter((row["number"], row["app"], row["kind"]) for row in runs)
    expected = {(number, *group): 1 for number in range(1, rounds + 1) for group in groups}
    if inventory != expected:
        raise ValueError("incorrect browser journey inventory")
    for row in runs:
        groups[row["app"], row["kind"]].append(row)
    result = {}
    for (app, framework), rows in groups.items():
        if rounds > 1 and Counter(row["position"] for row in rows) != {n: rounds // 8 for n in range(8)}:
            raise ValueError(f"unbalanced browser order for {app}/{framework}")
        phases = {}
        for phase in ("initial", "next", "detail"):
            frames = sorted(r[phase]["frameMs"] for r in rows)
            if any(not math.isfinite(x) or x <= 0 for x in frames):
                raise ValueError(f"invalid browser timing for {app}/{framework}/{phase}")
            phases[phase] = {"p50Ms": median(frames), "p95Ms": frames[math.ceil(rounds * .95) - 1]}
        result[f"{app}/{framework}"] = phases
    return result
