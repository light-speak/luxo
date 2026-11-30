#!/usr/bin/env python3
"""Collect allocation stacks for the exact fresh and live-link Save fixtures."""

from contextlib import ExitStack
import gzip
import json
import math
import os
from pathlib import Path
import runpy
import subprocess
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/atomic-save-fallback-profile-evidence"
CARRIER = "2efb3cb86f4fe317df7bcccf6402ecdd7ae1ab31"
BRANCH = "refs/heads/diagnostics/atomic-save-fallback-profile"
ADDED_PATHS = (
    ".github/workflows/diagnose-atomic-save-fallback-profile.yml",
    "scripts/diagnose-atomic-save-anchored/profile-fallback.py",
)
CASES = ("fresh", "live-link")
ORDERS = (("A", "C"), ("C", "A"))


def verified_driver():
    if (os.environ.get("RUNNER_ENVIRONMENT"), os.environ.get("GITHUB_EVENT_NAME"),
            os.environ.get("GITHUB_REPOSITORY"), os.environ.get("GITHUB_REF")) != (
            "github-hosted", "push", "light-speak/luxo", BRANCH):
        raise ValueError("wrong hosted workflow")
    revision = subprocess.check_output(
        ("git", "rev-parse", "HEAD", "HEAD^"), cwd=ROOT, text=True,
    ).splitlines()
    if revision != [os.environ["GITHUB_SHA"], CARRIER]:
        raise ValueError("wrong profile workflow revision or source carrier")
    changed = subprocess.check_output(
        ("git", "diff", "--name-status", CARRIER, "HEAD"), cwd=ROOT, text=True,
    ).splitlines()
    if changed != ["A\t" + path for path in ADDED_PATHS]:
        raise ValueError("profile changed an existing fixture, tool or product path")
    subprocess.run(("git", "diff", "--exit-code", "HEAD", "--"), cwd=ROOT, check=True)
    return runpy.run_path(str(HERE / "run.py"))


def read_sample(raw, case, iterations, engine):
    require = engine["require"]
    lines = raw.splitlines()
    headers = {"goos: linux", "goarch: amd64", f"pkg: {engine['PACKAGE']}", "PASS"}
    require(headers <= set(lines), "wrong profile benchmark identity")
    rows = [line.split() for line in lines if line.startswith("Benchmark")]
    require(len(rows) == 1, "missing or duplicate profile benchmark result")
    row = rows[0]
    leaf = f"BenchmarkSaveTargetFallback/{case}"
    units = engine["UNITS"]
    require(len(row) == 2 + 2 * len(units) and row[0] in (leaf, leaf + "-1")
            and row[1] == str(iterations) and tuple(row[3::2]) == units, "wrong profile benchmark result")
    result = {unit: float(value) for unit, value in zip(units, row[2::2])}
    require(all(math.isfinite(value) and value >= 0 for value in result.values()) and result["ns/op"] > 0,
            "invalid profile benchmark result")
    return result


def capture(case, directory, program, cpu, scratch, engine):
    cmd, sha, require = (engine[name] for name in ("cmd", "checksum", "require"))
    iterations = engine["PROFILE_ITERATIONS"]
    profile = directory.with_suffix(".pb.gz")
    raw = directory.with_suffix(".stdout.txt")
    stacks = directory.with_suffix(".pprof.txt")
    arguments = (
        "-test.run=^$", f"-test.bench=^BenchmarkSaveTargetFallback$/^{case}$", f"-test.benchtime={iterations}x",
        "-test.count=1", "-test.cpu=1", "-test.benchmem", "-test.memprofilerate=1", f"-test.memprofile={profile}",
    )
    with raw.open("wb") as output:
        subprocess.run(("taskset", "-c", str(cpu), program, *arguments), cwd=ROOT,
                       env={**os.environ, "TMPDIR": str(scratch)}, stdout=output, stderr=subprocess.STDOUT,
                       check=True)
    measurements = read_sample(raw.read_text(), case, iterations, engine)
    require(bool(gzip.decompress(profile.read_bytes())), "empty profile")
    rendered = cmd("go", "tool", "pprof", "-raw", "-symbolize=none", profile)
    require("Period: 1" in rendered.splitlines() and "alloc_objects/count alloc_space/bytes" in rendered,
            "wrong heap profile sample rate or types")
    require("benchmarkSaveTargetFallback" in rendered and "LockFile).Save" in rendered,
            "profile omitted Save fixture or published call stack")
    stacks.write_text(rendered + "\n")
    return {
        "filesSHA256": {path.name: sha(path.read_bytes()) for path in (profile, raw, stacks)},
        "instrumentedBenchmarkOutput": measurements,
    }


