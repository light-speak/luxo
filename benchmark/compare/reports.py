"""Aggregate valid measurements in their recorded units."""

from collections import Counter
import json
import math
from statistics import median


LATENCIES = ("P50Ns", "P95Ns", "P99Ns")
BROWSER_TIMINGS = ("requestToBody", "bodyToReady", "requestAndDecode", "commit")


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


def browser_percentiles(values, *, p99=False):
    samples = sorted(values)
    result = {"p50Ms": median(samples), "p95Ms": samples[math.ceil(len(samples) * .95) - 1]}
    if p99:
        result["p99Ms"] = samples[math.ceil(len(samples) * .99) - 1]
    return result


def browser_phase(rows, phase, detailed, label):
    samples = [row[phase] for row in rows]
    if any(not math.isfinite(sample["frameMs"]) or sample["frameMs"] <= 0 for sample in samples):
        raise ValueError(f"invalid browser timing for {label}/{phase}")
    result = browser_percentiles((sample["frameMs"] for sample in samples), p99=detailed)
    if not detailed:
        return result
    for sample in samples:
        network, ready, combined, commit = (sample[key + "Ms"] for key in BROWSER_TIMINGS)
        if not (all(math.isfinite(value) and value >= 0 for value in (network, ready, combined, commit))
                and network + ready <= combined + 1e-6
                and combined <= commit + 1e-6
                and commit <= sample["frameMs"] + 1e-6):
            raise ValueError(f"invalid browser timing for {label}/{phase}")
    for key in BROWSER_TIMINGS:
        result[key] = browser_percentiles((sample[key + "Ms"] for sample in samples), p99=True)
    return result


def browser(path, frameworks, rounds, *, detailed=False):
    runs = read(path)["rows"]
    groups = {(app, framework): [] for app in ("react", "vue") for framework in frameworks}
    width = len(groups)
    if not width or (rounds != 1 and (rounds < width or rounds % width)):
        raise ValueError("browser rounds must cover every journey position equally")
    inventory = Counter((row["number"], row["app"], row["kind"]) for row in runs)
    expected = {(number, *group): 1 for number in range(1, rounds + 1) for group in groups}
    if inventory != expected:
        raise ValueError("incorrect browser journey inventory")
    positions = Counter((row["number"], row["position"]) for row in runs)
    if positions != {(number, position): 1 for number in range(1, rounds + 1) for position in range(width)}:
        raise ValueError("incorrect browser positions within a round")
    for row in runs:
        groups[row["app"], row["kind"]].append(row)
    result = {}
    for (app, framework), rows in groups.items():
        if rounds > 1 and Counter(row["position"] for row in rows) != {n: rounds // width for n in range(width)}:
            raise ValueError(f"unbalanced browser order for {app}/{framework}")
        label = f"{app}/{framework}"
        result[label] = {phase: browser_phase(rows, phase, detailed, label)
                         for phase in ("initial", "next", "detail")}
    return result
