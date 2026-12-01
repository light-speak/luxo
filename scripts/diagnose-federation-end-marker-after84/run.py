"""Qualify a single-extension row copy against current main and F5."""

from collections import Counter
from hashlib import sha256
from itertools import product
from io import BytesIO
from math import isfinite
from zipfile import BadZipFile, ZipFile
from pathlib import Path
from statistics import median
import gzip
import json
import os
import re
import shutil
import subprocess

NAME = "federation-end-marker-after84"
BRANCH = "refs/heads/diagnostics/federation-parser-placement-amd"
REPO = "light-speak/luxo"
REPO_ID = 1199679598
DRIVER = Path(__file__).resolve().parent
WORKSPACE = DRIVER.parents[1]
SPEC = json.loads((DRIVER / "manifest.json").read_bytes())
BASE = SPEC["main"]
PARENT = SPEC["diagnosticParent"]
CPUS = ("AMD EPYC 7763 64-Core Processor", "Intel(R) Xeon(R) 6975P-C")
SLOTS = range(1, 9)
BENCHSTAT = "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70"
PAIRS = ("AA", "FF", "GG", "AF", "AG", "FG")
SAME = ("AA", "FF", "GG")
STRICT = ("AF", "AG", "FG")
REQUIRED = ("AG", "FG")
TARGET = "BenchmarkMergeDestination/columnar=true/rows=1/direct=true-2"
ROW_TARGET = "BenchmarkMergeDestination/columnar=false/rows=1/direct=true-2"
COLUMNAR_128_TARGET = "BenchmarkMergeDestination/columnar=true/rows=128/direct=true-2"
ROW_SYMBOL = "github.com/light-speak/luxo/pkg/lux/luvia.AppendMerged"
ROW_CALLER = "github.com/light-speak/luxo/pkg/lux/luvia.benchmarkMergeDestination.func1"
PAIRED_STOCK = "^BenchmarkPrimaryKeys$/.*/.*/^baseline=false$"
PAIRED_MARKER = "^BenchmarkFederationMarkerWidth$/.*/.*/.*/^width=1$"
SHAPES = (("row", 1), ("list", 1), ("list", 128), ("page", 128))
FLAG = ("false", "true")
PRIMARY = {f"BenchmarkFederationMarkerWidth/{shape}/rows={rows}/include-key={key}/width=1-2"
           for (shape, rows), key in product(SHAPES, FLAG)}
DESTINATION = {f"BenchmarkMergeDestination/columnar={shape}/rows={rows}/direct={direct}-2"
               for (shape, rows), direct in product((("false", 1), ("true", 1), ("true", 128)), FLAG)}
KEYS = {f"BenchmarkPrimaryKeys/{shape}/keyLast={last}/baseline=false-2"
        for shape, last in product(("row-small", "row-wide", "column-small", "column-batch", "column-many"), FLAG)}
WIDE = {f"BenchmarkFederationMarkerWidth/{shape}/rows={rows}/include-key={key}/width={width}-2"
        for (shape, rows), key, width in product(SHAPES, FLAG, (1, 2, 10))}
ROW = re.compile(r"^(Benchmark\S+)\s+[1-9]\d*\s+\S+ ns/op\s+\S+ B/op\s+\S+ allocs/op$", re.M)

def run(cwd, *args, **options):
    return subprocess.run(args, cwd=cwd, check=True, **options)

def output(cwd, *args):
    return run(cwd, *args, stdout=subprocess.PIPE, text=True).stdout

def git(source, *args, **options):
    if options:
        return run(source, "git", *args, **options)
    return output(source, "git", *args).strip()

def check_inventory(sample, expected, repeats):
    observed = Counter(ROW.findall(sample))
    if observed != {name: repeats for name in expected}:
        raise ValueError(f"unexpected benchmark sample inventory: {observed}")

def check(cwd, command, destination):
    with destination.open("x") as target:
        result = subprocess.run(command, cwd=cwd, stdout=target, stderr=subprocess.STDOUT)
    return result.returncode

