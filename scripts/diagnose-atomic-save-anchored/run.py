#!/usr/bin/env python3
"""Qualify one Linux Save optimization against the exact unoptimized repair."""

from contextlib import ExitStack
import gzip
import json
import math
import os
from pathlib import Path
import re
import runpy
import statistics
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
SHARED = HERE.parent / "diagnose-atomic-save-linux-cost"
ENGINE = runpy.run_path(str(SHARED / "run.py"))
ROOT, OUT = ENGINE["ROOT"], ENGINE["OUT"]
require, sha, save, cmd = (ENGINE[key] for key in ("require", "checksum", "save", "cmd"))
PAIRS, UNITS = ENGINE["PAIRS"], ENGINE["UNITS"]
PACKAGES = ("./internal/filepublish", "./pkg/lockfile")
FALLBACK_CASES = ("fresh", "live-link", "dangling-link", "reject-directory")


def input_bytes(manifest, path):
    data = path.read_bytes()
    require(sha(data) == manifest["inputsSHA256"][path.name], f"wrong input {path.name}")
    return data


def subjects(manifest, resources, scratch):
    source = manifest["source"]
    checkout = ENGINE["checkout"]
    arms = {name: resources.enter_context(checkout(scratch / name, source["main"])) for name in ("H", "C")}
    baseline_patch, proposal_patch = scratch / "save.patch", scratch / "anchor.patch"
    for path, payload, key in ((baseline_patch, SHARED / "save.patch.gz", "savePatchSHA256"),
                               (proposal_patch, HERE / "anchor.patch.gz", "anchorPatchSHA256")):
        data = gzip.decompress(input_bytes(manifest, payload))
        require(sha(data) == source[key], f"wrong product patch {path.name}")
        path.write_bytes(data)
    for arm in arms.values():
        cmd("git", "apply", "--index", "--whitespace=error-all", baseline_patch, cwd=arm)
        require(cmd("git", "write-tree", cwd=arm) == source["saveTree"], "wrong Save carrier")
    cmd("git", "apply", "--index", "--whitespace=error-all", proposal_patch, cwd=arms["C"])
    require(cmd("git", "write-tree", cwd=arms["C"]) == source["candidateTree"], "wrong proposal tree")
    for arm in arms.values():
        require(cmd("git", "rev-parse", ":go.mod", ":go.sum", cwd=arm).splitlines() == source["moduleBlobs"],
                "different Save module graphs")
        require(sha((arm / ENGINE["FIXTURE"]).read_bytes()) == source["originalSaveFixtureSHA256"],
                "Save or proposal changed the underlying benchmark fixture")
    diff = cmd("git", "diff", "--cached", "--name-only", source["saveTree"], cwd=arms["C"]).splitlines()
    require(diff == source["proposalPaths"], "extra product paths on anchored candidate")
    return arms


def capture_race(role, source, disk, manifest):
    raw = OUT / f"{role}.race.jsonl"
    profile = OUT / f"{role}.race.cover"
    with raw.open("w") as events, (OUT / f"{role}.race.stderr.txt").open("w") as errors:
        proc = subprocess.run(["go", "test", "-json", "-race", "-count=1", "-timeout=8m",
                               "-covermode=atomic", f"-coverprofile={profile}", *PACKAGES],
                              cwd=source, env={**os.environ, "TMPDIR": str(disk)}, stdout=events, stderr=errors)
    require(proc.returncode == 0, f"{role} package race tests failed")
    accepted, packages = set(), set()
    for event in (json.loads(line) for line in raw.read_text().splitlines()):
        require(event["Action"] != "fail", f"{role} race failure in raw events")
        if event["Action"] != "pass":
            continue
        if "Test" in event:
            accepted.add((event["Package"], event["Test"]))
        else:
            packages.add(event["Package"])
    keys = ["github.com/light-speak/luxo/" + path[2:] for path in PACKAGES]
    require(packages == set(keys), f"{role} race package pass inventory does not match")
    required = {tuple(item.split(":", 1)) for item in manifest["commonRaceTests"]}
    if role == "C":
        required.update(tuple(item.split(":", 1)) for item in manifest["candidateRaceTests"])
    require(required <= accepted, f"{role} missing named race passes: {sorted(required - accepted)}")
    (OUT / f"{role}.race.passed.tsv").write_text("".join(f"{pkg}\t{name}\n" for pkg, name in sorted(accepted)))
    return {"testPassCount": len(accepted), "coverageSHA256": sha(profile.read_bytes()),
            "raceEventsSHA256": sha(raw.read_bytes()), "requiredPassed": sorted(required)}


