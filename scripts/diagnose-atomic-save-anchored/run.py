#!/usr/bin/env python3
"""Measure the exact S2 atomic Save against main and the staging-name Save."""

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
FALLBACK_CASES = ("fresh", "live-link", "dangling-link", "reject-directory")


def input_bytes(manifest, path):
    data = path.read_bytes()
    require(sha(data) == manifest["inputsSHA256"][path.name], f"wrong input {path.name}")
    return data


def subjects(manifest, resources, scratch, baseline):
    source = manifest["source"]
    checkout = ENGINE["checkout"]
    arms = {name: resources.enter_context(checkout(scratch / name, source["main"])) for name in ("A", "C")}
    previous = manifest["saveBeforeStagingName"]
    stock = manifest["stockSave"]
    s2 = manifest["s2Save"]
    final_save = product_patch(manifest, scratch, "anchor.patch.gz", previous["patchSHA256"])
    stage_name = product_patch(manifest, scratch, "stage-name.patch.gz", previous["stageNamePatchSHA256"])
    shared_stat = product_patch(manifest, scratch, "shared-fstat.patch.gz", s2["patchSHA256"])
    left = arms["A"]
    right = arms["C"]
    apply_patch(right, final_save)
    require(cmd("git", "write-tree", cwd=right) == previous["tree"], "wrong baseline Save tree")
    apply_patch(right, stage_name)
    require(cmd("git", "write-tree", cwd=right) == stock["tree"], "wrong staging-name Save tree")
    apply_patch(right, shared_stat)
    baseline_tree = source["mainTree"]
    baseline_modules = source["baseModuleBlobs"]
    if baseline == "save":
        apply_patch(left, final_save)
        apply_patch(left, stage_name)
        baseline_tree = stock["tree"]
        baseline_modules = source["candidateModuleBlobs"]
    for path, tree, modules in ((left, baseline_tree, baseline_modules), (right, source["candidateTree"], source["candidateModuleBlobs"])):
        require(cmd("git", "write-tree", cwd=path) == tree, "wrong product tree")
        require(cmd("git", "rev-parse", ":go.mod", ":go.sum", cwd=path).splitlines() == modules,
                "wrong product module graph")
        require(sha((path / ENGINE["FIXTURE"]).read_bytes()) == source["originalSaveFixtureSHA256"],
                "a product arm changed the underlying benchmark fixture")
    diff = cmd("git", "diff", "--cached", "--name-only", source["main"], cwd=arms["C"]).splitlines()
    require(diff == source["proposalPaths"], "unexpected final Save product paths")
    incremental = cmd("git", "diff", "--cached", "--name-only", previous["tree"], cwd=right).splitlines()
    require(incremental == sorted(set(previous["stageNamePaths"]) | set(s2["paths"])),
            "unexpected staging-name or shared stat product paths")
    require(cmd("git", "diff", "--cached", "--name-only", stock["tree"], cwd=right).splitlines() == s2["paths"],
            "unexpected shared stat product paths")
    return arms


def product_patch(manifest, scratch, name, expected):
    data = gzip.decompress(input_bytes(manifest, HERE / name))
    require(sha(data) == expected, f"wrong source patch {name}")
    patch = scratch / name.removesuffix(".gz")
    patch.write_bytes(data)
    return patch


def apply_patch(source, patch):
    cmd("git", "apply", "--index", "--whitespace=error-all", patch, cwd=source)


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
    a, c = programs["A"], programs["C"]
    controls, paired, tables = {}, {}, {}
    for label, first, second in (("AA", a, a), ("primary", a, c), ("CC", c, c), ("confirmation", a, c)):
        paths, paired[label] = collect(label, first, second, cpu, disk, filesystem)
        tables[label] = gate(tools, label, paths)
        if first == second:
            reverse = gate(tools, label + "-reverse", paths[::-1])
            controls[label] = {"forward": evaluate(tools, label, tables[label]),
                               "reverse": evaluate(tools, label + "-reverse", reverse)}
    code = evaluate(tools, "exact-final-save", tables["primary"], tables["confirmation"])
    passed = not any(status for pair in controls.values() for status in pair.values())
    return {"controls": controls, "controlsPassed": passed, "strictGateExit": code,
            "sameArmAndCrossArmPairDeltas": paired, "previousMainToSaveApprovalApplied": False}


