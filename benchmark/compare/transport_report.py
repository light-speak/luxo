"""Export a checked stock transport cohort with portable build and run receipts."""

import argparse
from datetime import datetime
from hashlib import sha256
import json
from pathlib import Path
import re
from statistics import median

from reports import paired, read
from run import NATIVE_RPC_BASELINES, TRANSPORT, measurement_shape


NATIVE_MATRIX = (
    ("lrpc-grpc-cleartext", 4096, 8),
    ("lrpc-http2-cleartext", 4096, 8),
    ("lrpc-grpc-cleartext", 4096, 1),
    ("lrpc-http2-cleartext", 4096, 1),
    ("lrpc-grpc-cleartext", 4096, 32),
    ("lrpc-http2-cleartext", 4096, 32),
    ("lrpc-grpc-cleartext", 128, 8),
    ("lrpc-grpc-cleartext", 65536, 8),
    ("grpc-tls-stock", None, None),
)

FRAMEWORK_LABELS = {
    "grpc": "grpc-go",
    "luxo-h2-prototype": "Dedicated Luxo HTTP/2",
    "luxo-rpc": "Luxo LRPC",
}


def digest(file):
    with file.open("rb") as stream:
        checksum = sha256()
        for block in iter(lambda: stream.read(1024 * 1024), b""):
            checksum.update(block)
    return checksum.hexdigest()


def time_key(value):
    match = re.fullmatch(r"(.{19})(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)", value)
    if not match:
        raise ValueError("invalid transport run timestamp")
    seconds, fraction, zone = match.groups()
    return datetime.fromisoformat(seconds + ("+00:00" if zone == "Z" else zone)), (fraction or "").ljust(9, "0")


def portable_command(argv):
    if not argv or Path(argv[0]).name != "runner":
        raise ValueError("transport command must invoke the recorded runner")
    paths = {"-output": "<output>", "-resource-observer": "<resource-observer>"}
    command = ["<runner>"]
    for index, value in enumerate(argv[1:]):
        if argv[index] in paths:
            value = paths[argv[index]]
        elif value.startswith("/"):
            raise ValueError("unclassified local transport command argument")
        command.append(value)
    return command


def verify_command(command, config):
    for flag, key in {
        "-size": "Size", "-concurrency": "Concurrency", "-rounds": "Rounds",
        "-image": "Image", "-baseline-image": "Image",
        "-baseline-framework": "BaselineFramework", "-candidate-framework": "CandidateFramework",
    }.items():
        if command.count(flag) != 1 or command[command.index(flag) + 1:][:1] != [str(config[key])]:
            raise ValueError("runner command differs from its transport manifest")
    if ("-tls" in command) != config["TLS"] or "-observe-host-cpu" not in command or not config["ObserveHostCPU"]:
        raise ValueError("runner command differs from its transport manifest")


def build_manifest(workspace, build, image_id):
    release = read(workspace / "release-source.json")
    if read(build / "release-source.json") != release or (build / "core-revision.txt").read_text().strip() != release["commit"]:
        raise ValueError("transport build does not match the release source")
    image, = read(build / "image.json")
    if image["Id"] != image_id:
        raise ValueError("transport run does not match the stock image")
    binaries = {}
    for line in (build / "binaries.sha256").read_text().splitlines():
        checksum, name = line.split(maxsplit=1)
        name = Path(name).name
        if name not in ("server", "client", "runner") or name in binaries or digest(build / name) != checksum:
            raise ValueError("stock transport binary does not match its build receipt")
        binaries[name] = checksum
    if set(binaries) != {"server", "client", "runner"}:
        raise ValueError("incomplete transport build receipt")
    inputs = digest(build / "source-before.sha256")
    if digest(build / "source-after.sha256") != inputs:
        raise ValueError("transport source changed during the build")
    return {
        "core": release["commit"], "tree": release["tree"], "go": release["goVersion"],
        "toolchain": (build / "toolchain.txt").read_text().strip(),
        "goModSHA256": release["goModSHA256"], "goSumSHA256": release["goSumSHA256"],
        "sourceManifestSHA256": inputs, "binarySHA256": binaries,
        "moduleGraph": (build / "modules.txt").read_text().splitlines(),
        "image": {"id": image_id, "os": image["Os"], "architecture": image["Architecture"]},
    }


