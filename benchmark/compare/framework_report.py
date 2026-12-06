"""Export non-overlapping paired framework cohorts from their checked run receipts."""

import argparse
from hashlib import sha256
import json
from pathlib import Path
from statistics import median

from reports import paired, read
from transport_report import portable_command, round_sample, verify_pair_order


FRAMEWORKS = {"kitex-ttheader": "Kitex TTHeader", "kratos-grpc": "Kratos gRPC",
              "luxo-rpc": "Luxo LRPC", "grpc": "grpc-go"}
PAIRS = (("kitex", "kitex-ttheader", "luxo-rpc"), ("kratos", "kratos-grpc", "grpc"))
SIZE = 4096
PAYLOAD_SHA = sha256(bytes((index * 31) & 255 for index in range(SIZE))).hexdigest()


def image_receipt(directory, role, build, reference):
    image, = read(directory / role / "image.json")
    if (image["Id"], image["Os"], image["Architecture"]) != (reference, "linux", "arm64") or build["id"] != reference:
        raise ValueError(f"{directory}: {role} image differs from the build receipt")
    return build


def flag_matches(command, flag, value):
    return command.count(flag) == 1 and command[command.index(flag) + 1:][:1] == [str(value)]


def cohort(directory, builds, adapter, candidate, baseline, workers, chain):
    receipt = read(directory / "paired.json")
    config = receipt["Config"]
    expected = {"Size": SIZE, "Concurrency": workers, "Rounds": 4, "TLS": False,
                "BaselineFramework": baseline, "CandidateFramework": candidate}
    if any(config[key] != value for key, value in expected.items()) or bool(config.get("ServiceChain")) != chain:
        raise ValueError(f"{directory}: unexpected cohort shape")
    command = portable_command(read(directory.with_suffix(".argv.json")))
    expected_flags = {"-size": SIZE, "-concurrency": workers, "-rounds": 4,
                      "-baseline-framework": baseline, "-candidate-framework": candidate,
                      "-baseline-image": receipt["Baseline"], "-image": receipt["Candidate"], "-min-host-idle": 85}
    if any(not flag_matches(command, key, value) for key, value in expected_flags.items()) or (
            ("-service-chain" in command) != chain or "-observe-host-cpu" not in command or "-tls" in command
            or config["Image"] != receipt["Candidate"] or not config["ObserveHostCPU"]):
        raise ValueError(f"{directory}: runner command differs from the captured settings")

    summary = paired(directory)
    if summary != read(directory / "report.json"):
        raise ValueError(f"{directory}: report differs from its measurements")
    samples = {}
    for role, framework in (("baseline", baseline), ("candidate", candidate)):
        samples[role] = [round_sample(directory / role / f"{number:02d}-{framework}", config)
                         for number in range(1, config["Rounds"] + 1)]
    if {sample["payloadSHA256"] for rows in samples.values() for sample in rows} != {PAYLOAD_SHA}:
        raise ValueError(f"{directory}: payload differs from the recorded echo fixture")
    images = builds["images"]
    rejected = directory / "rejected-clock-alignment"
    return {"concurrency": workers, "payloadBytes": SIZE, "payloadSHA256": PAYLOAD_SHA,
            "topology": "two-hop" if chain else "direct", "runnerCommand": command, "policy": receipt["Policy"],
            "coordinatorSHA256": builds["coordinatorSHA256"],
            "coordinatorOverlaySHA256": builds.get("coordinatorOverlaySHA256"),
            "images": {
                "baseline": image_receipt(directory, "baseline", images[baseline if chain else "control"], receipt["Baseline"]),
                "candidate": image_receipt(directory, "candidate", images[adapter], receipt["Candidate"]),
            },
            "clockRejectedArms": sorted(path.name for path in rejected.iterdir()) if rejected.exists() else [],
            "order": verify_pair_order(samples["baseline"], samples["candidate"]),
            "summary": summary, "samples": samples}


def export(direct, chain):
    reports = {}
    cores = set()
    for topology, directories in (("direct", direct), ("two-hop", chain)):
        for workers in ((1, 8, 32) if topology == "direct" else (8,)):
            for adapter, candidate, baseline in PAIRS:
                name = f"{adapter}-{baseline}-4096b-c{workers}"
                inputs = [folder / name for folder in directories if (folder / name / "report.json").is_file()]
                if len(inputs) != 1:
                    raise ValueError(f"expected one accepted {topology} cohort for {name}, got {len(inputs)}")
                directory, = inputs
                builds = read(directory.parent / "builds.json")
                cores.add(builds["core"])
                reports[f"{topology}-{name}"] = cohort(directory, builds, adapter, candidate, baseline,
                                                       workers, topology == "two-hop")
    core, = cores
    verified = sum(run["measurement"]["Success"] for value in reports.values()
                   for side in value["samples"].values() for run in side)
    diagnostics = [run for path in chain if (path / "socket-diagnostics.json").is_file()
                   for run in read(path / "socket-diagnostics.json")]
    if diagnostics:
        actual = [(row["framework"], row["topology"], row["workers"]) for row in diagnostics]
        expected = {(framework, topology, workers) for framework in FRAMEWORKS
                    for topology, workers in (("direct", 1), ("direct", 8), ("direct", 32), ("two-hop", 8))}
        if set(actual) != expected or len(actual) != len(expected) or any(
                row["verifiedCalls"] <= 0 or min(row["loopbackBytes"].values()) <= 0 or row["topology"] == "two-hop"
                and row["calls"] != {"server": row["verifiedCalls"], "downstream": row["verifiedCalls"]}
                for row in diagnostics):
            raise ValueError("socket diagnostics are incomplete or contain an unverified forwarding path")
    return {"core": core, "verifiedRequests": verified, "cohorts": reports, "socketDiagnostics": diagnostics}