def record_profiles(programs, cpu, scratch, filesystem, engine):
    observed = {}
    require, mount = engine["require"], engine["mount_identity"]
    for case in CASES:
        target = OUT / case
        target.mkdir()
        observed[case] = []
        for number, order in enumerate(ORDERS, 1):
            captures = {}
            for role in order:
                require(mount(scratch) == filesystem, "profile filesystem changed")
                captures[role] = capture(case, target / f"{number:02}-{role}", programs[role], cpu, scratch, engine)
            observed[case].append({"order": order, "captures": captures})
    require(mount(scratch) == filesystem, "profile filesystem changed")
    return observed


def run():
    driver = verified_driver()
    engine = driver["ENGINE"]
    cmd, require, sha, save = (engine[name] for name in ("cmd", "require", "checksum", "save"))
    manifest_path = HERE / "binding.json"
    manifest = json.loads(manifest_path.read_bytes())
    driver["input_bytes"](manifest, driver["SHARED"] / "run.py")
    fixture = driver["input_bytes"](manifest, HERE / "fallback.go.txt")
    save_call = b"\t\terr := lf.Save(path)"
    require(fixture.splitlines().count(save_call) == 1, "ambiguous measured Save caller")
    actual_go = json.loads(cmd("go", "env", "-json", *manifest["go"]))
    require(actual_go == manifest["go"] and os.getenv("GOMAXPROCS") == "1" and not os.getenv("GOFLAGS")
            and os.getenv("GOTOOLCHAIN") == "local" and os.getenv("GOWORK") == "off",
            "wrong profile toolchain")
    source = manifest["source"]
    cmd("git", "fetch", "--depth=1", "--no-tags", "origin", source["main"])
    require(cmd("git", "rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() ==
            [source["main"], source["mainTree"]], "wrong release base checkout")
    cpu = min(os.sched_getaffinity(0))
    with TemporaryDirectory(prefix="atomic-save-fallback-profile-", dir=OUT.parent) as scratch, ExitStack() as resources:
        work = Path(scratch)
        arms = driver["subjects"](manifest, resources, work, "main")
        tools, disk = work / "tools", work / "measurements"
        tools.mkdir()
        disk.mkdir()
        mount = engine["mount_identity"]
        filesystem = mount(disk)
        require(filesystem["fstype"] == "ext4" and all(mount(path) == filesystem for path in (*arms.values(), tools, OUT)),
                "sources, binaries and capture did not share the same ext4 filesystem")
        save(OUT / "source.json", {
            "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
            "workflow": os.environ["GITHUB_SHA"], "sourceCarrier": CARRIER, "source": source,
            "carrierBindingSHA256": sha(manifest_path.read_bytes()), "inputsSHA256": manifest["inputsSHA256"],
            "actualGo": actual_go, "cpuAffinity": cpu, "filesystem": filesystem, "uname": cmd("uname", "-a"),
            "fixture": "pkg/lockfile/anchored_fallback_bench_test.go", "saveCallerLine": fixture.splitlines().index(save_call) + 1,
            "rate": 1, "iterations": engine["PROFILE_ITERATIONS"], "cases": CASES, "pairOrders": ORDERS,
            "profileSampleTypes": engine["PROFILE_METRICS"], "scope": "cumulative process; use measured Save caller line",
            "appliesToStrictGate": False,
        })
        programs = {}
        for role, arm in arms.items():
            path = arm / "pkg/lockfile/anchored_fallback_bench_test.go"
            require(not path.exists(), "profile fixture would overwrite an existing test")
            path.write_bytes(fixture)
            programs[role] = engine["compile_benchmark"](arm, role, tools, {})
        fingerprints = {role: sha(program.read_bytes()) for role, program in programs.items()}
        require(len(set(fingerprints.values())) == 2, "profile did not build independent product binaries")
        save(OUT / "binaries.json", {role: {"sha256": fingerprints[role], "buildID": cmd("go", "tool", "buildid", program)}
                                    for role, program in programs.items()})
        pairs = record_profiles(programs, cpu, disk, filesystem, engine)
        require(fingerprints == {role: sha(program.read_bytes()) for role, program in programs.items()},
                "profile binary changed during capture")
    save(OUT / "profile.json", {"sourceSHA256": sha((OUT / "source.json").read_bytes()),
                                "binariesSHA256": sha((OUT / "binaries.json").read_bytes()), "cases": pairs,
                                "temporaryResourcesRemoved": True})


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        run()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