def performance(suite, arms, tools, cpu, disk, filesystem, manifest, baseline):
    compiler = ENGINE["compile_benchmark"]
    cmd("go", "build", "-p=1", "-o", tools / "benchgate", "./scripts/benchgate", cwd=arms["A"])
    cmd("go", "install", ENGINE["BENCHSTAT"], cwd=arms["A"], env={**os.environ, "GOBIN": str(tools)})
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
    if suite == "replacement" and baseline == "main":
        timed = measure_fsync(arms["C"], tools, cpu, disk, filesystem, data)
        save(OUT / "fsync.json", timed)
    return 0 if result["strictGateExit"] == 0 and result["controlsPassed"] else 1


def measure_fsync(candidate, tools, cpu, disk, filesystem, fixture):
    publisher = ENGINE["PUBLISHER"]
    timed_source, timed_fixture = ENGINE["fsync_overlay"]((candidate / publisher).read_bytes(), fixture)
    instrumented = ENGINE["compile_benchmark"](candidate, "fsync-attribution", tools,
                                               {publisher: timed_source, ENGINE["FIXTURE"]: timed_fixture})
    fingerprint = sha(instrumented.read_bytes())
    require(ENGINE["mount_identity"](disk) == filesystem, "attribution filesystem changed")
    samples = [ENGINE["measure"](instrumented, cpu, disk, OUT / f"fsync-{i}.raw.txt", diagnostic=True)[1]
               for i in range(1, 4)]
    require(ENGINE["mount_identity"](disk) == filesystem, "attribution filesystem changed")
    require(sha(instrumented.read_bytes()) == fingerprint, "attribution binary changed")
    return {"samples": samples, "candidateBinarySHA256": fingerprint,
            "overlaySHA256": [sha(timed_source), sha(timed_fixture)], "outsideStrictGate": True}


def run():
    manifest = json.loads((HERE / "binding.json").read_text())
    require(os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted" and os.environ.get("GITHUB_EVENT_NAME") == "push"
            and os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
            and os.environ.get("GITHUB_REF") == "refs/heads/diagnostics/atomic-save-anchored",
            "wrong hosted workflow")
    suite = os.environ["ATOMIC_ANCHORED_SUITE"]
    baseline = os.environ["ATOMIC_SAVE_COMPARISON"]
    require(suite in ("replacement", "fallback"), "unknown Save diagnostic suite")
    require(baseline in ("main", "save"), "unknown Save diagnostic baseline")
    go = manifest["go"]
    require(json.loads(cmd("go", "env", "-json", *go)) == go and os.environ["GOMAXPROCS"] == "1" and
            not os.getenv("GOFLAGS"), "wrong native toolchain or overrides")
    revision = os.environ["GITHUB_SHA"]
    require(cmd("git", "rev-parse", "HEAD") == revision
            and cmd("git", "show", "-s", "--format=%P", "HEAD") == manifest["diagnosticParent"],
            "wrong diagnostic checkout or parent")
    input_bytes(manifest, SHARED / "run.py")
    source = manifest["source"]
    cmd("git", "fetch", "--depth=1", "--no-tags", "origin", source["main"])
    require(cmd("git", "rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() ==
            [source["main"], source["mainTree"]], "wrong release base checkout")
    cpu = min(os.sched_getaffinity(0))
    with TemporaryDirectory(prefix="atomic-save-anchored-", dir=ROOT / ".tmp") as work, ExitStack() as resources:
        work = Path(work)
        arms = subjects(manifest, resources, work, baseline)
        disk, tools = work / "measurements", work / "tools"
        disk.mkdir()
        tools.mkdir()
        filesystem = ENGINE["mount_identity"](disk)
        require(all(ENGINE["mount_identity"](path) == filesystem for path in (*arms.values(), tools, OUT)),
                "sources, binaries and scratch do not share the same filesystem")
        save(OUT / "source.json", {**manifest, "workflow": revision, "suite": suite, "actualGo": go,
                                   "baseline": baseline, "cpuAffinity": cpu, "filesystem": filesystem,
                                   "uname": cmd("uname", "-a")})
        return performance(suite, arms, tools, cpu, disk, filesystem, manifest, baseline)


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
