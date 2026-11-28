"""Recheck the original #84 shard 08 leaves on the recorded CPU."""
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
from zipfile import ZipFile

INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
OUT = ROOT / ".tmp/pr84-shard08-evidence"
DRIVER = ROOT / ".tmp/pr84-shard08-driver/scripts/diagnose-pr83-bc18-native-layout"
HARNESS = ROOT / ".tmp/pr84-shard08-harness/scripts/diagnose-pr83-amd"
REF = "refs/heads/diagnostics/pr84-shard08"
MANIFEST = INPUT / "manifest.json"
MANIFEST_SHA = "e21aed89d97950eef467955ecddff27069d17f3866cc6e4d4b48e28e22cf7666"
CONFIG = json.loads(MANIFEST.read_bytes())
CPU = CONFIG["cpu"]
PARENT = CONFIG["H"]["commit"]
DIAGNOSTIC_PARENT = "9307586ede6c8625efdf4d3a07d2bae449183f60"
SLOTS = set(range(1, 5))
API, RPC = "pkg/lux/api", "pkg/lux/rpc"
PREFIX = "github.com/light-speak/luxo/"
SHARED = {"run.py": "cd64c21d7861497c3dacaf87e581ee4ef1e8bb796198cf6417d5af5f1377dd00",
          "layout.py": "e4e0f9b7ddf1c8dcfc06e6a7e52bb2daf35c5170534ba6ce8f4749472d502533"}
PROJECT_SHA = "ecc0ff8fea2b3d38dd0ee843a35847ce6c6bd38c888cbe3f613158f2516bf872"
BINARY_CASES = {"stock-api": ("selection", "trace"), "stock-rpc": ("rpc",),
                "selection": ("selection",), "trace": ("trace",), "rpc": ("rpc",)}
TIMED = {"selection": tuple(row["Name"] for row in CONFIG["originalConfirmation"] if row["Package"] == API),
         "trace": tuple(name for name in CONFIG["cases"]["trace"]["inventory"] if name.startswith("BenchmarkDebugTraceIDDecoding/")),
         "rpc": tuple(row["Name"] for row in CONFIG["originalConfirmation"] if row["Package"] == RPC),
         "rpc-traced": tuple(name for name in CONFIG["cases"]["rpc"]["inventory"] if "/true/" in name)}
ROUTES = {(mode, case): ("stock-api" if case in ("selection", "trace") else "stock-rpc") if mode == "stock"
          else case.removesuffix("-traced") for mode in ("stock", "isolated") for case in TIMED}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def output(*args, cwd=ROOT):
    return subprocess.check_output(args, cwd=cwd)


def git(repo, *args):
    return output("git", "--no-replace-objects", "-C", repo, *args).decode().strip()


def sha(data):
    return sha256(data).hexdigest()


def save(path, data):
    with path.open("x") as stream:
        json.dump(data, stream, indent=2, sort_keys=True)
        stream.write("\n")


def select(names):
    return "|".join("/".join(f"^{re.escape(part)}$" for part in name.removesuffix("-2").split("/")) for name in names)


