"""Pack the verified PostgreSQL rows without local paths or transient container names."""
import argparse
from base64 import b64decode
from collections import Counter
from datetime import datetime
from hashlib import sha256
import json
import math
from pathlib import Path
import re
from statistics import median

FRAMEWORKS = {"gin-gorm", "ent-gin", "luxo-binary", "gqlgen-pg", "connect-pg"}
CODECS = {"connect-pg", "connect-json-pg"}
METRICS = {"RPS": "Throughput", "P50Ns": "P50Ns", "P95Ns": "P95Ns", "P99Ns": "P99Ns"}
SOURCE = ("core", "coreTree", "go", "publishedInputsSHA256")
DATASET = ("seedSHA256", "image", "databaseImage", "environment", "bundleSHA256", "linkedModules")


def read(file):
    return json.loads(file.read_text())


def contract_case(path, framework, case_name):
    stem = framework + "-h2"
    cases = read(path / (stem + "-cases.json"))
    trace = (path / (stem + ".log")).read_text().splitlines()
    observations = [json.loads(line.split("CONTRACT_OBSERVATION ", 1)[1])
                    for line in trace if "CONTRACT_OBSERVATION " in line]
    if len(cases) != len(observations):
        raise ValueError(f"missing contract observations for {framework}")
    return {case["name"]: observed for case, observed in zip(cases, observations)}[case_name]


def time_key(value):
    match = re.fullmatch(r"(.{19})(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)", value)
    if match is None:
        raise ValueError(f"invalid status timestamp: {value}")
    seconds, fraction, zone = match.groups()
    return (datetime.fromisoformat(seconds + ("+00:00" if zone == "Z" else zone)),
            (fraction or "").ljust(9, "0"))


