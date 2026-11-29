"""Reproduce two legacy #84 benchmarks and observe the live Router paths separately."""
import importlib.util
import io
import json
import os
from pathlib import Path
import re
import shutil
import sys
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/pr84-xeon-live-evidence"
PARENT = "ca156d90daf02f43ff4bf1499fa0572b0d7cc983"
BRANCH = "diagnostics/pr84-router-coverage"
PREFIX = "pr84-6975-live-layout"
REPO = "light-speak/luxo"
SLOTS = (1, 2, 3, 4, 5, 6)
XEON = "Intel(R) Xeon(R) 6975P-C"
EPYC = "AMD EPYC 7763 64-Core Processor"
MODELS = {XEON: ("disabled", "enabled", "slot"), EPYC: ("boolean128",)}
APP = HERE / "application.go.txt"
APP_SHA = "fbd6fe643b9940fcb37a7eb3c93bc213af9d8f38af3cec2577e15761a38120ef"
MODULE = "github.com/light-speak/luxo/pkg/lux/api"
APP_OUTPUT = {
    "disabled": ("7b2264617461223a34327d", 0), "enabled": ("7b2264617461223a34327d", 1),
    "slot": ("54", 0), "boolean128": ("8002", 0),
}
GO_FIELDS = ("GOVERSION", "GOHOSTOS", "GOHOSTARCH", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED", "GOFLAGS", "GOTOOLCHAIN")
GO_VALUES = ("go1.27.1", "linux", "amd64", "linux", "amd64", "v1", "1", "", "local")
HOT = r"lux/api\.\(\*Router\)\.(serveCall|executeHTTPHandler|logHTTPCompletion)$|lux/api\.\(\*binaryParamDecoder\)\.decodeParam$|lux/api\.(\(\*Request\)\.markParamPresent|readBinaryBoolArray)$"
ANCHORS = {
    "assigned": ("router.go", "logStarted = time.Now()"),
    "forwarded": ("router.go", "rt.executeHTTPHandler(w, r, req, fn.call, binaryMode, metrics, trace, logStarted)"),
    "completion_call": ("router.go", "rt.logHTTPCompletion(req.API, call.duration, logStarted, nil)"),
    "completion_entry": ("router.go", "if !started.IsZero() && rt.shouldLogRequest(err) {"),
    "accepted": ("router.go", "rt.logAcceptedRequestTiming(name, duration, time.Since(started), err)"),
    "typed_presence": ("binary.go", "d.req.markParamPresent(paramIndex)"),
    "typed_write": ("binary.go", "*d.req.paramSlot(paramIndex) = value"),
    "boolean_item": ("binary.go", "values[i], off = value, off+consumed"),
}
COUNTS = re.compile(r"([^:]+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)")
PATHS = ["A\t.github/workflows/diagnose-pr84-router-coverage.yml",
         "M\tscripts/diagnose-pr84-xeon-live/run.py"]

previous = HERE.parent / "diagnose-pr84-bhq-main197/run.py"
spec = importlib.util.spec_from_file_location("previous_pr84_witness", previous)
old = importlib.util.module_from_spec(spec)
spec.loader.exec_module(old)
require, call, git, save, digest = old.require, old.call, old.git, old.save, old.digest
old.OUT = OUT
CONFIG = old.CONFIG


def check_inputs():
    require(digest(previous) == "26c926909f1ff114d1899f843e2a1ac3dd43b4353212ca4aacf702061fcc0cac",
            "changed previous witness")
    old.check_config()
    require(digest(APP) == APP_SHA and XEON == CONFIG["required_cpu"], "changed witness application or CPU")


def bound_head():
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.environ["GITHUB_REPOSITORY"] == REPO and os.environ["GITHUB_EVENT_NAME"] == "push" and
            os.environ["GITHUB_REF"] == "refs/heads/" + BRANCH and os.environ["GITHUB_SHA"] == head,
            "unexpected diagnostic event")
    require(git(ROOT, "show", "-s", "--format=%P", head) == PARENT and
            git(ROOT, "diff", "--name-status", PARENT, head).splitlines() == PATHS,
            "changed diagnostic parent or paths")
    return head