def verify_original(metadata, archive):
    spec = CONFIG["originalArtifact"]
    require(all(metadata[key] == spec[key] for key in ("id", "name", "digest")) and not metadata["expired"] and
            metadata["size_in_bytes"] == spec["size"] == archive.stat().st_size and
            metadata["workflow_run"]["id"] == spec["run"] and metadata["workflow_run"]["head_sha"] == PARENT and
            "sha256:" + sha(archive.read_bytes()) == spec["digest"], "wrong signed original shard")
    with ZipFile(archive) as source:
        def read(name):
            return source.read(name).decode()

        revision = f"base_sha={CONFIG['A']['commit']}\ntested_sha={PARENT}\n"
        env = read("benchmark-environment.txt")
        require(read("benchmark-revisions.txt") == revision and CPU in env and all(
            f'"{key}": "{value}"' in env for key, value in {"GOVERSION": "go1.27.1", "GOOS": "linux",
                                                            "GOARCH": "amd64", "GOAMD64": "v1", "CGO_ENABLED": "1"}.items()),
                "original shard source or compiler differs")
        profile_file = source.read("benchmark-compile-profile.txt")
        require(sha(profile_file) == CONFIG["compileProfileSHA256"], "original profile changed")
        fingerprints = set(profile_file.decode().splitlines())
        expected = CONFIG["originalConfirmation"]
        require(json.loads(read("benchmark-confirmation-expected.json")) == {"Base": expected, "Head": expected},
                "original confirmation inventory differs")
        for case, package in (("selection", API), ("rpc", RPC)):
            spec = CONFIG["originalStock"][package]
            require(spec["overlayFingerprint"] in fingerprints, "original stock overlay fingerprint differs")
            require(f"{package}\t{spec['profile']}\t{select(TIMED[case])}" in read("benchmark-confirmation-batch.tsv").splitlines(),
                    "original confirmation selectors differ")
            require(f"{package}\t{spec['profile']}\t{spec['selector']}" in read("benchmark-batch.tsv").splitlines(),
                    "original stock selector differs")
            signed = json.loads(read("benchmark-expected.json"))
            require(signed["Base"] == signed["Head"] and set(spec["inventory"]) == {
                row["Name"] for row in signed["Base"] if row["Package"] == package and re.fullmatch(
                    spec["selector"], row["Name"].split("/")[0].removesuffix("-2"))}, "original stock inventory differs")
        for direction in ("", "-reversed"):
            require("performance gate passed:" in read(f"benchmark-control{direction}-gate.txt"), "original controls failed")
        require(confirmed(read("benchmark-gate.txt")) == {
            (PREFIX + row["Package"] + "/" + row["Name"].removeprefix("Benchmark"), "sec/op") for row in expected},
                "original confirmed timing rows differ")


