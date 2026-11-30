"""Attribute allocations on the exact generated TCP teardown fixture."""

from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/stream-generated-close-allocations"
PARENT = "44fb097e8a3ea23961d48efd88fb36d0176bda79"
REF = "refs/heads/diagnostics/stream-generated-close-allocations"
LEAF = "BenchmarkGeneratedGatewayTCPDisconnect/Owned=24-2"
ORDER = ("A", "H", "H", "A")
ROLES = {"A": "base", "H": "candidate"}
ITERATIONS = 48
STACKS = {
    "setup": "generatedGatewayClose.*open|subscribePreparedMode|SubscribeForwardedStream|SubscribeContext|prepareStreamHandler|dialReserved",
    "disconnect": "generatedGatewayCloseSession.disconnect|connectionSubscriptions.*close|releaseStreamSource|invokeStreamSourceRelease|Subscription.*Close|waitForClose",
    "concurrent-completion": "writeSubscription|StreamHub.*finish|Subscription.*readLoop|Subscription.*finish|poolConn.*Close",
}
TRACE_SEPARATOR = b"\n-----------+-------------------------------------------------------\n"


def isolated_command(args, cwd):
    # The original namespace wrapper replaces this global call. No raw path.
    return call(*args, cwd=cwd)


def write_stacks(go, driver, source, binary, profile, target):
    for sample_type in ("alloc_objects", "alloc_space"):
        raw = driver["call"](go, "tool", "pprof", "-traces", f"-sample_index={sample_type}", binary, profile, cwd=source)
        header, *samples = raw.split(TRACE_SEPARATOR)
        driver["require"](bool(samples), "pprof returned no allocation stacks")
        (target / f"{sample_type}-all.txt").write_bytes(raw)
        for group, pattern in STACKS.items():
            selected = [entry for entry in samples if re.search(pattern.encode(), entry)]
            (target / f"{sample_type}-{group}.txt").write_bytes(TRACE_SEPARATOR.join([header, *selected]))


def capture_profiles(go, driver, runtime, isolation, arms, binaries, case):
    evidence = OUT / "profiles"
    evidence.mkdir()
    sample = isolation["wrap"](isolated_command, arms["A"], arms["H"], evidence / "network.jsonl")
    records = []
    for rank, arm in enumerate(ORDER, start=1):
        binary, source = binaries[arm], arms[arm]
        target = evidence / f"{rank}-{ROLES[arm]}"
        target.mkdir()
        profile = target / "memory.pb.gz"
        args = [binary, "-test.run=^$", "-test.bench=" + driver["selector"]([LEAF]),
                "-test.benchmem", f"-test.benchtime={ITERATIONS}x", "-test.count=1",
                "-test.cpu=2", "-test.timeout=3m", "-test.memprofilerate=1", f"-test.memprofile={profile}"]
        raw = sample(args, source / case["package"])
        runtime["inventory"](raw, [LEAF], case["cpu"], case["package"], one_iteration=False)
        row, = [line.split() for line in raw.splitlines() if line.startswith(LEAF.encode())]
        driver["require"](int(row[1]) == ITERATIONS and profile.stat().st_size > 0, "incomplete allocation profile")
        (target / "benchmark.raw").write_bytes(raw)
        write_stacks(go, driver, source, binary, profile, target)
        binary_sha = runtime["digest"](binary)
        built = json.loads((OUT / ROLES[arm] / "elf.json").read_bytes())
        driver["require"](binary_sha == built["fileSHA256"], "profiled binary changed")
        records.append({"rank": rank, "arm": arm, "role": ROLES[arm], "iterations": ITERATIONS,
                        "binarySHA256": binary_sha, "stdoutSHA256": sha256(raw).hexdigest(),
                        "profileSHA256": sha256(profile.read_bytes()).hexdigest()})
    rows = [json.loads(line) for line in (evidence / "network.jsonl").read_bytes().splitlines()]
    driver["require"](len(rows) == len(ORDER) and [row["arm"] for row in rows] == list(ORDER),
                      "wrong isolated profile order")
    for row, record in zip(rows, records):
        driver["require"](row["stdoutSHA256"] == record["stdoutSHA256"], "namespace and profile output disagree")
        record["timeWaitUpperBound"] = isolation["check_telemetry"](row)
    return records