def convert_coverage(path, output):
    with path.open() as source, output.open("w") as dest:
        require(source.readline().strip() == "mode: atomic", "missing native race coverage mode")
        dest.write("mode: set\n")
        for line in source:
            block, count = line.rstrip().rsplit(" ", 1)
            require(count.isdecimal(), "invalid race coverage count")
            dest.write(f"{block} {min(1, int(count))}\n")


def correctness(arms, disk, manifest):
    results = {}
    for role, source in arms.items():
        results[role] = capture_race(role, source, disk, manifest)
        convert_coverage(OUT / f"{role}.race.cover", OUT / f"{role}.race.set.cover")
    delta = OUT / "coverage-delta.json"
    with (OUT / "coverage-delta.log").open("w") as log:
        subprocess.run([sys.executable, "-I", "-B", HERE / "coverage_delta.py", "--base",
                        manifest["source"]["saveTree"], "--before", OUT / "H.race.set.cover", "--after",
                        OUT / "C.race.set.cover", "--output", delta, *PACKAGES], cwd=arms["C"],
                       stdout=log, stderr=subprocess.STDOUT, check=True)
    save(OUT / "correctness.json", {"race": results, "strictPhysicalCoverageDeltaSHA256": sha(delta.read_bytes())})
    return 0


def parse_fallback(raw):
    headers = ["goos: linux", "goarch: amd64", f"pkg: {ENGINE['PACKAGE']}"]
    lines = raw.splitlines()
    require(all(item in lines for item in (*headers, "PASS")), "wrong fallback benchmark identity")
    by_case = {}
    for row in (line.split() for line in lines if line.startswith("Benchmark")):
        match = re.fullmatch(r"BenchmarkSaveTargetFallback/([\w-]+?)(?:-1)?", row[0])
        require(match is not None and match[1] in FALLBACK_CASES and match[1] not in by_case,
                f"unexpected or duplicated fallback case {row[0]}")
        require(len(row) == 8 and row[1] == "100" and set(row[3::2]) == set(UNITS), "wrong fallback measurement protocol")
        metrics = {unit: float(value) for unit, value in zip(row[3::2], row[2::2])}
        require(all(math.isfinite(value) and value >= 0 for value in metrics.values()) and metrics["ns/op"] > 0,
                "invalid fallback benchmark costs")
        by_case[match[1]] = metrics
    require(set(by_case) == set(FALLBACK_CASES), "missing fallback benchmark cases")
    return by_case


def fallback_sample(program, cpu, disk, output):
    args = tuple("-test.bench=^BenchmarkSaveTargetFallback$" if value == "-test.bench=^BenchmarkSaveLoad$" else value
                 for value in ENGINE["ARGS"])
    proc = subprocess.run(["taskset", "-c", str(cpu), program, *args], cwd=ROOT,
                          env={**os.environ, "TMPDIR": str(disk)}, text=True, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT)
    output.write_text(proc.stdout)
    require(proc.returncode == 0, f"fallback benchmark failed: {output.name}")
    return proc.stdout, parse_fallback(proc.stdout)


def fallback_pairs(label, first, second, cpu, disk, filesystem):
    directory = OUT / label
    directory.mkdir()
    paths = [directory / "first.txt", directory / "second.txt"]
    pairs = []
    for i in range(1, PAIRS + 1):
        order = (0, 1) if i % 2 else (1, 0)
        results = {}
        for arm in order:
            require(ENGINE["mount_identity"](disk) == filesystem, "fallback mount changed")
            raw, results[arm] = fallback_sample((first, second)[arm], cpu, disk, directory / f"{i:02}-{arm}.raw.txt")
            with paths[arm].open("a") as stream:
                stream.write(raw if raw.endswith("\n") else raw + "\n")
        delta = {leaf: {unit: results[1][leaf][unit] - results[0][leaf][unit] for unit in UNITS} for leaf in FALLBACK_CASES}
        pairs.append({"order": order, "first": results[0], "second": results[1], "delta": delta})
    require(ENGINE["mount_identity"](disk) == filesystem, "fallback mount changed")
    save(directory / "paired.json", pairs)
    summary = {}
    for leaf in FALLBACK_CASES:
        summary[leaf] = {}
        for unit in UNITS:
            values = [pair["delta"][leaf][unit] for pair in pairs]
            summary[leaf][unit] = {"median": statistics.median(values), "maxPositive": max(0, *values)}
    return paths, summary


