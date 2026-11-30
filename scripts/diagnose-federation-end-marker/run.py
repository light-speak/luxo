from collections import Counter
from hashlib import sha256
from itertools import product
from pathlib import Path
import gzip
import json
import os
import re
import shutil
import subprocess

BASE = "df04239d0cf234fd9d0067ca141bfad056315b33"
BASE_TREE = "71bcfafea9eea9ecbc687e1f2972fa334b236f4c"
CANDIDATE_TREE = "b4674097c4940f1d0eafe5005294fe1c13692830"
PATCH_SHA = "793f33c0c2e5ccbde41efab036afa4de3523426a6edb64777fe7108f79361ded"
BENCHSTAT = "golang.org/x/perf/cmd/benchstat@v0.0.0-20260825160852-19be9d8e6c70"
DRIVER = Path(__file__).resolve().parent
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

def paired(source, cpu, binaries, evidence, bin_dir):
    group_csvs = {}
    controls = {}
    route = {"AA": ("before", "before"), "CC": ("candidate", "candidate"), "AC": ("before", "candidate")}
    for group in (1, 2):
        files = {(kind, side): evidence / f"g{group}-{kind}-{side}.txt"
                 for kind, side in product(route, ("left", "right"))}
        for pair in range(1, 11):
            # Rotate comparison placement and alternate process order within each pair.
            kinds = tuple(route)
            turn = (group + pair) % len(kinds)
            for kind in kinds[turn:] + kinds[:turn]:
                for index in ((0, 1) if (pair + group) % 2 else (1, 0)):
                    role = route[kind][index]
                    binary = binaries[role]
                    data = sample(source, cpu, binary, "^BenchmarkMergeDestination$")
                    data += sample(source, cpu, binary, "^BenchmarkPrimaryKeys$/.*/.*/^baseline=false$")
                    data += sample(source, cpu, binaries[role + "-merge"],
                                   "^BenchmarkFederationMarkerWidth$/.*/.*/.*/^width=1$")
                    with files[kind, ("left", "right")[index]].open("a") as target:
                        target.write(data)
                    check_inventory(data, PRIMARY | DESTINATION | KEYS, 1)
        for kind in route:
            names = [files[kind, side].name for side in ("left", "right")]
            expected = PRIMARY | DESTINATION | KEYS
            csv = evaluate(source, evidence, bin_dir, group, kind, expected, 10, names)
            if kind == "AC":
                group_csvs[group] = csv
                continue
            reversed_csv = evaluate(source, evidence, bin_dir, group, kind + "-reverse", expected, 10, names[::-1])
            for stats in (csv, reversed_csv):
                controls[stats.stem] = check(source, [str(bin_dir / "benchgate"), str(stats)],
                                            stats.with_suffix(".gate.txt"))
    gate = check(source, [str(bin_dir / "benchgate"),
                         str(group_csvs[1]), str(group_csvs[2])], evidence / "strict-performance-gate.txt")
    return controls, gate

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

def main():
    workspace = Path(os.environ["GITHUB_WORKSPACE"])
    source = workspace / ".tmp/federation-source"
    evidence = workspace / ".tmp/federation-evidence"
    bin_dir = Path(os.environ["GOBIN"])
    evidence.mkdir()
    assert git(source, "rev-parse", "HEAD") == BASE
    assert git(source, "write-tree") == BASE_TREE
    assert git(source, "status", "--porcelain") == ""
    assert output(source, "go", "env", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED").split() == [
        "go1.27.4", "linux", "amd64", "v1", "0"]
    cpus = sorted(os.sched_getaffinity(0))
    assert len(cpus) >= 2
    cpu = ",".join(map(str, cpus[:2]))
    (evidence / "environment.txt").write_text(output(source, "uname", "-a") + output(source, "lscpu"))
    run(source, "go", "install", BENCHSTAT)
    run(source, "go", "build", "-trimpath", "-o", str(bin_dir / "benchgate"), "./scripts/benchgate")
    binaries = {name: bin_dir / f"{name}.test" for name in
                ("before", "candidate", "before-merge", "candidate-merge")}
    compile_federation(source, binaries["before"], binaries["before-merge"])
    patch = gzip.decompress((DRIVER / "candidate.patch.gz").read_bytes())
    assert sha256(patch).hexdigest() == PATCH_SHA
    git(source, "apply", "--index", "--whitespace=error", "-", input=patch)
    assert git(source, "write-tree") == CANDIDATE_TREE
    compile_federation(source, binaries["candidate"], binaries["candidate-merge"])
    (evidence / "source.json").write_text(json.dumps({
        "base": BASE, "baseTree": BASE_TREE, "candidateTree": CANDIDATE_TREE,
        "diagnosticCommit": os.environ["GITHUB_SHA"], "patchSHA256": PATCH_SHA, "cpus": cpu,
        "binaries": {key: sha256(binary.read_bytes()).hexdigest() for key, binary in binaries.items()},
        "benchstat": BENCHSTAT, "stockSet": sorted(DESTINATION | KEYS), "mergeSet": sorted(PRIMARY),
        "mergeFixtureSHA256": sha256((DRIVER / "wide_marker_bench_test.go.txt").read_bytes()).hexdigest(),
        "wideSet": sorted(WIDE), "wideMode": "absolute-candidate-only",
        "go": "go1.27.4", "blocks": 2, "pairsPerBlock": 10, "benchtime": "200ms",
    }, indent=2) + "\n")
    for group in (1, 2):
        wide = "".join(sample(source, cpu, binaries["candidate-merge"], "^BenchmarkFederationMarkerWidth$")
                       for _ in range(3))
        check_inventory(wide, WIDE, 3)
        (evidence / f"width-absolute-g{group}.txt").write_text(wide)
    controls, gate = paired(source, cpu, binaries, evidence, bin_dir)
    (evidence / "verdict.json").write_text(json.dumps({
        "sameBinaryControls": controls, "strictProductGate": gate,
        "rawSHA256": {file.name: sha256(file.read_bytes()).hexdigest()
                      for file in sorted(evidence.iterdir()) if file.is_file()},
    }, indent=2) + "\n")
    return 1 if any(controls.values()) or gate else 0

if __name__ == "__main__":
    raise SystemExit(main())
