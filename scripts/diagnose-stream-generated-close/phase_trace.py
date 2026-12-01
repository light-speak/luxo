"""Trace allocation types in the existing generated TCP teardown fixture."""

from gzip import decompress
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
NAME = "stream-generated-close-phase-trace"
REF = f"refs/heads/diagnostics/{NAME}"
WORKFLOW = f".github/workflows/diagnose-{NAME}.yml"
OUT = ROOT / ".tmp" / NAME
PARENT = "755a0d2a3508dcaf3ef5df968323c47d4570dccf"
BASE = "5c7efde7ef118176d295be7400308acfda301b2f"
CPU = "AMD EPYC 7763 64-Core Processor"
SLOTS = range(1, 7)
SPEC = json.loads((HERE / "phase_trace_binding.json").read_bytes())
ORIGINAL = runpy.run_path(str(HERE / "run.py"))
NET = runpy.run_path(str(HERE / ORIGINAL["NETWORK"]))
TRACE = runpy.run_path(str(HERE / "allocation_trace.py"))
STOCK = json.loads((HERE / "manifest.json").read_bytes())
CASE = STOCK["cases"]["close"]
ROLES = {"A": "base", "H": "candidate"}
FIXTURE = "phase_trace_test.go.txt"
OVERLAY = "gateway_disconnect_phase_trace_test.go"
PAYLOAD = "phase_trace_product.patch.gz"
BENCHMARK = "BenchmarkGeneratedGatewayTCPDisconnectAllocationPhases"
PHASES = ("observer-before", "setup", "close", "verify", "observer-after")
ORDER = (
    (1, "AA", "left", "A"), (1, "CC", "left", "H"),
    (1, "AC", "left", "A"), (1, "AC", "right", "H"),
    (1, "CC", "right", "H"), (1, "AA", "right", "A"),
    (2, "CC", "right", "H"), (2, "AA", "right", "A"),
    (2, "AC", "right", "H"), (2, "AC", "left", "A"),
    (2, "AA", "left", "A"), (2, "CC", "left", "H"),
)
ROW = re.compile(rb"(?m)^LUXO_ALLOC_PHASE (phase/[a-z-]+) ([0-9]+) ([0-9]+)$")


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def digest(raw):
    return sha256(raw).hexdigest()


def git(*args):
    return subprocess.check_output(["git", "--no-replace-objects", *args], cwd=ROOT)


def save(path, data):
    with path.open("x") as out:
        json.dump(data, out, indent=2, sort_keys=True)
        out.write("\n")


def event():
    head = git("rev-parse", "HEAD").decode().strip()
    fields = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT")
    require(tuple(os.environ[key] for key in fields) == (head, "light-speak/luxo", "push", REF, "github-hosted")
            and git("show", "-s", "--format=%P", head).decode().strip() == PARENT,
            "wrong trace carrier, branch or event")
    paths = {WORKFLOW, *(str((HERE / name).relative_to(ROOT)) for name in
        ("phase_trace.py", "allocation_trace.py", "phase_trace_binding.json", FIXTURE, PAYLOAD))}
    require(set(git("diff", "--no-renames", "--name-status", PARENT, head).decode().splitlines()) ==
            {f"A\t{path}" for path in paths}, "wrong trace diagnostic path inventory")
    require(not git("diff", "--name-only", "HEAD", "--"), "trace carrier source differs from Git")
    for name, expected in SPEC["inputSHA256"].items():
        require(digest((HERE / name).read_bytes()) == expected, "wrong trace or original fixture input: " + name)
    return {"head": head, "run": int(os.environ["GITHUB_RUN_ID"]), "attempt": int(os.environ["GITHUB_RUN_ATTEMPT"])}


def probe():
    base = event()
    model, = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    affinity = sorted(os.sched_getaffinity(0))
    slot = int(os.environ["SLOT"])
    require(len(affinity) >= 2 and slot in SLOTS and os.uname().machine == "x86_64", "wrong native runner")
    route = {**base, "slot": slot, "cpu": model, "affinity": affinity,
             "boot": Path("/proc/sys/kernel/random/boot_id").read_text().strip(),
             "groups": ["close"] if model == CPU else []}
    OUT.mkdir(parents=True)
    save(OUT / "route.json", route)
    with Path(os.environ["GITHUB_OUTPUT"]).open("a") as out:
        out.write("matched=" + str(bool(route["groups"])).lower() + "\n")


