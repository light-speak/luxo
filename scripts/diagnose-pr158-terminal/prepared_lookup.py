"""Measure only the missing ordinary PreparedLookup and JSONToBinary timings."""
import io
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import sys
from tempfile import TemporaryDirectory
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
t = runpy.run_path(str(HERE / "run.py"))
ROOT, CONFIG, run, require, git, sha, save = (t[key] for key in
    ("ROOT", "CONFIG", "run", "require", "git", "sha", "save"))
OUT = ROOT / ".tmp/pr158-prepared-lookup-evidence"
BRANCH = "refs/heads/diagnostics/pr158-prepared-lookup"
PARENT = "83617fcf3d2d36f4fc37c87322924d78993cc42f"
WORKFLOW = ".github/workflows/diagnose-pr158-prepared-lookup.yml"
CPU = CONFIG["routes"]["xeon6975p-c"]["cpu"]
PACKAGE = "pkg/lux/schema"
STOCK = [case for case in CONFIG["routes"]["xeon6975p-c"]["cases"] if case["package"] == PACKAGE][0]
NAMES = tuple(f"Benchmark{root}/fields={count}/{name}-2"
              for root in ("OrdinaryPreparedLookup", "OrdinaryJSONToBinary")
              for count in (2, 16) for name in ("Record", "Payload"))
ORIGINAL = (
    (15287081543, 46201839494, CONFIG["H"]["commit"], 150399,
     "2e5e3e50eca5c3f1a7c35527189238cd3e749a58eb544e56bc571d06c29ce48c"),
    (15288744827, 46208949129, "2378686f6dffdf14949d9c8c8744b5c2dfc0eec4", 725038,
     "20dd1ce7a72be14c344d1edd3dbea8be33009c01603c062f2db36e55f2a402cf"),
    (15289101733, 46210142282, PARENT, 16463,
     "38dcd3d430e3ac0f7a9bfd136a2cfb829e50703ec2f3c816bc842bdb5d297180"),
)


