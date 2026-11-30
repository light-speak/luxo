"""Attribute C3 allocations on the published generated TCP teardown fixture."""

from collections import defaultdict
from hashlib import sha256
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "stream-generated-close-allocations-c3"
OUT = ROOT / (".tmp/" + NAME)
PARENT = "3e1454c04628e1fb4974de33f0138d68410d8848"
REF = f"refs/heads/diagnostics/{NAME}"
WORKFLOW = f".github/workflows/diagnose-{NAME}.yml"
CPU = "AMD EPYC 7763 64-Core Processor"
SLOTS = tuple(range(1, 7))
STRICT = {
    "run": 46498903267, "attempt": 1, "head": PARENT,
    "artifact": 15419621291, "artifactSHA256": "6d2faece182753958f8c0ebd83f35acd67b47fb14695b8cde4e23e723a38989e",
    "summary": 15418521531, "summarySHA256": "6a39e9033588bf53b672a0fa4e5d744791dbcf92aa921f9d8089887411548a98",
    "controlsPass": True, "owned24MedianBPerOpDeltas": [58, 84], "formalAcceptance": False,
}
LEAF = "BenchmarkGeneratedGatewayTCPDisconnect/Owned=24-2"
ORDER = ("A", "H", "H", "A")
ROLES = {"A": "base", "H": "candidate"}
PRODUCTS = {"A": "A", "H": "C3"}
ITERATIONS = 48
STACKS = {
    "setup": "generatedGatewayClose.*open|subscribePreparedMode|SubscribeForwardedStream|SubscribeContext|prepareStreamHandler|dialReserved",
    "disconnect": "generatedGatewayCloseSession.disconnect|connectionSubscriptions.*close|releaseStreamSource|invokeStreamSourceRelease|Subscription.*Close|waitForClose",
    "concurrent-completion": "writeSubscription|StreamHub.*finish|Subscription.*readLoop|Subscription.*finish|poolConn.*Close",
}
TRACE_SEPARATOR = b"\n-----------+-------------------------------------------------------\n"
SAMPLE_ROW = re.compile(r"\s*(\d+)\s+(\d+)\s+\d+\s+\d+:\s*([\d ]+)\s*")
LOCATION = re.compile(r"^\s*(\d+):\s+0x[0-9a-f]+")


def require(ok, detail):
    if not ok:
        raise RuntimeError(detail)


def event():
    def git(*args):
        return subprocess.check_output(("git", "--no-replace-objects", *args), cwd=ROOT).decode().strip()

    event = {"head": git("rev-parse", "HEAD"), "run": int(os.environ["GITHUB_RUN_ID"]),
             "attempt": int(os.environ["GITHUB_RUN_ATTEMPT"])}
    keys = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT")
    require(tuple(os.environ[key] for key in keys) == (event["head"], "light-speak/luxo", "push", REF, "github-hosted")
            and git("show", "-s", "--format=%P", event["head"]) == PARENT, "wrong profile provenance")
    expected = {"A\t" + name for name in (WORKFLOW, Path(__file__).relative_to(ROOT).as_posix())}
    require(set(git("diff", "--no-renames", "--name-status", PARENT, "HEAD").splitlines()) == expected,
            "unexpected allocation-profiler paths")
    git("diff", "--exit-code", "HEAD", "--")
    return event


def probe():
    route = event()
    cpu, = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
            if line.startswith("model name")}
    mask = sorted(os.sched_getaffinity(0))
    require(os.uname().sysname == "Linux" and os.uname().machine == "x86_64" and len(mask) >= 2,
            "profiling requires hosted Linux amd64 with two processors")
    OUT.mkdir(parents=True)
    route.update(cpu=cpu, affinity=mask, slot=int(os.environ["SLOT"]),
                 boot=Path("/proc/sys/kernel/random/boot_id").read_text().strip(), groups=["close"] if cpu == CPU else [])
    require(route["slot"] in SLOTS, "wrong profile slot")
    (OUT / "route.json").write_text(json.dumps(route, indent=2) + "\n")
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as stream:
        stream.write("matched=" + ("true" if route["groups"] else "false") + "\n")