def run_order(directory, cases, rounds, frameworks):
    by_round = {number: [] for number in range(1, rounds + 1)}
    for case in cases:
        number, framework = case["Round"], case["Framework"]
        status = read(directory / f"{number:02d}-{framework}" / "status.json")
        if (status["Round"], status["Framework"]) != (number, framework) or not status["Valid"] or status["Error"]:
            raise ValueError(f"invalid run status: {number}/{framework}")
        by_round[number].append((time_key(status["Started"]), framework))
    order = [[framework for _, framework in sorted(by_round[number])] for number in by_round]
    if any(len(row) != len(frameworks) or set(row) != frameworks for row in order):
        raise ValueError("incomplete run order")
    expected = {name: rounds // len(frameworks) for name in frameworks}
    if any(Counter(column) != expected for column in zip(*order)):
        raise ValueError("run order is not balanced")
    return order


def portable_command(file):
    executable, *args = read(file)
    if Path(executable).name != "runner":
        raise ValueError("unexpected query runner")
    local_paths = {
        "-resource-observer": "<resource-observer>",
        "-output": "<output>",
        "-query-assets": "<query-assets>",
    }
    command = ["<runner>"]
    for index, arg in enumerate(args):
        previous = args[index - 1] if index > 0 else ""
        if previous in local_paths:
            arg = local_paths[previous]
        elif arg.startswith("/"):
            raise ValueError("unclassified local runner argument")
        command.append(arg)
    return command


def image_description(file, expected):
    image, = read(file)
    if image["Id"] != expected:
        raise ValueError(f"unexpected image for {file.name}")
    return {"id": image["Id"], "os": image["Os"], "architecture": image["Architecture"],
            "repositoryDigests": image["RepoDigests"]}


def validate_phase(phase):
    rates = phase["Success"] / phase["ElapsedSeconds"] if phase["ElapsedSeconds"] > 0 else 0
    if (phase["Failures"] or phase["FirstError"] or rates <= 0
            or not math.isclose(phase["Throughput"], rates, rel_tol=1e-9)
            or not 0 < phase["P50Ns"] <= phase["P95Ns"] <= phase["P99Ns"] < math.inf):
        raise ValueError("invalid counted query phase")


def verify_summary(row, samples):
    for sample in samples:
        validate_phase(sample["warmup"])
        validate_phase(sample["measurement"])
    for key, metric in METRICS.items():
        values = [sample["measurement"][metric] for sample in samples]
        if row[key] != {"Min": min(values), "Median": median(values), "Max": max(values)}:
            raise ValueError(f"query summary differs from the recorded samples for {row['Framework']}/{key}")


def linked_modules(assets, artifacts):
    modules = {}
    for name in sorted(artifacts):
        server = "connect-pg" if name == "connect-json-pg" else name
        modules[name] = {
            fields[2]: fields[3] for line in (assets / (server + "-modules.txt")).read_text().splitlines()
            if (fields := line.split("\t"))[:2] == ["", "dep"]
        }
    return modules


def measured_exchange(timing, contract, bound_json):
    response = timing.get("PreflightResponse")
    expected = contract["responseBodyBytes"]
    if bound_json:
        if not response:
            raise ValueError("missing JSON preflight response")
        payload = b64decode(response, validate=True)
        expected = len(payload)
    elif response:
        raise ValueError("unexpected JSON preflight response")
    if (timing["RequestBytes"], timing["ResponseBytes"]) != (contract["requestBodyBytes"], expected):
        raise ValueError("timed body lengths do not match the verified exchange")
    result = {"requestBodyBytes": timing["RequestBytes"], "responseBodyBytes": timing["ResponseBytes"]}
    if bound_json:
        result["preflightResponseSHA256"] = sha256(payload).hexdigest()
    return result


def pack(workspace, workload, dataset, *, codecs=False):
    frameworks, rounds = (CODECS, 4) if codecs else (FRAMEWORKS, 5)
    suffix = "-connect-codecs" if codecs else "-connect"
    if dataset == "mixed":
        suffix += "-mixed"
    directory = workspace / ".tmp" / (workload + suffix)
    result = read(directory / "report.json")
    if not result["Complete"] or result["Issues"]:
        raise ValueError("refusing to export an incomplete query group")
    config = result["Config"]
    if (config["QueryProtocol"] != "h2" or config["Concurrency"] != 8 or config["Rounds"] != rounds
            or bool(config.get("QueryConnectCodecs")) != codecs):
        raise ValueError("unexpected measurement configuration")
    rows = {row["Framework"]: row for row in result["Rows"]}
    if set(rows) != frameworks or len(result["Cases"]) != len(frameworks) * rounds:
        raise ValueError("unexpected query group inventory")
    order = run_order(directory, result["Cases"], rounds, frameworks)
    assets = Path(config["QueryAssets"])
    verification = read(assets / "verification.json")
    source = read(workspace / "release-source.json")
    if verification["dataset"] != dataset or set(verification["frameworks"]) != frameworks:
        raise ValueError("query fixture provenance mismatch")
    verified = Path(verification["verified"])
    contract = read(verified / "metadata.json")
    if contract["failed"] or verification["image"] != config["Image"]:
        raise ValueError("query contract and timing provenance disagree")
    manifest = read(directory / "manifest.json")
    recorded_keys = ("Image", "QueryProtocol", "QueryCase", "Rounds", "Concurrency")
    if any(manifest[key] != config[key] for key in recorded_keys) or manifest["QueryDatabase"] != contract["image"]:
        raise ValueError("measurement manifest and report disagree")
    case_name = config["QueryCase"]
    for framework, row in rows.items():
        row["contract"] = contract_case(verified, framework, case_name)
        raw = []
        for case in sorted(result["Cases"], key=lambda item: item["Round"]):
            if case["Framework"] != framework:
                continue
            timing = case["Result"]
            if not timing["Valid"] or timing["Error"] or timing["Workers"] != config["Concurrency"]:
                raise ValueError("invalid timed exchange")
            exchange = measured_exchange(timing, row["contract"], framework == "connect-json-pg")
            number = case["Round"]
            raw.append({"round": number, "position": order[number - 1].index(framework) + 1,
                        "manifestSHA256": timing["ManifestSHA256"], "warmup": timing["Warmup"],
                        "measurement": timing["Measurement"], "resources": case["Resources"], **exchange})
        if [entry["round"] for entry in raw] != list(range(1, rounds + 1)):
            raise ValueError("incomplete framework cohort")
        verify_summary(row, raw)
        row["samples"] = raw
    bundle = read(assets / "bundle-sha256.json")
    seed = sha256((assets / "seed.sql").read_bytes()).hexdigest()
    if bundle["seed.sql"] != seed:
        raise ValueError("query seed does not match its build digest")
    image = image_description(directory / "image.json", config["Image"])
    database = image_description(directory / "database/image.json", contract["image"])
    proof = {}
    if codecs:
        sql_bytes = (assets / "same-sql.json").read_bytes()
        sql = json.loads(sql_bytes)
        if (sha256(sql_bytes).hexdigest() != bundle["same-sql.json"]
                or sql != contract["matchingSQL"] or set(sql) != {"h1", "h2"}):
            raise ValueError("missing identical SQL proof for the codec comparison")
        if any(row["contract"]["sql"] != sql["h2"][case_name] for row in rows.values()):
            raise ValueError("the published codec SQL differs from the verified trace")
        proof = {"matchingSQL": {protocol: cases[case_name] for protocol, cases in sql.items()},
                 "sharedServerSHA256": bundle["connect-pg"]}
    return {"dataset": dataset, "case": case_name, "core": source["commit"], "coreTree": source["tree"],
            "go": source["goVersion"], "seedSHA256": seed, "image": image["id"], "databaseImage": database["id"],
            "protocol": config["QueryProtocol"], "tls": manifest["TLS"],
            "environment": {"server": image, "database": database},
            "publishedInputsSHA256": read(assets / "sources.json"),
            "bundleSHA256": bundle, "linkedModules": linked_modules(assets, frameworks), **proof,
            "runnerCommand": portable_command(directory.with_suffix(".argv.json")),
            "concurrency": config["Concurrency"], "rounds": config["Rounds"], "order": order, "frameworks": rows}


def pack_dataset(workspace, dataset, *, codecs=False):
    narrow = pack(workspace, "pg-projected", dataset, codecs=codecs)
    wide = pack(workspace, "pg-wide", dataset, codecs=codecs)
    if any(narrow[key] != wide[key] for key in (*SOURCE, *DATASET)):
        raise ValueError("wide and narrow workloads do not share the same query build and fixture")
    return (
        {key: narrow[key] for key in SOURCE},
        {**{key: narrow[key] for key in DATASET},
         "cases": {label: {key: value for key, value in row.items() if key not in (*SOURCE, *DATASET, "dataset")}
                   for label, row in (("narrow", narrow), ("wide", wide))}},
    )


def report(workspace, mixed_workspace=None, codec_workspace=None):
    source, original = pack_dataset(workspace, "large")
    datasets = {"original": original}
    if mixed_workspace is not None:
        mixed_source, datasets["mixed"] = pack_dataset(mixed_workspace, "mixed")
        if mixed_source != source:
            raise ValueError("original and mixed workloads were built from different query inputs")
    output = {**source, "datasets": datasets}
    if codec_workspace is not None:
        codec_source, control = pack_dataset(codec_workspace, "large", codecs=True)
        if any(codec_source[key] != source[key] for key in ("core", "coreTree", "go")):
            raise ValueError("codec control uses a different Luxo or Go revision")
        if control["seedSHA256"] != original["seedSHA256"]:
            raise ValueError("codec control uses a different original fixture seed")
        output["codecControl"] = {**codec_source, **control}
    return output


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("workspace", type=Path)
    parser.add_argument("--mixed-workspace", type=Path)
    parser.add_argument("--codec-workspace", type=Path)
    args = parser.parse_args()
    print(json.dumps(report(args.workspace, args.mixed_workspace, args.codec_workspace), indent=2, ensure_ascii=False))


if __name__ == "__main__":
    main()