def source_trees(index):
    require(git("rev-parse", BASE + "^{tree}").decode().strip() == SPEC["base"]["tree"], "wrong baseline tree")
    out = {"A": SPEC["base"]["tree"], "H": ORIGINAL["apply_product_patch"](
        BASE, SPEC["candidate"], PAYLOAD, index, ROOT, None)}
    for tree in out.values():
        for path, value in SPEC["moduleBlobs"].items():
            require(git("rev-parse", f"{tree}:{path}").decode().strip() == value, "changed module blob: " + path)
    return out


def trace_inputs(go):
    require(subprocess.check_output([go, "env", "GOVERSION"]).strip() == b"go1.27.4", "wrong Go trace decoder version")
    goroot = Path(subprocess.check_output([go, "env", "GOROOT"]).decode().strip())
    source = (goroot / "src/internal/runtime/gc/sizeclasses.go").read_bytes()
    return TRACE["size_classes"](source.decode()), digest(source)


def benchmark_timer(stdout):
    lines = stdout.splitlines()
    rows = [line.split() for line in lines if line.startswith(BENCHMARK.encode() + b"-2")]
    require(len(rows) == 1 and len(rows[0]) == 8 and rows[0][1] == b"1"
            and rows[0][3::2] == [b"ns/op", b"B/op", b"allocs/op"] and lines.count(b"PASS") == 1
            and [row.rstrip() for row in lines if row.startswith(b"cpu: ")] == [b"cpu: " + CPU.encode()],
            "phase benchmark did not complete exactly one matching iteration")
    return [int(rows[0][6]), int(rows[0][4])]


def parse_sample(go, tracepath, stdout, classes):
    timer = benchmark_timer(stdout)
    observation = ROW.findall(stdout)
    expected = ["phase/" + phase for phase in PHASES]
    require([name.decode() for name, _, _ in observation] == expected, "wrong independent MemStats windows")
    wire, parsed = (subprocess.check_output([go, "tool", "trace", f"-d={form}", tracepath]).decode()
                    for form in ("wire", "parsed"))
    phases = TRACE["summarize"](wire, parsed, classes)
    require(list(phases) == expected and len({value["goroutine"] for value in phases.values()}) == 1,
            "wrong traced phase order or caller goroutine")
    for name, count, bytes_ in observation:
        phase = phases[name.decode()]
        phase["memstats"] = [int(count), int(bytes_)]
        phase["memstatsMinusTrace"] = [obs - actual for obs, actual in zip(phase["memstats"], phase["trace_total"])]
    close = phases["phase/close"]
    close["benchmarkTimer"] = timer
    close["benchmarkTimerMinusTrace"] = [obs - actual for obs, actual in zip(timer, close["trace_total"])]
    # Use the same JSON view in both the sampler and the replay verifier.
    return json.loads(json.dumps(phases))


def module_selection(go, driver, src):
    expected = {**driver["MODULES"], "github.com/ebitengine/purego": "v0.10.1"}
    env = dict(os.environ, GOWORK=str(src / "go.work"), GOFLAGS="-mod=readonly")
    actual = dict(line.split() for line in driver["call"](go, "list", "-m", "-f", "{{.Path}} {{.Version}}",
                  *expected, cwd=src, env=env).decode().splitlines())
    require(actual == expected, "unexpected selected Go module graph")
    return actual


def materialize(arm, source, tree, go):
    borrowed = ROOT / ".tmp/pr83-paired-driver/scripts/diagnose-pr158-opt-ins/run.py"
    paired = runpy.run_path(str(borrowed))
    materializer = paired["materialize"]
    for function in ("call", "git", "revision"):
        materializer.__globals__[function].__kwdefaults__["cwd"] = ROOT
    materializer(tree, source)
    role = ROLES[arm]
    products = STOCK["comparisons"]["AC6"]["roles"][role]
    gateway = ORIGINAL["gateway_fixture"](ORIGINAL["fixture"](STOCK, ORIGINAL["GATEWAY"]), products)
    package = source / CASE["package"]
    (package / ORIGINAL["GATEWAY"]).write_bytes(gateway)
    (OUT / f"gateway-{role}.go.txt").write_bytes(gateway)
    (package / OVERLAY).write_bytes((HERE / FIXTURE).read_bytes())
    ORIGINAL["generate_proxy"](go, source, OUT, role, ORIGINAL["fixture"](STOCK, ORIGINAL["GENERATOR"]),
                               {**STOCK["generatedProxy"], **products["generatedProxy"]})