def boot_id():
    return Path("/proc/sys/kernel/random/boot_id").read_text().strip()


def artifact_name(slot):
    return f"{PREFIX}-{os.environ['GITHUB_RUN_ID']}-{os.environ['GITHUB_RUN_ATTEMPT']}-slot-{slot}"


def host():
    head = bound_head()
    slot = int(os.environ["SLOT"])
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    require(slot in SLOTS and os.environ["RUNNER_KIND"] == "github-hosted" and len(models) == 1,
            "wrong slot or host")
    cpu = models.pop()
    modes = MODELS.get(cpu, ())
    if modes:
        require(call("uname", "-sm").strip() == b"Linux x86_64" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
                call("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "wrong native platform")
    return {"slot": slot, "cpu": cpu, "modes": list(modes), "head": head, "boot_id": boot_id(),
            "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}


def materialize(go, work):
    actual = tuple(call(go, "env", *GO_FIELDS).decode().splitlines())
    require(actual == GO_VALUES, "unexpected Go toolchain or flags")
    changes = ["M\tpkg/lux/api/trace.go", "M\tpkg/lux/api/trace_encoding_test.go"]
    head_repo = old.CHECKOUT / "H"
    require(git(head_repo, "show", "-s", "--format=%P", "HEAD").split() ==
            [row["sha"] for row in CONFIG["H"]["parents"]] and
            git(head_repo, "diff", "--name-status", CONFIG["B"]["commit"], "HEAD").splitlines() == changes,
            "wrong production provenance")
    sources = {}
    for arm in ("B", "H"):
        repo = old.CHECKOUT / arm
        require(git(repo, "rev-parse", "HEAD") == CONFIG[arm]["commit"] and
                git(repo, "rev-parse", "HEAD^{tree}") == CONFIG[arm]["tree"] and
                not git(repo, "status", "--porcelain"), "wrong source " + arm)
        require(not any(Path(name).name == ".gitattributes" for name in
                        git(repo, "ls-tree", "-r", "--name-only", "HEAD").splitlines()),
                "source archive attributes changed")
        source = work / arm
        old.archive_source(repo, "HEAD", source)
        for item in CONFIG["unchanged_sources"]:
            require(digest(source / item["path"]) == item["sha256_both"], "changed route or fixture")
        require(digest(source / "pkg/lux/api/trace_encoding_test.go") == CONFIG[arm]["trace_test_sha256"],
                "changed stock test translation unit")
        (source / ".tmp").mkdir()
        call("sh", source / "scripts/setup-modules.sh", source, cwd=source)
        sources[arm] = source
    require((sources["B"] / "go.work").read_bytes() == (sources["H"] / "go.work").read_bytes(),
            "different module workspaces")
    save(OUT / "binding.json", {"B": CONFIG["B"], "H": CONFIG["H"], "appSHA256": APP_SHA,
                               "goSHA256": digest(Path(go)), "goEnv": dict(zip(GO_FIELDS, actual)), "boot": boot_id()})
    return sources


def stock(go, sources, work):
    runtime = old.runtime_for(XEON)
    runtime.CONFIG["A"] = CONFIG["B"]
    tools = runtime.build_tools(go, sources["H"], work)
    short = CONFIG["cases"]["short"]
    binaries = {arm: old.compile_case(runtime, go, tools, source, arm, short, work, OUT / "stock" / arm)
                for arm, source in sources.items()}
    arms = {"A": sources["B"], "H": sources["H"]}
    tests = {"A": binaries["B"], "H": binaries["H"]}
    results = {}
    for name in ("short", "short-guards"):
        case = CONFIG["cases"][name]
        path = OUT / "stock" / name
        expected = old.plan_case(tools, case, path)
        count = runtime.measure(arms, tests, case["package"], old.select(case["timed"]), case["timed"], path)
        gates = runtime.gate(tools, expected, sources["H"], path, case["package"], case["timed"])
        report = (path / "AH-1.forward.gate.txt").read_text()
        results[name] = {"BH": {"left": "B", "right": "H", "processes": count, "gates": gates,
                                "confirmed": re.findall(r"^confirmed performance regression: (\S+) (\S+) ", report, re.M)}}
    return results


def verify_stock(results):
    require(set(results) == {"short", "short-guards"}, "missing stock suites")
    # Reuse the previous receipt validator for a single exact B/H comparison.
    old.COMPARISONS = {"BH": ("B", "H")}
    old.verify_results(results)


def source_anchors(source):
    locations = {}
    for key, (file, marker) in ANCHORS.items():
        lines = (source / "pkg/lux/api" / file).read_text().splitlines()
        if key == "boolean_item":
            start = next(i for i, line in enumerate(lines) if line.startswith("func readBinaryBoolArray("))
            end = next(i for i, line in enumerate(lines[start:], start) if line == "}")
            candidates = range(start, end)
        else:
            candidates = range(len(lines))
        found = [(i + 1, lines[i].index(marker) + 1) for i in candidates if marker in lines[i]]
        require(len(found) == 1, "ambiguous versioned source anchor: " + key)
        locations[key] = (MODULE + "/" + file, found[0])
    return locations


def coverage_counts(raw, locations):
    lines = raw.decode().splitlines()
    require(lines and lines[0] == "mode: count", "wrong coverage mode or empty Go profile")
    blocks = {}
    for line in lines[1:]:
        match = COUNTS.fullmatch(line)
        require(match is not None, "invalid Go coverage record")
        file, sl, sc, el, ec, statements, count = match.groups()
        start, end = (int(sl), int(sc)), (int(el), int(ec))
        blocks.setdefault(file, []).append((start, end, int(count)))
    points = {}
    for key, (file, marker) in locations.items():
        matched = [count for start, end, count in blocks.get(file, []) if start <= marker < end]
        require(len(matched) == 1, "missing or overlapping physical cover block: " + key)
        points[key] = matched[0]
    return points


def verify_mode(mode, response, hits):
    body, log_lines = APP_OUTPUT[mode]
    require(response == {"mode": mode, "status": 200, "bodyHex": body, "logLines": log_lines},
            "bad live response: " + mode)
    logging, typed, booleans = int(mode == "enabled"), int(mode in {"slot", "boolean128"}), int(mode == "boolean128")
    require(hits == {"assigned": logging, "forwarded": 1, "completion_call": 1, "completion_entry": 1,
                     "accepted": logging, "typed_presence": typed, "typed_write": typed, "boolean_item": 128 * booleans},
            "wrong observed serveCall or decoder blocks: " + mode)


def inspect(go, binary, directory, work):
    # Inspect the ordinary application, never the instrumented or test ELF.
    runtime = old.runtime_for(XEON)
    runtime.inspect_binary(go, binary, directory, HOT, work)
    require("go1.27.1" in (directory / "buildinfo.txt").read_text().splitlines()[0] and
            all("(*Router)." + name in (directory / "symbols.txt").read_text()
                for name in ("serveCall", "executeHTTPHandler")), "wrong ordinary application ELF")


def live(go, source, arm, work, modes):
    directory = OUT / "live" / arm
    directory.mkdir(parents=True)
    app = source / ".tmp/live.go"
    shutil.copyfile(APP, app)
    env = dict(os.environ, GOWORK=str(source / "go.work"))
    env.pop("GOCOVERDIR", None)
    dependencies = call(go, "list", "-deps", app, cwd=source, env=env)
    require(MODULE.encode() in dependencies.splitlines() and b"testing" not in dependencies.splitlines(),
            "unexpected ordinary dependency closure")
    (directory / "dependencies.txt").write_bytes(dependencies)
    ordinary, covered = work / (arm + "-live"), work / (arm + "-cover")
    args = (go, "build", "-trimpath", "-buildvcs=false")
    call(*args, "-o", ordinary, app, cwd=source, env=env)
    inspect(go, ordinary, directory, work)
    main_package = call(go, "list", app, cwd=source, env=env).decode().strip()
    require(main_package == "command-line-arguments", "wrong coverage executable package")
    # The entry package installs the runtime exit hook for a coverage build.
    call(*args, "-cover", "-covermode=count", "-coverpkg=" + MODULE + "," + main_package,
         "-o", covered, app, cwd=source, env=env)
    locations = source_anchors(source)
    save(directory / "source-anchors.json", locations)
    for mode in modes:
        covers = work / (arm + "-cover-" + mode)
        covers.mkdir()
        response = call(ordinary, mode, cwd=source, env=env)
        observed = call(covered, mode, cwd=source, env=dict(env, GOCOVERDIR=str(covers)))
        require(response == observed, "coverage build changed ordinary response")
        require(all(len(files) == 1 and files[0].stat().st_size > 0 for files in
                    (list(covers.glob("covmeta.*")), list(covers.glob("covcounters.*")))),
                "coverage executable did not flush one process's data")
        path = directory / (mode + ".cover.txt")
        call(go, "tool", "covdata", "textfmt", "-i=" + str(covers), "-o=" + str(path), cwd=source, env=env)
        hits = coverage_counts(path.read_bytes(), locations)
        verify_mode(mode, json.loads(response), hits)
        (directory / (mode + ".json")).write_bytes(response)
        save(directory / (mode + ".hits.json"), hits)


def run(slot):
    go = shutil.which("go")
    require(go is not None, "missing native Go")
    status = {**slot, "state": "incomplete", "stock": {}}
    try:
        with TemporaryDirectory(prefix="pr84-6975-live.", dir=OUT.parent) as temporary:
            work = Path(temporary)
            setup = work / "setup"
            setup.mkdir()
            os.environ.update(GOCACHE=str(work / "go-cache"), TMPDIR=str(setup), GOTMPDIR=str(setup))
            sources = materialize(go, work)
            if slot["cpu"] == XEON:
                status["stock"] = stock(go, sources, work)
            for arm, source in sources.items():
                live(go, source, arm, work, slot["modes"])
            require(boot_id() == slot["boot_id"], "boot changed")
        status.update(state="complete", private_work_removed=True)
    finally:
        save(OUT / "status.json", status)
    if slot["cpu"] == XEON:
        verify_stock(status["stock"])


def authenticated_slot(metadata, slot, head):
    names = [row for row in metadata if row["name"] == artifact_name(slot) and not row["expired"] and
             row["workflow_run"]["id"] == int(os.environ["GITHUB_RUN_ID"]) and row["workflow_run"]["head_sha"] == head]
    require(len(names) == 1, "missing or duplicate signed slot")
    row = names[0]
    raw = call("gh", "api", f"repos/{REPO}/actions/artifacts/{row['id']}/zip")
    require(len(raw) == row["size_in_bytes"] and "sha256:" + old.sha256(raw).hexdigest() == row["digest"],
            "wrong signed artifact digest")
    with ZipFile(io.BytesIO(raw)) as data:
        require(len(data.namelist()) == len(set(data.namelist())) and data.testzip() is None, "corrupt slot ZIP")
        route = json.loads(data.read("route.json"))
        status = json.loads(data.read("status.json"))
        require(all(status.get(key) == value for key, value in route.items()) and route["slot"] == slot and
                route["head"] == head and route["run"] == os.environ["GITHUB_RUN_ID"] and
                route["attempt"] == os.environ["GITHUB_RUN_ATTEMPT"] and route["boot_id"] and
                route["modes"] == list(MODELS.get(route["cpu"], ())), "unexpected native route receipt")
        require(status["state"] == ("complete" if route["modes"] else "unsupported-cpu"), "incomplete slot")
        if route["modes"]:
            binding = json.loads(data.read("binding.json"))
            require(status["private_work_removed"] is True and binding["boot"] == route["boot_id"] and
                    binding["B"] == CONFIG["B"] and binding["H"] == CONFIG["H"] and
                    binding["appSHA256"] == APP_SHA and binding["goEnv"] == dict(zip(GO_FIELDS, GO_VALUES)),
                    "source or platform evidence changed")
            status["ordinaryELF"] = {}
            for arm in ("B", "H"):
                base = "live/" + arm + "/"
                anchors = json.loads(data.read(base + "source-anchors.json"))
                status["ordinaryELF"][arm] = json.loads(data.read(base + "elf.json"))
                for mode in route["modes"]:
                    counts = coverage_counts(data.read(base + mode + ".cover.txt"), anchors)
                    require(counts == json.loads(data.read(base + mode + ".hits.json")), "raw coverage changed")
                    verify_mode(mode, json.loads(data.read(base + mode + ".json")), counts)
        if route["cpu"] == XEON:
            verify_stock(status["stock"])
        else:
            require(not status["stock"], "stock tests ran on a different CPU")
    return {"artifact": {key: row[key] for key in ("id", "digest", "size_in_bytes")}, **status}


def summarize():
    head = bound_head()
    run_id = os.environ["GITHUB_RUN_ID"]
    metadata = json.loads(call("gh", "api", f"repos/{REPO}/actions/runs/{run_id}/artifacts?per_page=100"))["artifacts"]
    slots = [authenticated_slot(metadata, slot, head) for slot in SLOTS]
    require(len({row["boot_id"] for row in slots}) == len(SLOTS), "duplicate runner boot")
    xeon = [row for row in slots if row["cpu"] == XEON]
    uncovered = sorted(set(MODELS) - {row["cpu"] for row in slots})
    wanted = {row["leaf"] for row in CONFIG["original_red_leaves"] if row["cpu"] == XEON}
    reproduced = [row["slot"] for row in xeon if wanted <=
                  {leaf for leaf, unit in row["stock"]["short"]["BH"]["confirmed"] if unit == "sec/op"}]
    red = [row["slot"] for row in xeon if any(value["BH"]["gates"]["AH-1.forward"] for value in row["stock"].values())]
    (ROOT / ".tmp").mkdir(exist_ok=True)
    save(ROOT / ".tmp/pr84-6975-live-summary.json", {"slots": slots, "uncovered_cpu_routes": uncovered,
                                                    "legacy_reproduced": reproduced, "legacy_red_slots": red,
                                                    "ordinary_application_timing": "not measured"})
    require(xeon, "no matched 6975P-C ran")
    require(not red, "stock B/H performance regression remains; see authenticated legacy and live evidence")


def replay_live():
    head = bound_head()
    go = shutil.which("go")
    require(go is not None and os.environ["RUNNER_KIND"] == "github-hosted", "missing hosted Go")
    require(tuple(call(go, "env", *GO_FIELDS).decode().splitlines()) == GO_VALUES, "wrong native Go toolchain")
    modes = tuple(APP_OUTPUT)
    OUT.mkdir(parents=True, exist_ok=False)
    start = boot_id()
    with TemporaryDirectory(prefix="pr84-router-coverage.", dir=OUT.parent) as temporary:
        work = Path(temporary)
        setup = work / "setup"
        setup.mkdir()
        os.environ.update(GOCACHE=str(work / "go-cache"), TMPDIR=str(setup), GOTMPDIR=str(setup))
        sources = materialize(go, work)
        for arm, source in sources.items():
            live(go, source, arm, work, modes)
        require(boot_id() == start, "boot changed")
    require(not work.exists(), "owned coverage work remains")
    save(OUT / "coverage-receipt.json", {"head": head, "boot": start, "modes": modes,
         "go": GO_VALUES[0], "arms": {arm: CONFIG[arm] for arm in sources},
         "scope": "public Router responses and physical coverage only; existing strict timing unchanged"})


def main():
    check_inputs()
    if sys.argv[1:] == ["--live-only"]:
        replay_live()
        return
    if sys.argv[1:] == ["--summarize"]:
        summarize()
        return
    slot = host()
    OUT.mkdir(parents=True, exist_ok=True)
    if sys.argv[1:] == ["--probe"]:
        save(OUT / "route.json", slot)
        if not slot["modes"]:
            save(OUT / "status.json", {**slot, "state": "unsupported-cpu", "stock": {}})
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as stream:
            print("matched=" + ("true" if slot["modes"] else "false"), file=stream)
        return
    require(not sys.argv[1:] and slot["modes"] and json.loads((OUT / "route.json").read_bytes()) == slot,
            "route not authenticated by initial native probe")
    run(slot)


if __name__ == "__main__":
    main()