def close_owner(stack):
    if "(*Subscription).closeConnection" in stack:
        if "(*Subscription).finish " in stack or "(*Subscription).readLoop " in stack:
            owner = "rpcReadLoopFinish"
        elif "(*Router).writeSubscription " in stack:
            owner = "websocketWriter"
        elif "(*connectionSubscriptions).close " in stack:
            owner = "websocketConnection"
        elif "(*Subscription).Close " in stack:
            owner = "otherCloseCaller"
        else:
            owner = "standaloneClose"
        if "runtime_SemacquireMutex" in stack:
            return "closeOnceWait/" + owner
        if "internal/poll.(*FD).Close" in stack and "internal/poll.runtime_Semacquire " in stack:
            return "descriptorCloseWait/" + owner
        return "otherRPCConnectionClose/" + owner
    if "nhooyr.io/websocket." in stack and "sync.(*Pool)" in stack:
        return "websocketPool/clientDisconnect" if "generatedGatewayCloseSession.disconnect" in stack else "websocketPool/other"
    if "streamPreparationTask" in stack or "subscribePreparedMode" in stack or "SubscribeContext " in stack:
        return "subscriptionSetup"
    if "runtime.newproc" in stack or "runtime.malg" in stack:
        return "runtimeGoroutine"
    if "(*Subscription).readLoop " in stack:
        return "otherRPCReadLoop"
    if "releaseStreamSource " in stack or "streamSourceCleanup" in stack:
        return "otherIsolatedRelease"
    return "other"


def attribute(raw):
    samples, sections = raw.decode().split("\nLocations\n", 1)
    locations, _ = sections.split("\nMappings\n", 1)
    require("Period: 1" in samples.splitlines() and "alloc_objects/count alloc_space/bytes" in samples,
            "wrong raw profiler sample types or rate")
    frames = {}
    location = None
    for row in locations.splitlines():
        match = LOCATION.match(row)
        if match:
            location = int(match[1])
            require(location not in frames, "duplicate allocation location")
            frames[location] = []
        require(location is not None, "missing allocation location")
        frames[location].append(row)
    buckets = defaultdict(lambda: [0, 0])
    counts = [0, 0]
    for row in samples.split("Samples:\n", 1)[1].splitlines()[1:]:
        if not row.strip() or re.fullmatch(r"\s+[\w.]+:\[.*\]", row):
            continue
        sample = SAMPLE_ROW.fullmatch(row)
        require(sample is not None, "unrecognized raw allocation sample")
        objects, size = map(int, sample.groups()[:2])
        if not objects and not size:
            continue
        require(objects > 0 and size > 0, "invalid positive allocation row")
        stack = "\n".join(line for i in sample[3].split() for line in frames[int(i)])
        counts[0] += objects
        counts[1] += size
        owner = buckets[close_owner(stack)]
        owner[0] += objects
        owner[1] += size
    require(counts[0] > 0, "empty allocation stack inventory")
    return {"units": ["objects", "bytes"], "wholeProcess": counts, "exclusiveGroups": dict(sorted(buckets.items()))}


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
        heap = target / "heap-raw.txt"
        args = [binary, "-test.run=^$", "-test.bench=" + driver["selector"]([LEAF]),
                "-test.benchmem", f"-test.benchtime={ITERATIONS}x", "-test.count=1",
                "-test.cpu=2", "-test.timeout=3m", "-test.memprofilerate=1", f"-test.memprofile={profile}"]
        raw = sample(args, source / case["package"])
        runtime["inventory"](raw, [LEAF], case["cpu"], case["package"], one_iteration=False)
        row, = [line.split() for line in raw.splitlines() if line.startswith(LEAF.encode())]
        driver["require"](int(row[1]) == ITERATIONS and profile.stat().st_size > 0, "incomplete allocation profile")
        (target / "benchmark.raw").write_bytes(raw)
        write_stacks(go, driver, source, binary, profile, target)
        heap.write_bytes(driver["call"](go, "tool", "pprof", "-raw", "-symbolize=none", profile, cwd=source))
        owners = attribute(heap.read_bytes())
        binary_sha = runtime["digest"](binary)
        built = json.loads((OUT / ROLES[arm] / "elf.json").read_bytes())
        driver["require"](binary_sha == built["fileSHA256"], "profiled binary changed")
        records.append({"rank": rank, "arm": arm, "role": ROLES[arm], "product": PRODUCTS[arm],
                        "iterations": ITERATIONS, "binarySHA256": binary_sha, "stdoutSHA256": sha256(raw).hexdigest(),
                        "profileSHA256": sha256(profile.read_bytes()).hexdigest(),
                        "rawHeapSHA256": sha256(heap.read_bytes()).hexdigest(), "ownership": owners})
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
    require = driver["require"]
    active = event()
    start = json.loads((OUT / "route.json").read_bytes())
    require(all(start[key] == value for key, value in active.items()) and start["groups"] == ["close"]
            and start["cpu"] == CPU and start["boot"] == driver["boot"]()
            and start["affinity"] == sorted(os.sched_getaffinity(0)), "profile route changed")
    isolation = runpy.run_path(str(HERE / original["NETWORK"]))
    isolation["preflight"](OUT)
    go = shutil.which("go")
    require(go and not os.environ.get("GOMAXPROCS")
            and json.loads(driver["call"](go, "env", "-json", *driver["TOOLCHAIN"])) == driver["TOOLCHAIN"],
            "wrong profile Go compiler environment")
    runtime, capture = driver["harness"]()
    manifest = json.loads((HERE / "manifest.json").read_bytes())
    case = manifest["cases"]["close"]
    require(case["cpu"] == CPU and manifest["comparison"]["semanticArms"] == PRODUCTS, "wrong C3 fixture binding")
    with TemporaryDirectory(dir=OUT.parent, prefix="stream-close-profile-") as scratch:
        work = Path(scratch)
        os.environ.update(TMPDIR=scratch, GOTMPDIR=scratch)
        arms = {arm: work / role for arm, role in ROLES.items()}
        trees = {"A": driver["baseline_tree"](work / "baseline.index"),
                 "H": driver["product_tree"]("close", work / "candidate.index")}
        generator = original["fixture"](manifest, original["GENERATOR"])
        for arm, role in ROLES.items():
            driver["materialize"](trees[arm], arms[arm])
            binding = manifest["roleBindings"][role]
            fixture = (arms[arm] / case["package"] / original["GATEWAY"]).read_bytes()
            require(sha256(fixture).hexdigest() == binding["gatewayFixtureSHA256"], "wrong arm diagnostic fixture")
            (OUT / f"gateway-{role}.go.txt").write_bytes(fixture)
            proxy = {**manifest["generatedProxy"], **binding["generatedProxy"]}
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
        "compilerSHA256": runtime["digest"](Path(go)), "go": driver["TOOLCHAIN"], "overlaySHA256": overlay,
        "stackFilters": STACKS, "memProfileRate": 1, "formalGate": False, "priorStrict": STRICT,
        "interpretation": "Whole-process allocations. Ownership groups are exclusive. A standalone close stack "
                          "does not prove its originating context callback. These counts are not timed-window B/op.",
    })