def resources(directory, service_chain=False):
    document = read(directory / "resource-summary.json")
    labels = {"client": "client", "server": "server"}
    if service_chain:
        labels["server-downstream"] = "downstream"
    sides = {}
    for tag, data in document["Containers"].items():
        match = re.fullmatch(r"luxo-bench-([a-z-]+)-\d+", tag)
        role = labels.get(match[1]) if match else None
        if role is None or role in sides or data["Error"] or data["Invalid"] or data["Samples"] <= 0:
            raise ValueError("invalid transport resource summary")
        sides[role] = data
    if set(sides) != set(labels.values()):
        raise ValueError("incomplete transport resource summary")
    return {"scope": document["Scope"], **sides}


def environment(directory):
    samples = [json.loads(line) for line in (directory / "environment.jsonl").read_text().splitlines()]
    last = samples[-1]
    after = read(directory / "after.json")
    cpu = read(directory / "host-cpu-summary.json")
    if (not last["Ready"] or last["Sample"]["Error"] or after["Error"] or not after["ThermalOK"]
            or after["SwapOut"] or cpu["CoveredSeconds"] <= 0 or not cpu["Intervals"]):
        raise ValueError("transport environment did not pass its recorded checks")
    before = {key: value for key, value in last["Sample"].items() if key != "Containers"}
    return {"before": before, "after": {key: value for key, value in after.items() if key != "Containers"},
            "hostCPU": cpu}


def round_sample(directory, config):
    result = read(directory / "result.json")
    status = read(directory / "status.json")
    if (result["Size"], result["Concurrency"], result["GoHTTP2ClientProfile"]) != (
        config["Size"], config["Concurrency"], "stock"
    ):
        raise ValueError("recorded transport run configuration differs from the cohort")
    return {
        "round": status["Round"], "started": status["Started"], "finished": status["Finished"],
        "payloadSHA256": result["PayloadSHA256"], "mode": result["Mode"],
        "warmup": result["Warmup"], "measurement": result["Measurement"],
        "resources": resources(directory, config.get("ServiceChain", False)), "environment": environment(directory),
    }


def verify_pair_order(baseline, candidate):
    order = []
    for index, (left, right) in enumerate(zip(baseline, candidate), 1):
        pair = [("baseline", left), ("candidate", right)]
        pair.sort(key=lambda sample: time_key(sample[1]["started"]))
        leading, trailing = (entry[1] for entry in pair)
        expected = "baseline" if index % 2 else "candidate"
        if pair[0][0] != expected or not (
            time_key(leading["started"]) < time_key(leading["finished"])
            <= time_key(trailing["started"]) < time_key(trailing["finished"])
        ):
            raise ValueError(f"invalid transport pair order in round {index}")
        order.append([entry[0] for entry in pair])
    return order


def export(workspace, cohort):
    if not re.fullmatch(r"[a-z0-9]+(?:-[a-z0-9]+)*", cohort):
        raise ValueError("invalid transport cohort name")
    directory = workspace / ".tmp" / cohort
    manifest = read(directory / "paired.json")
    config = manifest["Config"]
    argv = read(directory.with_suffix(".argv.json"))
    command = portable_command(argv)
    verify_command(command, config)
    build_directory = workspace / ".tmp" / Path(argv[0]).parent.name
    if manifest["Baseline"] != manifest["Candidate"] or manifest["Candidate"] != config["Image"]:
        raise ValueError("stock transport cohort requires a single build image")
    build = build_manifest(workspace, build_directory, config["Image"])
    summary = paired(directory)
    if summary != read(directory / "report.json"):
        raise ValueError("transport summary does not match its raw samples")
    samples = {side: [round_sample(directory / side / f"{number:02d}-{row['framework']}", config)
                      for number in range(1, config["Rounds"] + 1)]
               for side, row in summary.items()}
    payloads = {sample["payloadSHA256"] for runs in samples.values() for sample in runs}
    payload = sha256(bytes((index * 31) & 255 for index in range(config["Size"]))).hexdigest()
    if payloads != {payload}:
        raise ValueError("transport comparisons must match the configured echo payload")
    order = verify_pair_order(samples["baseline"], samples["candidate"])
    return {
        "cohort": cohort, "build": build, "runnerCommand": command,
        "payloadBytes": config["Size"], "payloadSHA256": payload, "concurrency": config["Concurrency"],
        "tls": config["TLS"], "rounds": config["Rounds"], "order": order, "policy": manifest["Policy"],
        "summary": summary, "samples": samples,
    }


