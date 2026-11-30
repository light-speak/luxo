#!/usr/bin/env python3
"""Measure the two incremental Save changes with the published strict driver."""

from contextlib import ExitStack
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/atomic-save-s4-evidence"
INITIAL_DIAGNOSTIC = "1687be72e605e2f897171a98774d85a15ac011ef"
CARRIER = "573267113c3d8fe21e7d471434b7adf049106ccc"
CARRIER_PARENT = "2efb3cb86f4fe317df7bcccf6402ecdd7ae1ab31"
BRANCH = "refs/heads/diagnostics/atomic-save-s4"
WORKFLOW = ".github/workflows/diagnose-atomic-save-s4.yml"
BINDING_SHA = "f5e833ff8599e6edef29a6caf2bcb9983a590fd2940797c3f22483c7394184f1"
PREFIX = "github.com/light-speak/luxo/"
SYMLINK = "internal/filepublish/publication_symlink_linux.go"
ADDED_PATHS = {WORKFLOW, *(
    str((HERE / name).relative_to(ROOT)) for name in ("s4-native.py", "s4-binding.json",
                                                    "s4a-enoent.patch.gz", "s4b-stack-readlink.patch.gz"))}


def git(*args):
    return subprocess.check_output(("git", "--no-replace-objects", *args), cwd=ROOT)


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def verified_inputs():
    require(tuple(os.environ.get(key) for key in ("RUNNER_ENVIRONMENT", "GITHUB_EVENT_NAME", "GITHUB_REPOSITORY", "GITHUB_REF")) ==
            ("github-hosted", "push", "light-speak/luxo", BRANCH), "wrong hosted workflow")
    require(git("rev-parse", "HEAD", "HEAD^", "HEAD^^", "HEAD^^^").decode().splitlines() ==
            [os.environ["GITHUB_SHA"], INITIAL_DIAGNOSTIC, CARRIER, CARRIER_PARENT],
            "wrong workflow revision or carrier ancestry")
    require(set(git("diff", "--no-renames", "--name-status", INITIAL_DIAGNOSTIC, "HEAD").decode().splitlines()) ==
            {"M\t" + WORKFLOW, "M\t" + str(Path(__file__).resolve().relative_to(ROOT))},
            "diagnostic retry changed a bound case or fixture")
    require(set(git("diff", "--no-renames", "--name-status", CARRIER, "HEAD").decode().splitlines()) ==
            {"A\t" + path for path in ADDED_PATHS}, "diagnostic changed an existing source, driver or fixture")
    git("diff", "--exit-code", "HEAD", "--")
    raw = (HERE / "s4-binding.json").read_bytes()
    require(sha256(raw).hexdigest() == BINDING_SHA, "wrong S4 binding")
    binding = json.loads(raw)
    require(git("rev-parse", CARRIER + "^{tree}").decode().strip() == binding["carrierTree"], "wrong carrier tree")
    for path, digest in binding["carrierFilesSHA256"].items():
        data = (ROOT / path).read_bytes()
        require(data == git("show", f"{CARRIER}:{path}") and sha256(data).hexdigest() == digest, "wrong carrier input " + path)
    anchored = runpy.run_path(str(HERE / "run.py"))
    profiling = runpy.run_path(str(HERE / "profile-fallback.py"))
    require(profiling["CARRIER"] == CARRIER_PARENT, "wrong published profiler carrier")
    return binding, anchored, profiling


def apply_layer(anchored, binding, layer, arm, work):
    cmd = anchored["cmd"]
    require(cmd("git", "write-tree", cwd=arm) == layer["parentTree"], "wrong starting tree for " + layer["product"])
    patch = anchored["product_patch"](binding, work, layer["bundle"], layer["patchSHA256"])
    anchored["apply_patch"](arm, patch)
    require(cmd("git", "write-tree", cwd=arm) == layer["tree"], "wrong resulting tree for " + layer["product"])
    require(cmd("git", "diff", "--cached", "--no-renames", "--name-only", layer["parentTree"], cwd=arm).splitlines()
            == layer["paths"], "wrong changed-path inventory")


def materialize(anchored, binding, carrier, comparison, work, resources):
    arms = anchored["subjects"](carrier, resources, work, "s2")
    s2, s3 = carrier["sourceLayers"]
    apply_layer(anchored, carrier, {**s3, "product": "S3", "parentTree": s2["tree"]}, arms["A"], work)
    for role, arm in arms.items():
        product = comparison["products"][role]
        if product != "S3":
            for layer in binding["sourceLayers"]:
                apply_layer(anchored, binding, layer, arm, work)
                if layer["product"] == product:
                    break
        require(anchored["cmd"]("git", "rev-parse", ":go.mod", ":go.sum", cwd=arm).splitlines() ==
                carrier["source"]["candidateModuleBlobs"], "wrong layered module graph")
    return arms


