"""Retain a direct A/H comparison and isolate compiled test-file effects."""

from functools import partial
from gzip import decompress
from hashlib import sha256
import inspect
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
OUT = ROOT / ".tmp/stream-rpc-attribution-evidence"
MANIFEST = json.loads((HERE / "binding.json").read_text())
ROLES = {"A": "base", "T": "shared-tests", "H": "candidate"}


def check(condition, message):
    if not condition:
        raise ValueError(message)


def digest(data):
    return sha256(data).hexdigest()


def save(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n")


def call(*command, cwd=ROOT, env=None):
    return subprocess.check_output(command, cwd=cwd, env=env)


def git(*args, env=None):
    return call("git", "--no-replace-objects", *args, env=env).decode().strip()


def route():
    head = os.environ["GITHUB_SHA"]
    check(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
          os.environ.get("GITHUB_REF") == MANIFEST["ref"] and os.environ.get("GITHUB_EVENT_NAME") == "push" and
          os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted", "wrong hosted diagnostics event")
    header = git("cat-file", "-p", "HEAD").split("\n\n", 1)[0]
    check(head == git("rev-parse", "HEAD") and [line.removeprefix("parent ") for line in header.splitlines()
          if line.startswith("parent ")] == [MANIFEST["diagnosticParent"]], "wrong diagnostic parent")
    models = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
              if line.startswith("model name")}
    check(len(models) == 1 and int(os.environ["SLOT"]) in range(1, 7), "wrong hosted CPU or slot")
    cpu = models.pop()
    matched = cpu == MANIFEST["cpu"]
    if matched:
        check(call("uname", "-sm").strip() == b"Linux x86_64" and
              'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
              call("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "wrong original hosted platform")
    return {"head": head, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
            "slot": int(os.environ["SLOT"]), "cpu": cpu, "matched": matched,
            "boot": Path("/proc/sys/kernel/random/boot_id").read_text().strip()}


def product_trees(work):
    main = MANIFEST["main"]
    trees = MANIFEST["trees"]
    check(git("rev-parse", "FETCH_HEAD", "FETCH_HEAD^{tree}").splitlines() == [main, trees["A"]],
          "wrong current main")
    for role, spec in MANIFEST["patches"].items():
        index = work / (role + ".index")
        env = {**os.environ, "GIT_INDEX_FILE": str(index)}
        bundle = (HERE / spec["bundle"]).read_bytes()
        data = decompress(bundle)
        check(digest(bundle) == spec["bundleSHA256"] and digest(data) == spec["sha256"], "wrong A/T/H patch")
        patch = work / spec["filename"]
        patch.write_bytes(data)
        git("read-tree", main, env=env)
        git("apply", "--cached", "--whitespace=error-all", patch, env=env)
        check(git("write-tree", env=env) == trees[role] and
              git("diff", "--cached", "--name-only", "--no-renames", main, env=env).splitlines() == spec["paths"],
              "wrong A/T/H tree or scope")
    tests = MANIFEST["patches"]["T"]["paths"][0]
    check(git("rev-parse", f"{trees['T']}:{tests}") == git("rev-parse", f"{trees['H']}:{tests}"),
          "RPC tests differ across T/H")
    for tree in trees.values():
        check(git("rev-parse", f"{tree}:go.mod", f"{tree}:go.sum").splitlines() == MANIFEST["moduleBlobs"],
              "wrong module graph")
        for name, blob in MANIFEST["fixtureBlobs"].items():
            check(git("rev-parse", f"{tree}:{name}") == blob, "wrong frozen RPC benchmark")
    return trees


def replace_once(text, expected, replacement):
    check(text.count(expected) == 1, f"changed paired harness marker: {expected}")
    return text.replace(expected, replacement)


def extend_pairs(runtime):
    runtime["PAIRS"] = tuple(MANIFEST["pairedProtocol"]["comparisons"])
    measure = inspect.getsource(runtime["measure"])
    measure = replace_once(measure, "need(measured==120", "need(measured==240")
    gate = inspect.getsource(runtime["gate"])
    gate = replace_once(gate, "comparison != 'AH'", "comparison[0] == comparison[1]")
    gate = replace_once(gate, "groups = [files] if comparison=='AH'", "groups = [files] if comparison[0] != comparison[1]")
    flags = next(line for line in gate.splitlines() if "--approved-costs" in line)
    gate = replace_once(gate, flags, "        flags = []")
    rejected = inspect.getsource(runtime["rejected_gate"])
    rejected = replace_once(rejected, "comparison=='AH'", "comparison[0] != comparison[1]")
    for code in (measure, gate, rejected):
        exec(compile(code, "<pinned paired harness adaptation>", "exec"), runtime)
    return runtime


def report_layout(case, runtime):
    closures = []
    binary_meta = {}
    for role in ROLES.values():
        path = OUT / role
        overlay = json.loads((path / "pkg-lux-rpc.overlay.json").read_text())
        check(overlay == {"pkg/lux/rpc/public_boundary_test.go": ""}, "changed stock benchmark overlay")
        dependencies = (path / "pkg-lux-rpc.dependencies.tsv").read_text().splitlines()
        closures.append([line for line in dependencies if not line.startswith("github.com/light-speak/luxo/pkg/lux/rpc.test\t")])
        for filename in ("hot.txt", "symbols.txt", "sections.txt"):
            check((path / filename).stat().st_size > 0, "linked evidence missing")
        runtime["inventory"]((path / "discovery.raw").read_bytes(), case["leaves"], case["cpu"], case["package"], one_iteration=True)
        binary_meta[role] = json.loads((path / "elf.json").read_text())
    check(closures[0] and closures[0] == closures[1] == closures[2], "RPC dependency closure changed")
    return binary_meta


def execute(identity):
    check(identity["matched"] and identity == route(), "route or CPU changed")
    driver_path = ROOT / ".tmp/pr83-paired-driver"
    driver_py = driver_path / "scripts/diagnose-pr158-opt-ins/run.py"
    check(call("git", "rev-parse", "HEAD", cwd=driver_path).decode().strip() == MANIFEST["driverCommit"] and
          digest(driver_py.read_bytes()) == MANIFEST["driverSHA256"], "wrong original paired driver")
    driver = runpy.run_path(str(driver_py))["compile_arm"].__globals__
    driver.update(ROOT=ROOT, OUT=OUT, ROLES=ROLES, PROFILE_SHA=MANIFEST["compilerProfileSHA256"])
    # The borrowed Git helper binds its default directory when it is loaded.
    driver["git"] = partial(driver["git"], cwd=ROOT)
    runtime, helper = driver["harness"]()
    runtime = extend_pairs(runtime)
    runtime["CONFIG"] = {**runtime["CONFIG"], "cpu": MANIFEST["cpu"]}
    go = shutil.which("go")
    check(go and not os.environ.get("GOMAXPROCS") and
          json.loads(call(go, "env", "-json", *driver["TOOLCHAIN"])) == driver["TOOLCHAIN"],
          "wrong original Go toolchain")
    save(OUT / "compiler.json", {"go": driver["TOOLCHAIN"], "goSHA256": runtime["digest"](Path(go)),
                                 "image": os.environ["ImageVersion"]})
    (OUT / "lscpu.json").write_bytes(call("lscpu", "--json"))
    with TemporaryDirectory(prefix="rpc-attribution-", dir=OUT.parent) as tmp:
        work = Path(tmp)
        os.environ.update(TMPDIR=str(work), GOTMPDIR=str(work))
        trees = product_trees(work)
        save(OUT / "source.json", MANIFEST)
        arms = {role: work / role for role in ROLES}
        for role, source in arms.items():
            driver["materialize"](trees[role], source)
            env = {**os.environ, "GOWORK": str(source / "go.work")}
            mods = dict(line.split() for line in call(go, "list", "-m", "-f", "{{.Path}} {{.Version}}",
                        *MANIFEST["moduleVersions"], cwd=source, env=env).decode().splitlines())
            check(mods == MANIFEST["moduleVersions"], "wrong selected modules")
        check(len({(path / "go.work").read_bytes() for path in arms.values()}) == 1, "wrong module workspace")
        tooling = MANIFEST["compilerTooling"]
        check(git("rev-parse", tooling["revision"] + "^{tree}") == tooling["tree"],
              "wrong original compiler-tool source")
        tool_source = work / "compiler-tool-source"
        driver["materialize"](tooling["tree"], tool_source)
        tools = work / "tools"
        tools.mkdir()
        for name in ("benchplan", "benchrun", "benchgate"):
            call(go, "build", "-p", "1", "-o", tools / name, "./scripts/" + name, cwd=tool_source)
        call(go, "install", driver["BENCHSTAT"], cwd=tool_source, env={**os.environ, "GOBIN": str(tools)})
        profile = call(tools / "benchrun", "performance-profile")
        (OUT / "compile-profile.txt").write_bytes(profile)
        check(digest(profile) == MANIFEST["compilerProfileSHA256"], "original compiler profile changed")
        save(OUT / "tools.json", {p.name: runtime["digest"](p) for p in tools.iterdir()})
        wrapper = work / "wrapper/go"
        wrapper.parent.mkdir()
        shutil.copyfile(helper, wrapper)
        wrapper.chmod(0o700)
        case = MANIFEST["case"]
        selected = driver["prepare_plan"](tools / "benchplan", case, OUT)
        binaries = {role: driver["compile_arm"](go, runtime, tools, wrapper, case, work, OUT, path, role)
                    for role, path in arms.items()}
        save(OUT / "linked-layout.json", report_layout(case, runtime))
        samples = OUT / "samples"
        samples.mkdir()
        count = runtime["measure"](arms, binaries, case["package"], driver["selector"](case["leaves"]), case["leaves"], samples)
        codes = runtime["gate"](tools, selected, arms["H"], samples, case["package"], case["leaves"])
        check(identity == route(), "runner changed while sampling")
    controls = {name: code for name, code in codes.items() if name[:2] in ("AA", "TT", "HH")}
    check(len(controls) == 12 and len(codes) == 15, "wrong paired control or comparator inventory")
    save(OUT / "result.json", {"route": identity, "codes": codes, "controlsPass": not any(controls.values()),
                              "timedProcesses": count, "scratchRemoved": not work.exists(),
                              "releaseAcceptance": False})
    check(not any(controls.values()), "invalid same-binary control")


if __name__ == "__main__":
    identity = route()
    if sys.argv[1:] == ["--probe"]:
        OUT.mkdir(parents=True)
        save(OUT / "route.json", identity)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
            output.write("matched=" + str(identity["matched"]).lower() + "\n")
    else:
        check(not sys.argv[1:], "unexpected diagnostic argument")
        execute(json.loads((OUT / "route.json").read_text()))