def route():
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REF") == BRANCH and
            os.environ.get("GITHUB_SHA") == head and git(ROOT, "show", "-s", "--format=%P", head) == PARENT,
            "unexpected hosted event")
    prefix = HERE.relative_to(ROOT).as_posix()
    assets = {WORKFLOW, f"{prefix}/prepared_lookup.py", f"{prefix}/prepared-lookup.go.txt"}
    require(set(git(ROOT, "diff", "--no-renames", "--name-status", PARENT, head).splitlines()) ==
            {f"A\t{path}" for path in assets}, "unexpected diagnostic scope")
    assets.update(f"{prefix}/{name}" for name in ("run.py", "manifest.json"))
    for path in sorted(assets):
        require((ROOT / path).read_bytes() == run("git", "-C", ROOT, "show", f"{head}:{path}"),
                f"checkout differs: {path}")
    cpu = t["cpu_model"](Path("/proc/cpuinfo").read_text())
    receipt = {"cpu": cpu, "matching": cpu == CPU, "bootID": Path("/proc/sys/kernel/random/boot_id").read_text().strip(),
               "head": head, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    OUT.mkdir(parents=True, exist_ok=True)
    path = OUT / "route.json"
    if path.exists():
        require(json.loads(path.read_bytes()) == receipt, "runner changed")
    else:
        save(path, receipt)
    if receipt["matching"]:
        require(run("uname", "-sm").strip() == b"Linux x86_64" and run("getconf", "_NPROCESSORS_ONLN").strip() == b"4" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines(), "unexpected native runner")
    return receipt


def prepared_family(raw):
    return b"".join(line for line in raw.splitlines(keepends=True)
                    if not line.startswith(b"Benchmark") or line.startswith(b"BenchmarkPreparedLookup/"))


def check_history(runtime, signed):
    roots = {f"BenchmarkPreparedLookup/fields={count}/{name}/before={str(before).lower()}-2"
             for count in (2, 16) for name in ("Record", "Payload", "missing") for before in (False, True)}
    require(len(roots) == 12 and roots == {leaf for leaf in STOCK["inventory"] if leaf.startswith("BenchmarkPreparedLookup/")},
            "PreparedLookup stock family changed")
    with ZipFile(io.BytesIO(signed[0])) as formal:
        inventory = json.loads(formal.read("benchmark-expected.json"))
        for arm in ("Base", "Head"):
            require({leaf["Name"] for leaf in inventory[arm] if leaf["Package"] == PACKAGE and
                     leaf["Name"].startswith("BenchmarkPreparedLookup/")} == roots, "wrong formal stock inventory")
        leaves = [name.removesuffix("-2") for name in sorted(roots) if not name.endswith("before=true-2") and "/missing/" not in name]
        selector = "|".join("/".join(f"^{item}$" for item in name.split("/")) for name in leaves)
        require(formal.read("benchmark-confirmation-batch.tsv").decode().splitlines() ==
                [f"{PACKAGE}\tdefault\t{selector}"], "wrong formal confirmation targets")
        require(all(CONFIG[role]["commit"] in formal.read("benchmark-revisions.txt").decode()
                    for role in ("A", "H")), "wrong formal stock revisions")
    with ZipFile(io.BytesIO(signed[1])) as stock:
        require(json.loads(stock.read("route.json"))["cpu"] == CPU, "wrong original stock CPU")
        results = json.loads(stock.read("status.json"))["cases"][4]
        require(all(results["gates"][key] == 0 for key in t["CONTROLS"]) and
                {"Benchmark" + name.removeprefix("github.com/light-speak/luxo/pkg/lux/schema/")
                 for name, unit in results["confirmed"] if "PreparedLookup/" in name and unit == "sec/op"}
                == {f"{name}-2" for name in leaves}, "missing native two-group stock witness")
        for role in ("A", "H"):
            prefix = f"05/{role}/"
            runtime.inventory(prepared_family(stock.read(prefix+"inventory.raw")), roots, CPU, PACKAGE, one_iteration=True)
            require(b"go1.27.4" in stock.read(prefix+"buildinfo.txt").splitlines()[0] and
                    json.loads(stock.read(prefix+"pkg-lux-schema.overlay.json")) == {}, "wrong original stock compile profile")
    with ZipFile(io.BytesIO(signed[2])) as ordinary:
        outputs = json.loads(ordinary.read("base.json"))
        require(outputs == json.loads(ordinary.read("head.json")) and
                outputs["models"] == [f"{count}/{name}/00015400" for count in (2, 16) for name in ("Record", "Payload")],
                "missing prior ordinary output")
    return {"stockInventory": sorted(roots), "formalLeaves": leaves, "priorOrdinaryOutputs": outputs["models"]}


def authenticate(runtime):
    metadata, payloads = [], []
    for aid, previous_run, commit, size, digest in ORIGINAL:
        endpoint = f"repos/light-speak/luxo/actions/artifacts/{aid}"
        meta = json.loads(run("gh", "api", endpoint))
        archive = run("gh", "api", endpoint+"/zip")
        require(meta["id"] == aid and not meta["expired"] and
                meta["workflow_run"]["id"] == previous_run and meta["workflow_run"]["head_sha"] == commit and
                meta["digest"] == "sha256:"+digest and len(archive) == meta["size_in_bytes"] == size and
                sha(archive) == digest, "historical artifact identity differs")
        with ZipFile(io.BytesIO(archive)) as bundle:
            require(len(set(bundle.namelist())) == len(bundle.namelist()) and bundle.testzip() is None,
                    "historical artifact is corrupt")
        metadata.append(meta)
        payloads.append(archive)
    return {"artifacts": metadata, **check_history(runtime, payloads)}


def application(runtime, go, work, arms):
    program = work / "main.go"
    program.write_bytes((HERE / "prepared-lookup.go.txt").read_bytes())
    binaries = {}
    pattern = r"main\.(lookupBatch|jsonBatch)$|schema\.\(\*Schema\)\.(LookupModel|JSONToBinary)$|runtime\.mapaccess1_faststr$"
    for role, source in arms.items():
        destination = OUT / role
        destination.mkdir()
        env = os.environ | {"GOWORK": str(source / "go.work")}
        binaries[role] = work / f"schema-{role}"
        deps = run(go, "list", "-deps", "-f", '{{.ImportPath}}\t{{join .GoFiles ","}}', program, cwd=source, env=env)
        require(not re.search(rb"(?m)^testing(?:/[^\t]*)?\t|\b[^,\t]*_test\.go\b", deps) and
                b"github.com/light-speak/luxo/pkg/lux/schema\t" in deps, "ordinary ELF linked a test dependency")
        (destination / "dependencies.tsv").write_bytes(deps)
        run(go, "build", "-trimpath", "-buildvcs=false", "-o", binaries[role], program, cwd=source, env=env)
        t["check_elf"](runtime, go, binaries[role], destination, pattern, work)
        hot = (destination / "hot.txt").read_text()
        symbols = {block.splitlines()[0]: block
                   for block in re.split(r"(?m)(?=^TEXT )", hot.strip()) if block.startswith("TEXT ")}
        for entry, map_calls in (("main.lookupBatch", 2), ("schema.(*Schema).JSONToBinary", 3)):
            found = [body for title, body in symbols.items() if entry+"(SB)" in title]
            require(len(found) == 1 and (found[0].count("CALL runtime.mapaccess1_faststr(SB)") == map_calls or
                    "CALL github.com/light-speak/luxo/pkg/lux/schema.(*Schema).LookupModel(SB)" in found[0]),
                    f"missing ordinary model and type map lookup: {role}/{entry}")
        raw = run(binaries[role], CPU, "1x", cwd=source, timeout=30)
        runtime.inventory(raw, NAMES, CPU, PACKAGE, one_iteration=True)
        (destination / "probe.raw").write_bytes(raw)
    return binaries


def measure(host):
    require(t["file_sha"](t["MANIFEST"]) == t["MANIFEST_SHA"] and
            t["file_sha"](t["HARNESS"]/"go-capture.py") == t["CAPTURE_SHA"],
            "changed paired compiler capture or original manifest")
    go = shutil.which("go")
    require(go and git(t["HARNESS"], "rev-parse", "HEAD") == "5376367706e217b18a676dfe932004a0f5419a04",
            "wrong hosted toolchain or paired harness")
    actual = run(go, "env", *t["FIELDS"]).decode().splitlines()
    t["validate_compiler"](actual)
    runtime = t["runtime"](CPU)
    runtime.OUT = OUT
    runtime.CONFIG.update({"A": CONFIG["A"], "compileProfileSHA256":CONFIG["profileSHA256"]})
    history = authenticate(runtime)
    save(OUT / "history.json", history)
    def sample(binary, source, _package, _selector, duration):
        return run(binary, CPU, duration, cwd=source, timeout=45)
    runtime.sample = sample
    case = {"package": PACKAGE, "profile": "default", "timed": list(NAMES)}
    result = {"route":host, "originalFormalGateRemains":True, "stockRetimed": False}
    with TemporaryDirectory(prefix="pr158-prepared-lookup.", dir=OUT.parent) as scratch:
        work = Path(scratch)
        arms = t["materialize"](work)
        tools = runtime.build_tools(go, arms["H"], work)
        binaries = application(runtime, go, work, arms)
        directory = OUT / "ordinary"
        directory.mkdir()
        expected, selector = t["expected"](tools, directory, case)
        processes = runtime.measure(arms, binaries, PACKAGE, selector, NAMES, directory)
        result["ordinary"] = t["qualification"](runtime, tools, arms["H"], directory, expected, case, processes)
        result["binding"] = {"A":CONFIG["A"], "H":CONFIG["H"], "toolchain":dict(zip(t["FIELDS"], actual)),
                             "programSHA256":sha((HERE / "prepared-lookup.go.txt").read_bytes())}
    result["privateScratchRemoved"] = not work.exists()
    require(route() == host and result["privateScratchRemoved"], "runner or cleanup differed")
    save(OUT / "status.json", result)
    gates = result["ordinary"]["gates"]
    require(all(gates[key] == 0 for key in t["CONTROLS"]), "same-arm native controls failed")
    require(gates["AH-1.forward"] == 0, "ordinary native timings confirmed a regression")


def main():
    host = route()
    if sys.argv[1:] == ["--probe"]:
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
            output.write(f"matched={str(host['matching']).lower()}\n")
        require(host["matching"], "exact Xeon 6975P-C slot unavailable")
        return
    require(not sys.argv[1:] and host["matching"], "unmatched native CPU")
    measure(host)


if __name__ == "__main__":
    main()