def verify_profiles(archive, route, binding, manifest, network):
    report = json.loads(archive.read("allocation-profile.json"))
    records = report["profiles"]
    require(report["source"] == binding and report["route"] == route and not report["formalGate"]
            and report["memProfileRate"] == 1 and report["priorStrict"] == STRICT
            and [item["arm"] for item in records] == list(ORDER), "wrong source or profile order")
    require(sha256(archive.read("compile-profile.txt")).hexdigest() == manifest["base"]["compileProfileSHA256"],
            "wrong compiler profile")
    preflight = json.loads(archive.read("namespace-preflight.json"))
    require(preflight["route"] == route and preflight["passed"] and not preflight["rejections"]
            and preflight["command"] == manifest["namespacePreflight"]["command"] and preflight["returnCode"] == 0,
            "wrong namespace preflight")
    identity = preflight["telemetry"]["identity"]
    require(identity["affinity"] == route["affinity"], "wrong retained CPU affinity")
    network["check_telemetry"](preflight["telemetry"])
    telem = [json.loads(row) for row in archive.read("profiles/network.jsonl").splitlines()]
    require(len(telem) == len(ORDER), "unexpected profile namespace process count")
    discovery = [json.loads(row) for row in archive.read("discovery-network.jsonl").splitlines()]
    require([row["arm"] for row in discovery] == list(ROLES), "wrong discovery arm order")
    raw_identity = telem[0]["identity"]
    require(network["public_identity"](raw_identity) == identity, "profile identity differed from preflight")
    for row in discovery:
        require(row["identity"] == raw_identity and row["settings"] == preflight["telemetry"]["settings"]
                and row["parentNamespace"] == preflight["telemetry"]["parentNamespace"]
                and row["returnCode"] == 0 and row["benchtime"] == "-test.benchtime=1x"
                and row["stdoutSHA256"] == sha256(archive.read(f"{ROLES[row['arm']]}/discovery.raw")).hexdigest(),
                "wrong discovery isolation evidence")
        network["check_telemetry"](row)
    for role in ROLES.values():
        source = manifest["roleBindings"][role]
        require(sha256(archive.read(f"gateway-{role}.go.txt")).hexdigest() == source["gatewayFixtureSHA256"]
                and sha256(archive.read(f"generated-{role}.go.txt")).hexdigest() == source["generatedProxy"]["sha256"]
                and f"--- PASS: {manifest['generatedProxy']['generatorTest']} ".encode() in archive.read(f"generate-{role}.log"),
                "wrong generated proxy or gateway fixture")
    for rank, (row, record) in enumerate(zip(telem, records, strict=True), start=1):
        arm, role = record["arm"], record["role"]
        require(record["rank"] == rank and role == ROLES[arm] and record["product"] == PRODUCTS[arm]
                and row["arm"] == arm and record["iterations"] == ITERATIONS
                and row["benchtime"] == f"-test.benchtime={ITERATIONS}x" and row["returnCode"] == 0
                and row["identity"] == raw_identity and row["settings"] == preflight["telemetry"]["settings"]
                and row["parentNamespace"] == preflight["telemetry"]["parentNamespace"], "wrong profile namespace identity")
        prefix = f"profiles/{rank}-{role}"
        heap = archive.read(f"{prefix}/heap-raw.txt")
        for filename, key in (("benchmark.raw", "stdoutSHA256"), ("memory.pb.gz", "profileSHA256"), ("heap-raw.txt", "rawHeapSHA256")):
            require(sha256(archive.read(f"{prefix}/{filename}")).hexdigest() == record[key], "wrong raw profile file " + filename)
        require(row["stdoutSHA256"] == record["stdoutSHA256"] and
                json.loads(archive.read(f"{role}/elf.json"))["fileSHA256"] == record["binarySHA256"] and
                attribute(heap) == record["ownership"], "profile ownership or executable binding mismatch")
        require(network["check_telemetry"](row) == record["timeWaitUpperBound"], "wrong profile TCP evidence")
    return {key: report[key] for key in ("profiles", "go", "overlaySHA256", "compilerSHA256")}