def isolated_command(args, cwd):
    # The original network wrapper binds the only call used by this function.
    return call(*args, cwd=cwd)


def capture_samples(go, classes, arms, binaries):
    sample = NET["wrap"](isolated_command, arms["A"], arms["H"], OUT / "phase-network.jsonl")
    runs = []
    os.environ["GODEBUG"] = "traceallocfree=1"
    try:
        for rank, (block, pair, side, arm) in enumerate(ORDER, start=1):
            tracepath = OUT / f"{rank:02}.trace"
            args = [binaries[arm], "-test.run=^$", "-test.bench=^" + BENCHMARK + "$", "-test.benchmem",
                    "-test.benchtime=1x", "-test.count=1", "-test.cpu=2", "-test.timeout=15s", "-test.v",
                    f"-luxo-disconnect-trace={tracepath}"]
            raw = sample(args, arms[arm] / CASE["package"])
            require(tracepath.is_file() and tracepath.stat().st_size > 0, "missing raw allocation trace")
            (OUT / f"{rank:02}.stdout").write_bytes(raw)
            runs.append({"rank": rank, "block": block, "pair": pair, "side": side, "arm": arm,
                         "binarySHA256": digest(binaries[arm].read_bytes()),
                         "traceSHA256": digest(tracepath.read_bytes()), "stdoutSHA256": digest(raw),
                         "phases": parse_sample(go, tracepath, raw, classes)})
    finally:
        os.environ.pop("GODEBUG", None)
    return runs


def capture():
    active = event()
    route = json.loads((OUT / "route.json").read_bytes())
    require(all(route[k] == active[k] for k in active) and route["groups"] == ["close"]
            and route["cpu"] == CPU and route["affinity"] == sorted(os.sched_getaffinity(0)),
            "wrong or changed trace runner")
    driver = ORIGINAL["controller"]("AC6")
    require(driver["boot"]() == route["boot"], "trace host boot changed")
    preflight = json.loads((OUT / "namespace-preflight.json").read_bytes())
    require(preflight["route"] == route and preflight["passed"] is True, "missing early namespace preflight")
    go = shutil.which("go")
    require(go and not any(os.environ.get(key) for key in ("GODEBUG", "GOMAXPROCS")) and
            json.loads(driver["call"](go, "env", "-json", *driver["TOOLCHAIN"])) == driver["TOOLCHAIN"],
            "wrong uninstrumented Go environment")
    classes, class_hash = trace_inputs(go)
    runtime, capture_wrapper = driver["harness"]()
    with TemporaryDirectory(dir=OUT.parent, prefix=NAME + "-") as folder:
        work = Path(folder)
        os.environ.update(TMPDIR=folder, GOTMPDIR=folder)
        trees = source_trees(work / "source.index")
        arms = {arm: work / role for arm, role in ROLES.items()}
        selected = {}
        for arm, src in arms.items():
            materialize(arm, src, trees[arm], go)
            selected[arm] = module_selection(go, driver, src)
        require(selected["A"] == selected["H"] and (arms["A"] / "go.work").read_bytes() ==
                (arms["H"] / "go.work").read_bytes(), "trace arms use a different module workspace")
        tools = work / "tools"
        tools.mkdir()
        driver["call"](go, "build", "-p", "1", "-o", tools / "benchrun", "./scripts/benchrun", cwd=arms["A"])
        profile = driver["call"](tools / "benchrun", "performance-profile", cwd=arms["A"])
        require(digest(profile) == driver["PROFILE_SHA"], "unexpected compiler profile")
        (OUT / "compile-profile.txt").write_bytes(profile)
        wrapper = work / "wrapper/go"
        wrapper.parent.mkdir()
        shutil.copyfile(capture_wrapper, wrapper)
        wrapper.chmod(0o700)
        runtime["sample"] = NET["wrap"](runtime["sample"], arms["A"], arms["H"], OUT / "discovery-network.jsonl")
        binaries = {arm: driver["compile_arm"](go, runtime, tools, wrapper, CASE, work, OUT, src, arm)
                    for arm, src in arms.items()}
        overlay = driver["check_build"](lambda path: (OUT / path).read_bytes(), CASE, runtime)
        records = capture_samples(go, classes, arms, binaries)
        require(driver["boot"]() == route["boot"], "trace host boot changed while sampling")
    save(OUT / "allocation-phases.json", {"source": SPEC, "route": route, "scratchRemoved": True,
         "go": driver["TOOLCHAIN"], "compilerSHA256": digest(Path(go).read_bytes()), "classSHA256": class_hash,
         "overlaySHA256": overlay, "modules": selected, "records": records, "formalGate": False})