def quality(candidate, comparison):
    packages = ("./internal/filepublish", "./pkg/lockfile")
    coverage = OUT / "coverage.out"
    tests = OUT / "tests.jsonl"
    with tests.open("wb") as stream, (OUT / "tests.stderr.txt").open("wb") as diagnostics:
        subprocess.run(("go", "test", "-count=1", "-json", "-covermode=set", f"-coverprofile={coverage}", *packages),
                       cwd=candidate, stdout=stream, stderr=diagnostics, check=True)
    passed = set()
    for line in tests.read_text().splitlines():
        row = json.loads(line)
        if row.get("Action") == "pass" and row.get("Test"):
            passed.add(row["Package"].removeprefix(PREFIX) + ":" + row["Test"])
    require(set(comparison["requiredTests"]) <= passed, "a required native regression did not pass")
    with (OUT / "vet.txt").open("wb") as stream:
        subprocess.run(("go", "vet", *packages), cwd=candidate, stdout=stream, stderr=subprocess.STDOUT, check=True)
    raw = subprocess.check_output(("go", "tool", "cover", f"-func={coverage}"), cwd=candidate, text=True)
    (OUT / "coverage-functions.txt").write_text(raw)
    covered = {fields[1] for fields in (line.split() for line in raw.splitlines())
               if len(fields) == 3 and fields[0].startswith(PREFIX + SYMLINK + ":") and fields[2] == "100.0%"}
    require(set(comparison["fullCoverage"]) <= covered, "new Linux publication branches have uncovered statements")


def measured_allocations(raw, caller_line, marker, size):
    samples, locations = raw.split("\nLocations\n", 1)
    callers, targets = set(), set()
    location = None
    for line in locations.split("\nMappings\n", 1)[0].splitlines():
        match = re.match(r"^\s*(\d+):\s+0x", line)
        if match:
            location = match[1]
        if ".benchmarkSaveTargetFallback " in line and f"anchored_fallback_bench_test.go:{caller_line}:" in line:
            callers.add(location)
        if marker in line:
            targets.add(location)
    require(callers and None not in callers and None not in targets, "missing measured Save allocation boundary")
    objects, used = 0, 0
    for line in samples.splitlines():
        row = re.fullmatch(r"\s*(\d+)\s+(\d+)\s+\d+\s+\d+:\s*([0-9 ]+)\s*", line)
        if row:
            count, byte_count = map(int, row.groups()[:2])
            frames = set(row[3].split())
            if count and byte_count == count * size and frames & callers and frames & targets:
                objects += count
                used += byte_count
    return [objects, used]


def allocation_proof(anchored, profiling, comparison, arms, programs, cpu, disk, filesystem, fixture):
    case = comparison["profile"]
    nested = OUT / "allocation-profile"
    nested.mkdir()
    recorder = profiling["record_profiles"]
    recorder.__globals__.update(OUT=nested, CASES=(case,))
    profile = recorder(programs, cpu, disk, filesystem, anchored["ENGINE"])
    caller, = (number for number, line in enumerate(fixture.splitlines(), 1) if line == b"\t\terr := lf.Save(path)")
    iterations = anchored["ENGINE"]["PROFILE_ITERATIONS"]
    if case == "fresh":
        markers = {}
        for role, arm in arms.items():
            path_error, = (number for number, line in enumerate((arm / SYMLINK).read_text().splitlines(), 1)
                           if 'return 0, &os.PathError{Op: "lstat"' in line)
            markers[role] = f".publicationPathType {PREFIX}{SYMLINK}:{path_error}:"
        size = 48
    else:
        markers = {"A": "os.readlink os/file_unix.go:430:", "C": ".publicationReadlink "}
        size = 128
    measured = [{role: measured_allocations((nested / case / f"{pair:02}-{role}.pprof.txt").read_text(),
                                            caller, markers[role], size) for role in arms} for pair in (1, 2)]
    anchored["save"](nested / "profile.json", {"samples": profile, "measuredStackAllocations": measured,
                     "rate": 1, "iterations": iterations, "saveCallerLine": caller, "markers": markers,
                     "appliesToStrictGate": False})
    require(measured == [{"A": [iterations, size * iterations], "C": [0, 0]}] * 2,
            "measured Save still has the targeted allocation or the baseline did not reproduce")
    if case == "live-link":
        with (nested / "escape.txt").open("w") as stream:
            subprocess.run(("go", "build", "-p=1", f"-gcflags={PREFIX}internal/filepublish=-m=2", "./internal/filepublish"),
                           cwd=arms["C"], stdout=stream, stderr=subprocess.STDOUT, check=True)
        raw = (nested / "escape.txt").read_text()
        require("publicationReadlink" in raw and not re.search(r"\b(short escapes to heap|moved to heap: short)\b", raw),
                "readlink buffer heap placement is unverified")