def collect():
    original = runpy.run_path(str(HERE / "run.py"))
    driver = original["controller"]()
    require, revision = driver["require"], driver["revision"]
    event = {"head": revision("rev-parse", "HEAD"),
             "run": int(os.environ["GITHUB_RUN_ID"]), "attempt": int(os.environ["GITHUB_RUN_ATTEMPT"])}
    names = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT")
    require(tuple(os.environ[name] for name in names) == (event["head"], "light-speak/luxo", "push", REF, "github-hosted")
            and revision("show", "-s", "--format=%P", event["head"]) == PARENT, "wrong profile provenance")
    expected = {"A\t.github/workflows/diagnose-stream-generated-close-allocations.yml",
                "A\tscripts/diagnose-stream-generated-close/profile_allocations.py"}
    require(set(revision("diff", "--no-renames", "--name-status", PARENT, "HEAD").splitlines()) == expected,
            "unexpected allocation-profiler paths")
    cpu, = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
            if line.startswith("model name")}
    require(os.uname().sysname == "Linux"
            and os.uname().machine == "x86_64" and len(os.sched_getaffinity(0)) >= 2,
            "profiling requires hosted Linux amd64 with two processors")
    start = {**event, "groups": ["close"], "cpu": cpu, "boot": driver["boot"]()}
    OUT.mkdir(parents=True)
    driver["save"](OUT / "route.json", start)
    isolation = runpy.run_path(str(HERE / original["NETWORK"]))
    isolation["preflight"](OUT)
    go = shutil.which("go")
    require(go and not os.environ.get("GOMAXPROCS")
            and json.loads(driver["call"](go, "env", "-json", *driver["TOOLCHAIN"])) == driver["TOOLCHAIN"],
            "wrong profile Go compiler environment")
    runtime, capture = driver["harness"]()
    manifest = json.loads((HERE / "manifest.json").read_bytes())
    case = {**manifest["cases"]["close"], "cpu": cpu}
    with TemporaryDirectory(dir=OUT.parent, prefix="stream-close-profile-") as scratch:
        work = Path(scratch)
        os.environ.update(TMPDIR=scratch, GOTMPDIR=scratch)
        arms = {arm: work / role for arm, role in ROLES.items()}
        trees = {"A": driver["baseline_tree"](work / "baseline.index"),
                 "H": driver["product_tree"]("close", work / "candidate.index")}
        generator = original["fixture"](manifest, original["GENERATOR"])
        for arm, role in ROLES.items():
            driver["materialize"](trees[arm], arms[arm])
            proxy = {**manifest["generatedProxy"], **manifest["roleBindings"][role]["generatedProxy"]}
            original["generate_proxy"](go, arms[arm], OUT, role, generator, proxy)
        require((arms["A"] / "go.work").read_bytes() == (arms["H"] / "go.work").read_bytes(),
                "profile source dependency workspaces differ")
        tools = work / "tools"
        tools.mkdir()
        driver["call"](go, "build", "-p", "1", "-o", tools / "benchrun", "./scripts/benchrun", cwd=arms["A"])
        profile = driver["call"](tools / "benchrun", "performance-profile", cwd=arms["A"])
        require(sha256(profile).hexdigest() == driver["PROFILE_SHA"], "compiler profile changed")
        (OUT / "compile-profile.txt").write_bytes(profile)
        wrapper = work / "capture/go"
        wrapper.parent.mkdir()
        shutil.copyfile(capture, wrapper)
        wrapper.chmod(0o700)
        runtime["sample"] = isolation["wrap"](runtime["sample"], arms["A"], arms["H"], OUT / "discovery-network.jsonl")
        binaries = {arm: driver["compile_arm"](go, runtime, tools, wrapper, case, work, OUT, source, arm)
                    for arm, source in arms.items()}
        overlay = driver["check_build"](lambda name: (OUT / name).read_bytes(), case, runtime)
        records = capture_profiles(go, driver, runtime, isolation, arms, binaries, case)
        require(driver["boot"]() == start["boot"], "profile runner changed")
    driver["save"](OUT / "allocation-profile.json", {
        "source": driver["baseline_binding"](), "route": start, "profiles": records,
        "compilerSHA256": runtime["digest"](Path(go)), "overlaySHA256": overlay,
        "stackFilters": STACKS, "memProfileRate": 1, "formalGate": False,
        "interpretation": "Whole-process stacks including setup and asynchronous work. Stack filters can overlap; no value is a timed-window B/op.",
    })


if __name__ == "__main__":
    collect()