def verify_namespaces(read, route, records):
    preflight = json.loads(read("namespace-preflight.json"))
    require(preflight["route"] == route and preflight["passed"] is True and not preflight["rejections"]
            and preflight["command"] == ["/bin/true"] and preflight["returnCode"] == 0,
            "wrong network namespace preflight")
    setup = preflight["telemetry"]
    require(setup["identity"]["affinity"] == route["affinity"], "wrong profiled CPU affinity")
    NET["check_telemetry"](setup)
    discovery = [json.loads(row) for row in read("discovery-network.jsonl").splitlines()]
    timed = [json.loads(row) for row in read("phase-network.jsonl").splitlines()]
    require([row["arm"] for row in discovery] == list(ROLES) and
            [row["arm"] for row in timed] == [record["arm"] for record in records], "wrong isolated process order")
    identity = timed[0]["identity"]
    require(NET["public_identity"](identity) == setup["identity"], "trace identity differs from namespace preflight")
    for row, hash_ in zip(discovery + timed,
            [digest(read(f"{role}/discovery.raw")) for role in ROLES.values()] +
            [record["stdoutSHA256"] for record in records], strict=True):
        require(row["identity"] == identity and row["settings"] == setup["settings"]
                and row["parentNamespace"] == setup["parentNamespace"] and row["returnCode"] == 0
                and row["benchtime"] == "-test.benchtime=1x" and row["stdoutSHA256"] == hash_,
                "wrong isolated sample identity or output")
        NET["check_telemetry"](row)


def paired_deltas(records):
    indexed = {(row["block"], row["pair"], row["side"]): row for row in records}
    result = {}
    for block in (1, 2):
        for pair in ("AA", "AC", "CC"):
            left, right = (indexed[block, pair, side]["phases"] for side in ("left", "right"))
            result[f"{block}-{pair}"] = {}
            for name, a in left.items():
                b = right[name]
                types = {}
                for key in sorted(a["types"].keys() | b["types"].keys()):
                    start = a["types"].get(key, [0, 0])
                    end = b["types"].get(key, [0, 0])
                    delta = [end[i] - start[i] for i in (0, 1)]
                    if any(delta):
                        types[key] = delta
                summary = {
                    "traceBefore": a["trace_total"], "traceAfter": b["trace_total"],
                    "memstatsMinusTraceBefore": a["memstatsMinusTrace"],
                    "memstatsMinusTraceAfter": b["memstatsMinusTrace"],
                    "typeObjectAndByteDeltas": types,
                }
                if name == "phase/close":
                    summary.update(benchmarkBefore=a["benchmarkTimer"], benchmarkAfter=b["benchmarkTimer"],
                                   benchmarkMinusTraceBefore=a["benchmarkTimerMinusTrace"],
                                   benchmarkMinusTraceAfter=b["benchmarkTimerMinusTrace"])
                result[f"{block}-{pair}"][name] = summary
    return result