def strict_pairs(collect, programs, tools, cpu, disk, filesystem):
    gate, evaluate = ENGINE["gate"], ENGINE["evaluate"]
    h, c = programs["H"], programs["C"]
    controls, paired, tables = {}, {}, {}
    for label, first, second in (("HH", h, h), ("primary", h, c), ("CC", c, c), ("confirmation", h, c)):
        paths, paired[label] = collect(label, first, second, cpu, disk, filesystem)
        tables[label] = gate(tools, label, paths)
        if first == second:
            reverse = gate(tools, label + "-reverse", paths[::-1])
            controls[label] = {"forward": evaluate(tools, label, tables[label]),
                               "reverse": evaluate(tools, label + "-reverse", reverse)}
    code = evaluate(tools, "exact-anchored", tables["primary"], tables["confirmation"])
    passed = not any(status for pair in controls.values() for status in pair.values())
    return {"controls": controls, "controlsPassed": passed, "strictGateExit": code,
            "sameArmAndCrossArmPairDeltas": paired, "previousMainToSaveApprovalApplied": False}


def performance(suite, arms, tools, cpu, disk, filesystem, manifest):
    compiler = ENGINE["compile_benchmark"]
    cmd("go", "build", "-p=1", "-o", tools / "benchgate", "./scripts/benchgate", cwd=arms["H"])
    cmd("go", "install", ENGINE["BENCHSTAT"], cwd=arms["H"], env={**os.environ, "GOBIN": str(tools)})
    if suite == "replacement":
        data = input_bytes(manifest, SHARED / "checked-save-bench.go.txt")
        programs = {role: compiler(source, role, tools, {ENGINE["FIXTURE"]: data}) for role, source in arms.items()}
        collect = ENGINE["measure_pairs"]
    else:
        data = input_bytes(manifest, HERE / "fallback.go.txt")
        programs = {}
        for role, source in arms.items():
            fixture = source / "pkg/lockfile/anchored_fallback_bench_test.go"
            require(not fixture.exists(), "fallback fixture would overwrite existing tests")
            fixture.write_bytes(data)
            programs[role] = compiler(source, role, tools, {})
        collect = fallback_pairs
    fingerprints = {role: sha(program.read_bytes()) for role, program in programs.items()}
    require(len(set(fingerprints.values())) == 2, "expected independent candidate binaries")
    save(OUT / "binary-sha256.json", fingerprints)
    result = strict_pairs(collect, programs, tools, cpu, disk, filesystem)
    require(fingerprints == {role: sha(path.read_bytes()) for role, path in programs.items()}, "binary changed during testing")
    save(OUT / "result.json", result)
    return 0 if result["strictGateExit"] == 0 and result["controlsPassed"] else 1


def run():
    manifest = json.loads((HERE / "binding.json").read_text())
    suite = os.environ["ATOMIC_ANCHORED_SUITE"]
    require(suite in ("correctness", "replacement", "fallback"), "unknown Save diagnostic suite")
    go = {**manifest["go"], "CGO_ENABLED": "1" if suite == "correctness" else "0"}
    require(json.loads(cmd("go", "env", "-json", *go)) == go and os.environ["GOMAXPROCS"] == "1" and
            not os.getenv("GOFLAGS"), "wrong native toolchain or overrides")
    revision = os.environ["GITHUB_SHA"]
    require(cmd("git", "rev-parse", "HEAD") == revision, "wrong diagnostic checkout")
    input_bytes(manifest, SHARED / "run.py")
    input_bytes(manifest, HERE / "coverage_delta.py")
    source = manifest["source"]
    cmd("git", "fetch", "--depth=1", "--no-tags", "origin", source["main"])
    require(cmd("git", "rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() ==
            [source["main"], source["mainTree"]], "wrong release base checkout")
    cpu = min(os.sched_getaffinity(0))
    with TemporaryDirectory(prefix="atomic-save-anchored-", dir=ROOT / ".tmp") as work, ExitStack() as resources:
        work = Path(work)
        arms = subjects(manifest, resources, work)
        disk, tools = work / "measurements", work / "tools"
        disk.mkdir()
        tools.mkdir()
        filesystem = ENGINE["mount_identity"](disk)
        require(all(ENGINE["mount_identity"](path) == filesystem for path in (*arms.values(), tools, OUT)),
                "sources, binaries and scratch do not share the same filesystem")
        save(OUT / "source.json", {**manifest, "workflow": revision, "suite": suite, "actualGo": go,
                                   "cpuAffinity": cpu, "filesystem": filesystem, "uname": cmd("uname", "-a")})
        if suite == "correctness":
            return correctness(arms, disk, manifest)
        return performance(suite, arms, tools, cpu, disk, filesystem, manifest)


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