def summarize():
    start = event()
    original = runpy.run_path(str(HERE / "run.py"))
    driver = original["controller"]()
    manifest = json.loads((HERE / "manifest.json").read_bytes())
    network = runpy.run_path(str(HERE / original["NETWORK"]))
    repo = os.environ["GITHUB_REPOSITORY"]
    call = driver["call"]
    assets = json.loads(call("gh", "api", f"repos/{repo}/actions/runs/{start['run']}/artifacts?per_page=100"))["artifacts"]
    matched, routes, errors = [], [], []
    for slot in SLOTS:
        name = f"{NAME}-{start['run']}-{start['attempt']}-{slot}"
        try:
            meta, = [item for item in assets if item["name"] == name]
            data = call("gh", "api", f"repos/{repo}/actions/artifacts/{meta['id']}/zip")
            with driver["artifact"](meta, data, start) as archive:
                route = json.loads(archive.read("route.json"))
                required = ["close"] if route["cpu"] == CPU else []
                require(all(route[key] == value for key, value in start.items()) and route["slot"] == slot
                        and route["groups"] == required and len(route["affinity"]) >= 2, "wrong artifact route")
                routes.append({"route": route, "artifact": meta["id"], "digest": meta["digest"]})
                if required:
                    result = verify_profiles(archive, route, driver["baseline_binding"](), manifest, network)
                    require(result["go"] == driver["TOOLCHAIN"], "wrong previously observed Go compiler")
                    matched.append({"slot": slot, **result})
                else:
                    require(archive.namelist() == ["route.json"], "unmatched host produced a profile")
        except (OSError, ValueError, RuntimeError, KeyError, subprocess.CalledProcessError) as reason:
            errors.append({"slot": slot, "reason": str(reason)})
    driver["save"](ROOT / f".tmp/{NAME}-summary.json", {"event": start, "routes": routes, "profiles": matched,
                   "errors": errors, "priorStrict": STRICT, "timingOrAllocationGateChanged": False})
    require(not errors and matched, "no complete matched native profile or an artifact failed verification")


if __name__ == "__main__":
    mode = tuple(sys.argv[1:])
    {(): collect, ("--probe",): probe, ("--summarize",): summarize}[mode]()