def sample(source, cpu, binary, expression):
    try:
        return output(source, "taskset", "-c", cpu, str(binary), "-test.run=^$",
                      "-test.bench=" + expression, "-test.benchmem", "-test.benchtime=200ms",
                      "-test.count=1", "-test.cpu=2", "-test.timeout=3m")
    except subprocess.CalledProcessError as error:
        print(error.stdout, flush=True)
        raise

def evaluate(source, evidence, bin_dir, group, kind, expected, repeats, filenames):
    files = [evidence / name for name in filenames]
    for file in files:
        check_inventory(file.read_text(), expected, repeats)
    csv_path = evidence / f"{group}-{kind}.csv"
    table = [str(bin_dir / "benchstat"), "-alpha", "0.01",
             "-filter", ".unit:(sec/op OR B/op OR allocs/op)", "-format", "csv"]
    with csv_path.open("x") as stats, csv_path.with_suffix(".warnings").open("x") as warnings:
        run(source, *table, *(f"{side}={file}" for side, file in zip(("before", "candidate"), files)),
            stdout=stats, stderr=warnings)
    return csv_path

def schedule():
    for group, pair in product((1, 2), range(1, 11)):
        turn = (group + pair) % len(PAIRS)
        comparisons = PAIRS[turn:] + PAIRS[:turn]
        if group == 2:
            comparisons = comparisons[::-1]
        sides = (0, 1) if (pair + group) % 2 else (1, 0)
        for comparison, side in product(comparisons, sides):
            yield group, pair, comparison, ("left", "right")[side], comparison[side]


def order():
    return "block\tpair\tcomparison\tside\tarm\n" + "".join(
        "\t".join(map(str, row)) + "\n" for row in schedule())


def paired(source, cpu, binaries, evidence, bin_dir):
    def collect(role):
        binary = binaries[role]
        data = sample(source, cpu, binary, "^BenchmarkMergeDestination$")
        data += sample(source, cpu, binary, PAIRED_STOCK)
        data += sample(source, cpu, binaries[role + "-merge"], PAIRED_MARKER)
        return data

    return collect_pairs(source, evidence, bin_dir, PRIMARY | DESTINATION | KEYS, collect)


def collect_pairs(source, evidence, bin_dir, expected, collect):
    (evidence / "order.tsv").write_text(order())
    for group, pair, kind, side, role in schedule():
        data = collect(role)
        check_inventory(data, expected, 1)
        with (evidence / f"g{group}-{kind}-{side}.txt").open("a") as stream:
            stream.write(data)
    groups, controls = {}, {}
    for group, kind in product((1, 2), PAIRS):
        names = [f"g{group}-{kind}-{side}.txt" for side in ("left", "right")]
        stats = evaluate(source, evidence, bin_dir, group, kind, expected, 10, names)
        if kind in SAME:
            reverse = evaluate(source, evidence, bin_dir, group, kind + "-reverse", expected, 10, names[::-1])
            for report in (stats, reverse):
                controls[report.stem] = check(source, [str(bin_dir / "benchgate"), str(report)],
                                              report.with_suffix(".gate.txt"))
        else:
            groups[group, kind] = stats
    gates = {kind: check(source, [str(bin_dir / "benchgate"), *(str(groups[group, kind]) for group in (1, 2))],
                         evidence / f"strict-{kind}.gate.txt") for kind in STRICT}
    return controls, gates


def compile_federation(source, ordinary, merge):
    command = ("go", "test", "-trimpath", "-buildvcs=false", "-c", "-o")
    run(source, *command, str(ordinary), "./pkg/lux/luvia")
    fixture = source / "pkg/lux/luvia/marker_width_diagnostic_test.go"
    assert not fixture.exists()
    shutil.copyfile(DRIVER / "wide_marker_bench_test.go.txt", fixture)
    try:
        run(source, *command, str(merge), "./pkg/lux/luvia")
    finally:
        fixture.unlink()