def markdown(data):
    head = ["| Path | Workers | Implementation | Requests/s (median [min–max]) | P50 (µs) | P95 (µs) | P99 (µs) |",
            "| --- | ---: | --- | ---: | ---: | ---: | ---: |"]
    rates, usage = [], []
    for value in data["cohorts"].values():
        sides = ["client", "server"]
        if value["topology"] == "two-hop":
            sides.append("downstream")
        for side, stats in value["summary"].items():
            info = [value["topology"], str(value["concurrency"]), FRAMEWORKS[stats["framework"]]]
            rate = stats["requestsPerSecond"]
            latency = [f"{stats['medianLatencyNs'][key] / 1000:.1f}" for key in ("P50Ns", "P95Ns", "P99Ns")]
            rates.append(info + [f"{rate['median']:,.0f} [{rate['min']:,.0f}–{rate['max']:,.0f}]", *latency])
            samples = [run["resources"] for run in value["samples"][side]]
            cores = " / ".join(f"{median(run[role]['Cores'] for run in samples):.2f}" for role in sides)
            memory = " / ".join(f"{max(run[role]['SampledPeakWorkingSet'] for run in samples) / 2**20:.1f}" for role in sides)
            usage.append(info + [cores, memory])
    rows = lambda values: ["| " + " | ".join(row) + " |" for row in values]
    text = [
        "# Go microservice RPC on Linux ARM64", "",
        "Go 1.27.4 on Apple M4 Max with Colima. The fixed 4 KiB cleartext unary calls use TCP loopback within one network "
        "namespace. Direct paths have two client cores and two server cores. Two-hop paths have two client cores and "
        "a separate fixed core for each of the two services. Both services in each chain use the same framework.", "",
        "Kitex v0.16.4 uses its generated Protobuf stubs with TTHeader and a long connection pool. Kratos v3.0.0 "
        "uses generated Protobuf over grpc-go v1.84.0 and a fixed endpoint with `pick_first`. "
        "The native controls use the Luxo LRPC runtime and grpc-go respectively. Kitex logged compatibility warnings "
        "from dynamicgo and sonic/ast under this Go toolchain. Requests use no TLS, compression, or authentication.", "",
        f"All {data['verifiedRequests']:,} timed replies passed byte verification. Four rounds alternate the starting "
        "implementation. Each arm warms up for five seconds, then measures for ten seconds. Latency columns are "
        "medians of per-round percentiles.", "",
        "[Replay the workloads](../../benchmark/compare/README.md#kitex-and-kratos-microservices) · "
        "[Per-round measurements](4891d13-framework-microservices.json)", "",
        "## Throughput and latency", "", *head, *rows(rates), "", "## Container resources", "",
        "Values are client / server / downstream (when present). CPU is the median observed cores. Memory is the largest sampled working set.",
        "", "| Path | Workers | Implementation | CPU cores | Working set (MiB) |",
        "| --- | ---: | --- | ---: | ---: |", *rows(usage)]
    if data.get("socketDiagnostics"):
        text.extend(["", "## Warm sockets and forwarding checks", "",
            "Separate runs observed established sockets twice within each warm workload. The table lists the two observations. "
            "Each two-hop check also counted independent upstream and downstream handler calls. Loopback receive bytes are Linux "
            "interface counters across warm-up and validation, including connection setup and transport traffic.", "",
            "| Path | Workers | Implementation | Upstream sockets | Downstream sockets | Verified calls | Loopback RX B/call |",
            "| --- | ---: | --- | ---: | ---: | ---: | ---: |"])
        for sample in data["socketDiagnostics"]:
            counts = sample["socketCount"]
            sockets = [" / ".join(str(value[port]) for value in counts) if port in counts[0] else "—" for port in ("8080", "8081")]
            text += rows([[sample["topology"], str(sample["workers"]), FRAMEWORKS[sample["framework"]], *sockets,
                           f"{sample['verifiedCalls']:,}", f"{sample['loopbackBytes']['rx'] / sample['verifiedCalls']:,.0f}"]])
    return "\n".join(text) + "\n"


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--direct", type=Path, action="append", required=True, help="root of accepted direct cohorts")
    parser.add_argument("--chain", type=Path, action="append", required=True, help="root of accepted two-hop cohorts")
    parser.add_argument("--markdown", action="store_true")
    args = parser.parse_args()
    data = export(args.direct, args.chain)
    if args.markdown:
        print(markdown(data), end="")
    else:
        print(json.dumps(data, indent=2))