def verify_profile(archive, route, driver, runtime, go, work, classes, class_hash):
    read = archive.read
    profile = json.loads(read("allocation-phases.json"))
    require(profile["source"] == SPEC and profile["route"] == route and profile["formalGate"] is False
            and profile["scratchRemoved"] is True and profile["go"] == driver["TOOLCHAIN"]
            and profile["classSHA256"] == class_hash
            and profile["compilerSHA256"] == digest(Path(go).read_bytes()), "wrong trace source or compiler")
    expected_modules = {**driver["MODULES"], "github.com/ebitengine/purego": "v0.10.1"}
    require(profile["modules"] == {"A": expected_modules, "H": expected_modules}, "wrong paired module receipt")
    require(digest(read("compile-profile.txt")) == driver["PROFILE_SHA"] and
            profile["overlaySHA256"] == driver["check_build"](read, CASE, runtime), "wrong trace build profile")
    for role in ROLES.values():
        binding = STOCK["comparisons"]["AC6"]["roles"][role]
        require(digest(read(f"gateway-{role}.go.txt")) == binding["gatewayFixtureSHA256"]
                and digest(read(f"generated-{role}.go.txt")) == binding["generatedProxy"]["sha256"]
                and f"--- PASS: {STOCK['generatedProxy']['generatorTest']} ".encode() in read(f"generate-{role}.log"),
                "wrong trace gateway or generated proxy")
        require(BENCHMARK.encode() in read(f"{role}/symbols.txt") and OVERLAY.encode() not in
                read(f"{role}/pkg-lux-api-api-non-identity.overlay.json"), "missing linked phase test")
    records = profile["records"]
    require(len(records) == len(ORDER), "wrong number of phase trace records")
    path = work / "allocation.trace"
    for rank, ((block, pair, side, arm), record) in enumerate(zip(ORDER, records, strict=True), start=1):
        require((record["rank"], record["block"], record["pair"], record["side"], record["arm"]) ==
                (rank, block, pair, side, arm), "wrong trace sample schedule")
        raw, stdout = read(f"{rank:02}.trace"), read(f"{rank:02}.stdout")
        require(digest(raw) == record["traceSHA256"] and digest(stdout) == record["stdoutSHA256"]
                and json.loads(read(f"{ROLES[arm]}/elf.json"))["fileSHA256"] == record["binarySHA256"],
                "wrong trace sample digest")
        path.write_bytes(raw)
        require(parse_sample(go, path, stdout, classes) == record["phases"], "trace decoder replay differs")
    verify_namespaces(read, route, records)
    return {"phasePairs": paired_deltas(records), "compilerSHA256": profile["compilerSHA256"],
            "classSHA256": profile["classSHA256"], "profileSHA256": digest(read("allocation-phases.json"))}


def summarize():
    active = event()
    driver = ORIGINAL["controller"]("AC6")
    runtime, _ = driver["harness"]()
    go = shutil.which("go")
    require(go, "missing Go trace decoder")
    classes, class_hash = trace_inputs(go)
    api = "repos/light-speak/luxo/actions"
    assets = json.loads(driver["call"]("gh", "api", f"{api}/runs/{active['run']}/artifacts?per_page=100"))["artifacts"]
    routes, matched, errors = [], [], []
    with TemporaryDirectory(dir=OUT.parent, prefix=NAME + "-verify-") as folder:
        work = Path(folder)
        source_trees(work / "source.index")
        for slot in SLOTS:
            try:
                name = f"{NAME}-{active['run']}-{active['attempt']}-{slot}"
                meta, = (item for item in assets if item["name"] == name and not item["expired"])
                data = driver["call"]("gh", "api", f"{api}/artifacts/{meta['id']}/zip")
                with driver["artifact"](meta, data, active) as archive:
                    route = json.loads(archive.read("route.json"))
                    require(all(route[key] == value for key, value in active.items()) and route["slot"] == slot
                            and route["groups"] == (["close"] if route["cpu"] == CPU else [])
                            and len(route["affinity"]) >= 2, "wrong trace route")
                    routes.append({"route": route, "artifact": meta["id"], "digest": meta["digest"]})
                    if route["groups"]:
                        matched.append({"slot": slot, **verify_profile(archive, route, driver, runtime, go, work, classes, class_hash)})
                    else:
                        require(archive.namelist() == ["route.json"], "unmatched runner produced trace samples")
            except driver["HANDLED"] as error:
                errors.append({"slot": slot, "error": str(error)})
    require(len({row["route"]["boot"] for row in routes}) == len(routes), "repeated hosted boot ID")
    save(OUT.with_name(NAME + "-summary.json"), {
        "event": active, "source": SPEC, "routes": routes, "matched": matched, "errors": errors, "formalGate": False,
        "interpretation": "Allocation types within annotated windows include concurrent work. Compare the residuals and "
                          "same-arm windows before assigning a cause. Trace samples are not strict benchmark measurements.",
    })
    require(bool(matched) and not errors, "no fully authenticated matching allocation trace witness")


if __name__ == "__main__":
    commands = {(): capture, ("--probe",): probe, ("--preflight",): lambda: NET["preflight"](OUT),
                ("--summarize",): summarize}
    commands[tuple(sys.argv[1:])]()