def row_layout(source, binary):
    wanted = {ROW_SYMBOL, ROW_CALLER, "runtime.memmove"}
    metrics = {}
    for line in output(source, "go", "tool", "nm", "-size", str(binary)).splitlines():
        fields = line.split()
        if len(fields) == 4 and fields[3] in wanted:
            address = int(fields[0], 16)
            metrics[fields[3]] = {"address": address, "mod64": address % 64, "textBytes": int(fields[1])}
    need(set(metrics) == wanted, "compiled row benchmark symbols missing")
    objdump = output(source, "go", "tool", "objdump", "-s", "^" + re.escape(ROW_CALLER) + "$", str(binary))
    calls = [int(match, 16) for match in re.findall(
        rf"(?m)^\s*\S+:\d+\s+(0x[0-9a-f]+)\s+\S+\s+CALL\s+{re.escape(ROW_SYMBOL)}\(SB\)\s*$", objdump)]
    need(calls, "compiled row benchmark does not call AppendMerged")
    return {"binarySHA256": digest(binary.read_bytes()), "symbols": metrics,
            "appendMergedCallAddresses": calls, "appendMergedCallMod64": [call % 64 for call in calls]}


def digest(raw):
    return sha256(raw).hexdigest()


def need(ok, reason):
    if not ok:
        raise RuntimeError(reason)


def save(path, value):
    with path.open("x") as stream:
        json.dump(value, stream, indent=2)
        stream.write("\n")


def event():
    head = git(WORKSPACE, "rev-parse", "HEAD")
    names = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT")
    need(tuple(os.environ[key] for key in names) == (head, REPO, "push", BRANCH, "github-hosted"),
         "wrong hosted diagnostic event")
    need(git(WORKSPACE, "show", "-s", "--format=%P", head) == PARENT
         and git(WORKSPACE, "rev-parse", PARENT + "^{tree}") == SPEC["diagnosticParentTree"],
         "wrong exact diagnostic parent")
    changed = set(git(WORKSPACE, "diff", "--no-renames", "--name-status", PARENT, head).splitlines())
    path = str(DRIVER.relative_to(WORKSPACE))
    expected = {f"M\t{path}/{name}" for name in ("run.py", "manifest.json")}
    expected.add(f"M\t.github/workflows/diagnose-{NAME}.yml")
    need(changed == expected, "unexpected Federation diagnostic files")
    return {"diagnostic": head, "run": int(os.environ["GITHUB_RUN_ID"]), "attempt": int(os.environ["GITHUB_RUN_ATTEMPT"])}


def matches_cpu(cpu):
    return cpu == CPUS[0] == SPEC["routingSupplement"]["cpu"]