def export_native_matrix(workspace):
    build = None
    cohorts = {}
    verified = 0
    for workload, size, concurrency in NATIVE_MATRIX:
        payload, workers, key = measurement_shape(workload, size, concurrency)
        record = export(workspace, key)
        rounds, tls, _ = TRANSPORT[workload]
        baseline = NATIVE_RPC_BASELINES.get(workload, "grpc")
        candidate = "luxo-rpc" if workload in NATIVE_RPC_BASELINES else "luxo-h2-prototype"
        shape = (record["payloadBytes"], record["concurrency"], record["rounds"], record["tls"])
        pair = (record["summary"]["baseline"]["framework"], record["summary"]["candidate"]["framework"])
        if shape != (payload, workers, rounds, tls) or pair != (baseline, candidate):
            raise ValueError(f"{key} does not match the native matrix configuration")
        recorded_build = record.pop("build")
        if build is None:
            build = recorded_build
        elif build != recorded_build:
            raise ValueError(f"{key} uses a different stock transport build")
        measurements = [sample["measurement"] for samples in record["samples"].values() for sample in samples]
        if len(measurements) != 2 * rounds or any(sample["Failures"] or sample["Success"] <= 0
                                                  for sample in measurements):
            raise ValueError(f"{key} does not contain complete verified transport samples")
        verified += sum(sample["Success"] for sample in measurements)
        cohorts[key] = record
    return {"build": build, "verifiedRequests": verified, "cohorts": cohorts}


def render_native_matrix(matrix):
    throughput = [
        "| Transport | Payload | Workers | Implementation | Requests/s (median [min–max]) | P50 (µs) | P95 (µs) | P99 (µs) | Pair |",
        "| --- | ---: | ---: | --- | ---: | ---: | ---: | ---: | --- |",
    ]
    resources = [
        "| Pair | Implementation | Client CPU cores | Server CPU cores | Client sampled working set (MiB) | Server sampled working set (MiB) |",
        "| --- | --- | ---: | ---: | ---: | ---: | ---: |",
    ]
    for name, cohort in matrix["cohorts"].items():
        security = "TLS 1.3" if cohort["tls"] else "Cleartext"
        size = cohort["payloadBytes"]
        payload = f"{size // 1024} KiB" if size % 1024 == 0 else f"{size} B"
        for role in ("baseline", "candidate"):
            result = cohort["summary"][role]
            framework = FRAMEWORK_LABELS[result["framework"]]
            rate = result["requestsPerSecond"]
            spread = f"{rate['median']:,.0f} [{rate['min']:,.0f}–{rate['max']:,.0f}]"
            latency = [f"{result['medianLatencyNs'][key] / 1000:.1f}" for key in ("P50Ns", "P95Ns", "P99Ns")]
            row = [security, payload, str(cohort["concurrency"]), framework, spread, *latency, name]
            throughput.append("| " + " | ".join(row) + " |")
            samples = [sample["resources"] for sample in cohort["samples"][role]]
            cpu = [f"{median(sample[side]['Cores'] for sample in samples):.2f}" for side in ("client", "server")]
            memory = [f"{max(sample[side]['SampledPeakWorkingSet'] for sample in samples) / 2**20:.1f}"
                      for side in ("client", "server")]
            resources.append("| " + " | ".join([name, framework, *cpu, *memory]) + " |")
    requests = matrix["verifiedRequests"]
    return "\n".join([
        "## Go direct RPC", "",
        f"{requests:,} measured replies passed byte-for-byte verification. "
        "Latency columns are medians of the per-round percentiles. Runs with the same payload and worker count can belong to different pairs.",
        "", *throughput, "", "### Container resource samples", "",
        "CPU is the median number of cores over the daemon intervals covered by each round. "
        "Sampled working set is the largest observed container working-set sample across rounds.",
        "", *resources,
    ])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workspace", type=Path)
    selection = parser.add_mutually_exclusive_group(required=True)
    selection.add_argument("cohort", nargs="?", help="export one completed stock cohort")
    selection.add_argument("--native-matrix", action="store_true", help="export all native pairs")
    parser.add_argument("--markdown", action="store_true", help="render the full native matrix as Markdown")
    args = parser.parse_args()
    if args.markdown and not args.native_matrix:
        parser.error("--markdown requires --native-matrix")
    result = export_native_matrix(args.workspace) if args.native_matrix else export(args.workspace, args.cohort)
    print(render_native_matrix(result) if args.markdown else json.dumps(result, indent=2))