def run():
    binding, anchored, profiling = verified_inputs()
    engine = anchored["ENGINE"]
    cmd, sha, save = (engine[key] for key in ("cmd", "checksum", "save"))
    carrier = json.loads((HERE / "binding.json").read_bytes())
    name, suite = os.environ["ATOMIC_SAVE_COMPARISON"], os.environ["ATOMIC_ANCHORED_SUITE"]
    comparison = binding["comparisons"][name]
    require(suite in {"replacement", "fallback"}, "wrong benchmark suite")
    actual_go = json.loads(cmd("go", "env", "-json", *carrier["go"]))
    require(actual_go == carrier["go"] and not os.getenv("GOFLAGS") and
            tuple(os.getenv(key) for key in ("GOMAXPROCS", "GOTOOLCHAIN", "GOWORK")) == ("1", "local", "off"),
            "wrong native Go configuration")
    source, s3 = carrier["source"], binding["s3"]
    require(s3["tree"] == source["candidateTree"], "wrong draft product tree")
    for commit, tree in ((source["main"], source["mainTree"]), (s3["commit"], s3["tree"])):
        cmd("git", "fetch", "--depth=1", "--no-tags", "origin", commit)
        require(cmd("git", "rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() == [commit, tree], "wrong public source")
    anchored["fallback_pairs"].__globals__["OUT"] = OUT
    engine["measure_pairs"].__globals__["OUT"] = OUT
    cpu = min(os.sched_getaffinity(0))
    with TemporaryDirectory(prefix="atomic-save-s4-", dir=OUT.parent) as scratch, ExitStack() as resources:
        work = Path(scratch)
        arms = materialize(anchored, binding, carrier, comparison, work, resources)
        tools, disk = work / "tools", work / "measurements"
        tools.mkdir()
        disk.mkdir()
        filesystem = engine["mount_identity"](disk)
        require(filesystem["fstype"] == "ext4" and all(engine["mount_identity"](path) == filesystem
                for path in (*arms.values(), tools, OUT)), "sources, binaries and measurements did not share ext4")
        save(OUT / "source.json", {"workflow": os.environ["GITHUB_SHA"], "carrier": CARRIER, "carrierParent": CARRIER_PARENT,
             "bindingSHA256": BINDING_SHA, "comparison": name, "scope": "incremental only", "suite": suite,
             "arms": {role: {"product": comparison["products"][role], "tree": cmd("git", "write-tree", cwd=arm)}
                      for role, arm in arms.items()}, "actualGo": actual_go, "filesystem": filesystem,
             "cpuAffinity": cpu, "uname": cmd("uname", "-a"), "wholeReleaseAcceptance": False})
        if suite == "fallback":
            quality(arms["C"], comparison)
        cmd("go", "build", "-p=1", "-o", tools / "benchgate", "./scripts/benchgate", cwd=arms["A"])
        cmd("go", "install", engine["BENCHSTAT"], cwd=arms["A"], env={**os.environ, "GOBIN": str(tools)})
        save(OUT / "tools.json", {name: sha((tools / name).read_bytes()) for name in ("benchgate", "benchstat")})
        if suite == "replacement":
            fixture = anchored["input_bytes"](carrier, anchored["SHARED"] / "checked-save-bench.go.txt")
            overlays = {engine["FIXTURE"]: fixture}
            collect = engine["measure_pairs"]
        else:
            fixture = anchored["input_bytes"](carrier, HERE / "fallback.go.txt")
            overlays = {}
            collect = anchored["fallback_pairs"]
            for arm in arms.values():
                path = arm / "pkg/lockfile/anchored_fallback_bench_test.go"
                with path.open("xb") as stream:
                    stream.write(fixture)
        programs = {role: engine["compile_benchmark"](arm, role, tools, overlays) for role, arm in arms.items()}
        binary_sha = {role: sha(path.read_bytes()) for role, path in programs.items()}
        require(len(set(binary_sha.values())) == 2, "expected independent benchmark binaries")
        save(OUT / "binaries.json", {role: {"sha256": binary_sha[role], "buildID": cmd("go", "tool", "buildid", path)}
                                     for role, path in programs.items()})
        report = anchored["strict_pairs"](collect, programs, tools, cpu, disk, filesystem)
        save(OUT / "result.json", report)
        if suite == "fallback":
            allocation_proof(anchored, profiling, comparison, arms, programs, cpu, disk, filesystem, fixture)
        require(binary_sha == {role: sha(path.read_bytes()) for role, path in programs.items()}, "benchmark binary changed")
        return int(not report["controlsPassed"] or report["strictGateExit"] != 0)


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