def route():
    cpu, = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
            if line.startswith("model name")}
    slot = int(os.environ["SLOT"])
    need(slot in SLOTS, "wrong native matrix slot")
    if matches_cpu(cpu):
        need(output(WORKSPACE, "uname", "-sm").strip() == "Linux x86_64"
             and 'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines(), "wrong hosted runner OS")
    return {**event(), "slot": slot, "cpu": cpu, "matched": matches_cpu(cpu),
            "boot": Path("/proc/sys/kernel/random/boot_id").read_text().strip()}


def apply(source, arm):
    binding = SPEC["patches"][arm]
    last = git(source, "write-tree")
    patch = gzip.decompress((DRIVER / f"{arm}.patch.gz").read_bytes())
    need(digest(patch) == binding["sha256"], "wrong exact product patch")
    git(source, "apply", "--index", "--whitespace=error-all", "-", input=patch)
    need(git(source, "write-tree") == SPEC["arms"][arm]
         and git(source, "diff", "--cached", "--name-only", last).splitlines() == binding["files"],
         "wrong exact patched Federation tree")
    git(source, "diff", "--cached", "--check", last)


def baseline(source):
    need(git(source, "rev-parse", "HEAD") == BASE and git(source, "write-tree") == SPEC["arms"]["A"]
         and git(source, "status", "--porcelain") == "", "wrong exact clean baseline")


def native(evidence):
    event_route = route()
    need(event_route["matched"] and json.loads((evidence / "route.json").read_bytes()) == event_route,
         "native route changed or does not match one of the original CPUs")
    source = WORKSPACE / ".tmp/federation-after84-source"
    bin_dir = Path(os.environ["GOBIN"])
    baseline(source)
    settings = output(source, "go", "env", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED").split()
    need(settings == ["go1.27.4", "linux", "amd64", "v1", "0"], "wrong toolchain")
    cpus = sorted(os.sched_getaffinity(0))
    need(len(cpus) >= 2, "wrong physical affinity")
    affinity = ",".join(map(str, cpus[:2]))
    (evidence / "environment.txt").write_text(output(source, "uname", "-a") + output(source, "lscpu"))
    run(source, "go", "install", BENCHSTAT)
    run(source, "go", "build", "-trimpath", "-o", str(bin_dir / "benchgate"), "./scripts/benchgate")
    binaries = {arm + suffix: bin_dir / f"{arm + suffix}.test" for arm, suffix in product(SPEC["arms"], ("", "-merge"))}
    fixture = DRIVER / "wide_marker_bench_test.go.txt"
    need(digest(fixture.read_bytes()) == SPEC["fixtureSHA256"], "original marker fixture changed")
    for arm in SPEC["arms"]:
        if arm != "A":
            apply(source, arm)
        compile_federation(source, binaries[arm], binaries[arm + "-merge"])
    save(evidence / "source.json", {"binding": SPEC, "route": event_route, "affinity": affinity, "go": settings,
         "binaries": {key: digest(binary.read_bytes()) for key, binary in binaries.items()},
         "benchstat": BENCHSTAT, "stockSet": sorted(DESTINATION | KEYS), "mergeSet": sorted(PRIMARY),
         "wideSet": sorted(WIDE), "wideMode": "absolute-candidate-only", "benchtime": "200ms"})
    for group in (1, 2):
        wide = "".join(sample(source, affinity, binaries["G-merge"], "^BenchmarkFederationMarkerWidth$") for _ in range(3))
        check_inventory(wide, WIDE, 3)
        (evidence / f"width-absolute-g{group}.txt").write_text(wide)
    controls, gates = paired(source, affinity, binaries, evidence, bin_dir)
    save(evidence / "row-layout.json", {arm: row_layout(source, binaries[arm]) for arm in SPEC["arms"]})
    need(route() == event_route, "native host changed before sampling finished")
    save(evidence / "verdict.json", {"sameBinaryControls": controls, "strictGates": gates,
         "rawSHA256": {file.name: digest(file.read_bytes()) for file in sorted(evidence.iterdir()) if file.is_file()}})


def targeted_stock_merge(read, target=TARGET):
    units = ["ns/op", "B/op", "allocs/op"]
    result = {}
    for group, kind in product((1, 2), STRICT):
        sides = []
        for side in ("left", "right"):
            rows = [fields for line in read(f"g{group}-{kind}-{side}.txt").decode().splitlines()
                    if (fields := line.split()) and fields[0] == target]
            need(len(rows) == 10 and all(len(row) == 8 and row[3::2] == units for row in rows),
                 "wrong targeted stock merge sample inventory")
            values = [tuple(map(float, row[2::2])) for row in rows]
            need(all(row[0] > 0 and all(isfinite(item) and item >= 0 for item in row) for row in values),
                 "invalid targeted stock merge samples")
            sides.append(list(zip(*values)))
        result[f"{group}-{kind}"] = {
            unit: {"beforeMedian": median(left), "candidateMedian": median(right),
                   "maximumPositivePair": max(0, *(b-a for a, b in zip(left, right)))}
            for unit, left, right in zip(units, *sides)}
    return result


def read_native(archive, row):
    def read(name):
        return archive.read(name)

    receipt = json.loads(read("source.json"))
    need(receipt["binding"] == SPEC and receipt["route"] == row and receipt["benchstat"] == BENCHSTAT
         and receipt["go"] == ["go1.27.4", "linux", "amd64", "v1", "0"] and receipt["benchtime"] == "200ms"
         and receipt["stockSet"] == sorted(KEYS | DESTINATION) and receipt["mergeSet"] == sorted(PRIMARY)
         and receipt["wideSet"] == sorted(WIDE) and receipt["wideMode"] == "absolute-candidate-only", "wrong native source binding")
    need(set(receipt["binaries"]) == {arm + suffix for arm, suffix in product(SPEC["arms"], ("", "-merge"))}
         and all(re.fullmatch(r"[0-9a-f]{64}", sha) for sha in receipt["binaries"].values()), "missing timed binary digests")
    verdict = json.loads(read("verdict.json"))
    checksums = verdict["rawSHA256"]
    need(set(checksums) == set(archive.namelist()) - {"verdict.json"}
         and all(digest(read(name)) == sha for name, sha in checksums.items()), "native raw artifact incomplete or changed")
    layout = json.loads(read("row-layout.json"))
    need(set(layout) == set(SPEC["arms"]), "wrong row layout arms")
    for arm, entry in layout.items():
        symbols, calls = entry["symbols"], entry["appendMergedCallAddresses"]
        need(entry["binarySHA256"] == receipt["binaries"][arm]
             and set(symbols) == {ROW_SYMBOL, ROW_CALLER, "runtime.memmove"}
             and all(row["textBytes"] > 0 and row["mod64"] == row["address"] % 64 for row in symbols.values())
             and calls and entry["appendMergedCallMod64"] == [address % 64 for address in calls]
             and all(symbols[ROW_CALLER]["address"] <= address <
                     symbols[ROW_CALLER]["address"] + symbols[ROW_CALLER]["textBytes"] for address in calls),
             "row layout is not bound to the timed stock binary")
    need(read("order.tsv").decode() == order(), "paired process order changed")
    for group, kind, side in product((1, 2), PAIRS, ("left", "right")):
        data = read(f"g{group}-{kind}-{side}.txt").decode()
        check_inventory(data, KEYS | DESTINATION | PRIMARY, 10)
        need(re.findall(r"(?m)^cpu: (.+?)\s*$", data) == [row["cpu"]] * 30, "physical CPU differs in paired samples")
    for group in (1, 2):
        data = read(f"width-absolute-g{group}.txt").decode()
        check_inventory(data, WIDE, 3)
        need(re.findall(r"(?m)^cpu: (.+?)\s*$", data) == [row["cpu"]] * 3, "physical CPU differs in width samples")
    controls, gates = verdict["sameBinaryControls"], verdict["strictGates"]
    need(set(controls) == {f"{group}-{kind}{reverse}" for group, kind, reverse in product((1, 2), SAME, ("", "-reverse"))}
         and set(gates) == set(STRICT)
         and all(type(v) is int and v in (0, 1) for v in (*controls.values(), *gates.values())),
         "strict comparator or same-side receipts missing")
    for group, result in {**controls, **{f"strict-{kind}": value for kind, value in gates.items()}}.items():
        gate = read(group + ".gate.txt").decode()
        final = gate.strip().splitlines()[-1]
        need((final.startswith("performance gate passed: ") if result == 0 else bool(re.fullmatch(
            r"performance gate (?:rejected|requires confirmation for) [1-9][0-9]* regression(?: candidate)?\(s\)", final))),
            "unrecognized archived strict gate result")
    return {"strictGates": gates, "sameBinaryControls": controls,
            "targetedStockMerge": targeted_stock_merge(read),
            "targetedRowMerge": targeted_stock_merge(read, ROW_TARGET),
            "targetedColumnar128Direct": targeted_stock_merge(read, COLUMNAR_128_TARGET),
            "rowLayout": layout,
            "targetedPage": {name: targeted_stock_merge(read, name) for name in sorted(PRIMARY)
                             if name.startswith("BenchmarkFederationMarkerWidth/page/")},
            "confirmed": {kind: re.findall(r"(?m)^confirmed performance regression: (.+)$", read(f"strict-{kind}.gate.txt").decode())
                          for kind in gates}}


def summarize():
    active = event()
    source = WORKSPACE / ".tmp/federation-after84-source"
    baseline(source)
    for arm in ("F", "G"):
        apply(source, arm)
    api = f"repos/{REPO}/actions"
    assets = json.loads(output(WORKSPACE, "gh", "api", f"{api}/runs/{active['run']}/artifacts?per_page=100"))["artifacts"]
    slots, errors = [], []
    for slot in SLOTS:
        try:
            name = f"{NAME}-{active['run']}-{active['attempt']}-slot-{slot}"
            meta, = [item for item in assets if item["name"] == name and not item["expired"]]
            run_record = meta["workflow_run"]
            raw = subprocess.check_output(["gh", "api", f"{api}/artifacts/{meta['id']}/zip"], cwd=WORKSPACE)
            need((run_record["id"], run_record["head_sha"], run_record["repository_id"], run_record["head_repository_id"])
                 == (active["run"], active["diagnostic"], REPO_ID, REPO_ID)
                 and len(raw) == meta["size_in_bytes"] and meta["digest"] == "sha256:" + digest(raw), "wrong hosted artifact")
            with ZipFile(BytesIO(raw)) as archive:
                entries = archive.namelist()
                need(archive.testzip() is None and len(entries) == len(set(entries))
                     and not any(entry.endswith(".test") for entry in entries), "invalid archived native files")
                row = json.loads(archive.read("route.json"))
                need(all(row[key] == value for key, value in active.items()) and row["slot"] == slot
                     and row["matched"] is matches_cpu(row["cpu"]) and re.fullmatch(r"[0-9a-f-]{36}", row["boot"]),
                     "invalid archived native route")
                item = {"route": row, "artifact": meta["id"], "digest": meta["digest"]}
                slots.append(item)
                if row["matched"]:
                    item["report"] = read_native(archive, row)
                else:
                    need(entries == ["route.json"], "unmatched runner produced benchmark data")
        except (BadZipFile, RuntimeError, ValueError, KeyError, IndexError, OSError, subprocess.SubprocessError) as error:
            errors.append({"slot": slot, "error": str(error)})
    matched = [slot for slot in slots if "report" in slot]
    unique = len({item["route"]["boot"] for item in slots}) == len(slots)
    has_amd = bool(matched)
    passed = not errors and unique and has_amd and all(not any(item["report"]["sameBinaryControls"].values())
             and all(item["report"]["strictGates"][kind] == 0 for kind in REQUIRED) for item in matched)
    save(WORKSPACE / ".tmp/federation-after84-summary.json", {"event": active, "binding": SPEC, "slots": slots,
         "uniqueBoots": unique, "bothOriginalCPUModels": False, "amdRoutingQualified": has_amd,
         "amdSupplementOnly": True, "errors": errors, "passed": passed, "formalGateWaived": False})
    need(passed, "no complete AMD 7763 witness or unresolved candidate, control, or artifact result")


if __name__ == "__main__":
    import sys

    evidence = WORKSPACE / ".tmp/federation-after84-evidence"
    if sys.argv[1:] == ["--probe"]:
        evidence.mkdir(parents=True)
        row = route()
        save(evidence / "route.json", row)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as stream:
            print(f"matched={str(row['matched']).lower()}", file=stream)
    elif sys.argv[1:] == ["--summary"]:
        summarize()
    else:
        need(not sys.argv[1:], "unknown native command")
        native(evidence)