def probe():
    head, slot = git(ROOT, "rev-parse", "HEAD"), int(os.environ["SLOT"])
    expected = [str(Path(__file__).resolve().relative_to(ROOT))]
    require(slot in SLOTS and os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and os.environ.get("GITHUB_EVENT_NAME") == "push" and
            os.environ.get("GITHUB_REF") == REF and os.environ.get("GITHUB_SHA") == head and
            git(ROOT, "show", "-s", "--format=%P", head) == DIAGNOSTIC_PARENT and
            git(ROOT, "diff", "--no-renames", "--name-status", DIAGNOSTIC_PARENT, head).splitlines() == ["M\t" + path for path in expected],
            "unexpected witness runner, event, parent or paths")
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    require(len(models) == 1, "unknown or mixed CPU model")
    model = models.pop()
    matched = model == CPU
    if matched:
        require(output("uname", "-sm").strip() == b"Linux x86_64" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
                output("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "unexpected hosted environment")
    row = dict(diagnostic=head, slot=slot, cpu=model, matched=matched, run=os.environ["GITHUB_RUN_ID"], attempt=os.environ["GITHUB_RUN_ATTEMPT"])
    OUT.mkdir(parents=True, exist_ok=True)
    route = OUT / "route.json"
    if route.exists():
        require(json.loads(route.read_bytes()) == row, "runner route differs from the probe")
    else:
        save(route, row)
    return row


def driver_assets():
    require(git(DRIVER, "rev-parse", "HEAD") == "fedb4b09381246500d916356f0eec56b573352b7" and
            git(HARNESS, "rev-parse", "HEAD") == "5376367706e217b18a676dfe932004a0f5419a04", "unpinned driver or harness")
    for name, digest in SHARED.items():
        require(sha((DRIVER / name).read_bytes()) == digest, f"changed shared driver: {name}")
    require(sha((HARNESS / "project.py").read_bytes()) == PROJECT_SHA, "changed shared projector")
    ns = runpy.run_path(str(DRIVER / "run.py"))
    env = ns["arm_sources"].__globals__
    env.update(CONFIG=CONFIG, OUT=OUT, CHECKOUT=ROOT / ".tmp/pr84-shard08-inputs", HARNESS=HARNESS)
    return ns, ns["native_harness"](HARNESS, CPU), runpy.run_path(str(HARNESS / "project.py"))["project"], runpy.run_path(str(DRIVER / "layout.py"))


def stock_overlay(source, package):
    fixtures = CONFIG["originalStock"][package]["removedFixtureSHA256"]
    for relative, digest in fixtures.items():
        path = source / relative
        require(path.is_file() and not path.is_symlink() and sha(path.read_bytes()) == digest,
                f"stock overlay source differs: {relative}")
    return dict.fromkeys(fixtures, "")


def narrow_overlay(source, package, case, binding):
    fixtures = case["files"]
    retained = binding["retained"]
    expected = {}
    for path in sorted((source / package).glob("*_test.go")):
        relative = f"{package}/{path.name}"
        spec = fixtures.get(path.name)
        if spec is None:
            expected[relative] = ""
        elif spec["span"] is not None:
            expected[relative] = retained[path.name]
    require(len(expected) == binding["replaced"], "narrow overlay mapping is incomplete")
    return expected


def compile_one(runtime, projector, layout, go, tools, work, binary_set, arm, source):
    cases = [CONFIG["cases"][name] for name in BINARY_CASES[binary_set]]
    package = cases[0]["package"]
    stem = package.replace("/", "-")
    evidence = OUT / "binaries" / binary_set / arm
    evidence.mkdir(parents=True)
    directory = work / f"{binary_set}-{arm}"
    directory.mkdir()
    wrapper = work / "wrapper/go"
    env = dict(os.environ, PATH=str(wrapper.parent) + os.pathsep + os.environ["PATH"], GOWORK=str(source / "go.work"),
               LUXO_WITNESS_REAL_GO=go, LUXO_WITNESS_PROFILE_LOG=str(evidence), GOFLAGS="-x")
    stock = binary_set.startswith("stock-")
    if stock:
        profile = CONFIG["originalStock"][package]["profile"]
        stem += "-" + profile if profile != "default" else ""
        command = "compile-performance-baseline" if arm == "A" else "compile-performance"
        args = [tools / "benchrun", command, source, directory, package, profile]
        overlay = stock_overlay(source, package)
        save(evidence / "stock-overlay-expected.json", overlay)
        overlay_path = None
    else:
        case, = cases
        projection = directory / "projection"
        binding = projector(source, projection, package, case)
        require(binding == case["projection"], "narrow source projection differs from its signed input")
        save(evidence / "projection.json", binding)
        overlay_path = projection / "overlay.json"
        args = [wrapper, "test", "-trimpath", "-c", "-overlay=" + str(overlay_path), "./" + package,
                "-o", directory / (stem + ".test")]
        overlay = narrow_overlay(source, package, case, binding)
        save(evidence / "narrow-overlay-expected.json", overlay)
    trace = directory / "go-build.trace"
    with trace.open("xb") as log:
        compile_result = subprocess.run(args, cwd=source, env=env, stdout=log, stderr=subprocess.STDOUT)
    linker = Path(output(go, "env", "GOTOOLDIR").decode().strip()) / "link"
    try:
        require(compile_result.returncode == 0, "benchmark compilation failed")
        save(evidence / "link-command.json", layout["link_invocation"](trace, linker, Path(package).name + ".test", False))
    except (RuntimeError, ValueError):
        shutil.copyfile(trace, evidence / "compile-error.log")
        raise
    runtime.assert_overlay(evidence, stem, overlay)
    binary = directory / (stem + ".test")
    if stock:
        spec = CONFIG["originalStock"][package]
        raw = runtime.sample(binary, source, package, spec["selector"], "1x")
        (evidence / "original-shard-inventory.raw").write_bytes(raw)
        runtime.inventory(raw, spec["inventory"], CPU, package, one_iteration=True)
    else:
        roots = output(binary, "-test.list=^Benchmark", cwd=source / package).decode().splitlines()
        require(sorted(roots) == sorted(cases[0]["roots"]), "unexpected isolated benchmark roots")
    for case, name in zip(cases, BINARY_CASES[binary_set]):
        raw = runtime.sample(binary, source, package, "^(" + "|".join(case["roots"]) + ")$", "1x")
        (evidence / f"{name}-inventory.raw").write_bytes(raw)
        runtime.inventory(raw, case["inventory"], CPU, package, one_iteration=True)
    runtime.inspect_binary(go, binary, evidence, "|".join(case["hot"] for case in cases), work)
    linked = any(row.split()[-1] == PREFIX + API + ".DecodeDebugTrace" for row in (evidence / "symbols.txt").read_text().splitlines())
    require(linked == (binary_set != "selection"), "trace decoder linkage differs from the expected path")
    return binary, overlay_path


def physical_hit(text):
    match = re.findall(r"(?m)^github\.com/light-speak/luxo/pkg/lux/api/trace\.go:442:\s+DecodeDebugTrace\s+(\d+(?:\.\d+)?)%$", text)
    require(len(match) == 1 and 0 < float(match[0]) <= 100, "missing physical DecodeDebugTrace hit")
    return float(match[0])


def trace_proof(runtime, go, source, work, binaries):
    hits = {}
    for route, package in (("trace", API), ("rpc-traced", RPC)):
        _, overlay = binaries[(route.removesuffix("-traced"), "H")]
        binary = work / f"{route}-covered.test"
        env = dict(os.environ, GOWORK=str(source / "go.work"))
        runtime.call(go, "test", "-trimpath", "-c", "-cover", "-coverpkg=" + PREFIX + API, "-overlay=" + str(overlay),
                     "./" + package, "-o", binary, cwd=source, env=env)
        for index, name in enumerate(TIMED[route], 1):
            tag = f"{route}-{index}"
            profile = OUT / f"{tag}-coverage.out"
            raw = runtime.call(binary, "-test.run=^$", "-test.bench=" + select((name,)), "-test.benchmem",
                               "-test.benchtime=1x", "-test.cpu=2", "-test.coverprofile=" + str(profile), cwd=source / package)
            (OUT / f"{tag}-covered.raw").write_bytes(raw)
            runtime.inventory(raw, (name,), CPU, package, one_iteration=True)
            report = runtime.call(go, "tool", "cover", "-func=" + str(profile), cwd=source, env=env).decode()
            (OUT / f"{tag}-cover-functions.txt").write_text(report)
            hits[name] = physical_hit(report)
        binary.unlink()
    return hits


def route_path(key):
    return OUT / ("-".join(key))


def measure(runtime, arms, binaries):
    counts = dict.fromkeys(ROUTES, 0)
    for key in ROUTES:
        route_path(key).mkdir()
    with (OUT / "order.tsv").open("x", buffering=1) as order:
        order.write("process\tblock\tpair\tcomparison\tmode\tcase\tside\tarm\n")
        for block, index, comparison, order_in_pair in runtime.schedule():
            for mode, case in list(ROUTES)[::(-1 if (block + index) % 2 else 1)]:
                key = mode, case
                package = CONFIG["cases"][case.removesuffix("-traced")]["package"]
                for side in order_in_pair:
                    label, arm = ("left", "right")[side], comparison[side]
                    order.write("\t".join(map(str, (sum(counts.values()) + 1, block, index, comparison, mode, case, label, arm))) + "\n")
                    raw = runtime.sample(binaries[(ROUTES[key], arm)][0], arms[arm], package, select(TIMED[case]), "200ms")
                    runtime.inventory(raw, TIMED[case], CPU, package)
                    with (route_path(key) / f"{comparison}-{block}.{label}.raw").open("ab") as evidence:
                        evidence.write(raw)
                    counts[key] += 1
    require(all(count == 120 for count in counts.values()), "incomplete paired probe schedule")
    return sum(counts.values())


def confirmed(report):
    matches = re.findall(r"(?m)^confirmed performance regression: (\S+) (\S+) ", report)
    require(len(matches) == len(set(matches)), "duplicate gate rows")
    return set(matches)


def gates(driver, runtime, tools, head):
    reports = {}
    for key, binary_set in ROUTES.items():
        mode, case = key
        package = CONFIG["cases"][case.removesuffix("-traced")]["package"]
        path = route_path(key)
        names = TIMED[case]
        if mode == "stock":
            profile = CONFIG["originalStock"][package]["profile"]
            expected = driver["plan_route"](tools, path, dict(package=package, profile=profile, timed=names, selector=select(names)))
        else:
            expected = path / "expected.json"
            inventory = [{"Package": package, "Name": name} for name in names]
            save(expected, {"Base": inventory, "Head": inventory})
        result = runtime.gate(tools, expected, head, path, package, names)
        controls = driver["PAIRS"]
        require(result.keys() == controls | {"AH-1.forward"}, "incomplete strict gate results")
        rows = confirmed((path / "AH-1.forward.gate.txt").read_text())
        allowed = {PREFIX + package + "/" + name.removeprefix("Benchmark") for name in names}
        require(bool(rows) == bool(result["AH-1.forward"]) and
                all(name in allowed and metric in {"sec/op", "B/op", "allocs/op"} for name, metric in rows), "unexpected strict gate rows")
        reports["-".join(key)] = dict(binary=binary_set, confirmed=sorted(rows), controlsGreen=all(not result[key] for key in controls))
    return reports


def qualification(row):
    require(row["processes"] == 960 and row["reports"].keys() == {"-".join(key) for key in ROUTES} and
            row["traceHits"].keys() == set(TIMED["trace"] + TIMED["rpc-traced"]) and all(0 < hit <= 100 for hit in row["traceHits"].values()),
            "incomplete witness processing or trace proof")
    reproduced = True
    for (mode, case) in ROUTES:
        evidence = row["reports"]["-".join((mode, case))]
        require(evidence["controlsGreen"] is True, "same-binary strict control failed")
        actual = {tuple(item) for item in evidence["confirmed"]}
        if mode == "stock" and case in ("selection", "rpc"):
            package = CONFIG["cases"][case]["package"]
            expected = {(PREFIX + package + "/" + name.removeprefix("Benchmark"), "sec/op") for name in TIMED[case]}
            require(actual <= expected, "unexpected stock regression")
            reproduced &= actual == expected
        else:
            require(not actual, "isolated or direct trace regression remains")
    return reproduced


def summarize(folder, diagnostic, run, attempt):
    results = [json.loads(path.read_bytes()) for path in folder.glob("*/status.json")]
    require(len(results) == len(SLOTS) and {row["slot"] for row in results} == SLOTS, "incomplete slot receipts")
    matched = []
    for row in results:
        require((row["diagnostic"], row["run"], row["attempt"]) == (diagnostic, run, attempt) and
                row["matched"] == (row["cpu"] == CPU), "wrong native run, head, attempt or CPU")
        if row["matched"] and qualification(row):
            matched.append(row["slot"])
    require(matched, "same-host original regressions did not all reproduce with clean isolated gates")
    print(json.dumps({"qualifiedSlots": matched}))


def main():
    require(sha(MANIFEST.read_bytes()) == MANIFEST_SHA, "changed native witness manifest")
    if len(sys.argv) == 6 and sys.argv[1] == "--summarize":
        return summarize(Path(sys.argv[2]), *sys.argv[3:])
    host = probe()
    if sys.argv[1:] == ["--probe"]:
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as report:
            report.write(f"matched={str(host['matched']).lower()}\n")
        if not host["matched"]:
            save(OUT / "status.json", host)
        return
    require(len(sys.argv) == 1 and host["matched"], "only the recorded native CPU may run this witness")
    verify_original(json.loads((OUT / "original.meta.json").read_bytes()), OUT / "original.zip")
    driver, runtime, project, layout = driver_assets()
    go = shutil.which("go")
    require(go, "pinned Go executable is missing")
    with TemporaryDirectory(prefix="pr84-shard08.", dir=OUT.parent) as scratch:
        work = Path(scratch)
        arms = driver["arm_sources"](go, work)
        try:
            tools = runtime.build_tools(go, arms["H"], work)
            binaries = {(case, arm): compile_one(runtime, project, layout, go, tools, work, case, arm, source)
                        for case in BINARY_CASES for arm, source in arms.items()}
            physical = trace_proof(runtime, go, arms["H"], work, binaries)
            processes = measure(runtime, arms, binaries)
            reports = gates(driver, runtime, tools, arms["H"])
        finally:
            for name in ("go.work", "go.work.sum"):
                (arms["A"] / name).unlink(missing_ok=True)
            (arms["A"] / ".tmp").rmdir()
    save(OUT / "status.json", {**host, "reports": reports, "traceHits": physical, "processes": processes})


if __name__ == "__main__":
    main()
