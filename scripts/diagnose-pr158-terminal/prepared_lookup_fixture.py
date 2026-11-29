"""Compare stock and direct prepared lookup on the original hosted processor."""

from collections import Counter
from difflib import unified_diff
import io
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import sys
from tempfile import TemporaryDirectory
from uuid import UUID
from zipfile import ZipFile

HERE = Path(__file__).resolve().parent
p = runpy.run_path(str(HERE / "prepared_lookup.py"))
t, ROOT, CONFIG, run, require, git, sha, save = (p[key] for key in
    ("t", "ROOT", "CONFIG", "run", "require", "git", "sha", "save"))
CPU, PACKAGE, BRANCH, WORKFLOW = (p[key] for key in ("CPU", "PACKAGE", "BRANCH", "WORKFLOW"))
PARENT = "ada8ce5df91892d3bddb43d70bea946fe666fae7"
OUT = ROOT / ".tmp/pr158-prepared-fixture-evidence"
FIXTURE = f"{PACKAGE}/runtime_bench_test.go"
SOURCE = CONFIG["sourceSHA256"][FIXTURE]
PROFILE = "default"
NAME = "BenchmarkPreparedLookup"
LEAVES = tuple(f"{NAME}/fields={count}/{role}/before={before}-2"
               for count in (2, 16) for role in ("Record", "Payload", "missing") for before in ("true", "false"))
CONFIRMED = {(f"github.com/light-speak/luxo/{PACKAGE}/{leaf.removeprefix('Benchmark')}", "sec/op")
             for leaf in LEAVES if "before=false" in leaf and "/missing/" not in leaf}
CASE = {"package": PACKAGE, "profile": PROFILE, "inventory": LEAVES, "timed": LEAVES}
ORDINARY = (15291337242, 46213842373, 75493,
    "820f900fdbca71c2d84d66427d029eabc7ca7e0709556da7090b8be614f27faf")

INDENT = "\t" * 5
CHECK = (
    'if (m == nil) != (name == "missing") {',
    '\tb.Fatal("invalid lookup")',
    '}',
)
STOCK_LINES = (
    "lookup := (*Schema).LookupModel",
    "if before {",
    "\tlookup = lookupModelBeforePrebuild",
    "}",
    "b.ReportAllocs()",
    "for b.Loop() {",
    "\tm := lookup(s, name)",
    *("\t" + line for line in CHECK),
    "}",
)
DIRECT_LINES = (
    "b.ReportAllocs()",
    "if before {",
    "\tfor b.Loop() {",
    "\t\tm := lookupModelBeforePrebuild(s, name)",
    *("\t\t" + line for line in CHECK),
    "\t}",
    "\treturn",
    "}",
    "for b.Loop() {",
    "\tm := s.LookupModel(name)",
    *("\t" + line for line in CHECK),
    "}",
)


def lines_bytes(lines):
    return "".join(INDENT + line + "\n" for line in lines).encode()


def direct_fixture(raw):
    require(SOURCE["A"] == SOURCE["H"] == sha(raw), "unexpected stock lookup fixture")
    old, new = lines_bytes(STOCK_LINES), lines_bytes(DIRECT_LINES)
    require(raw.count(old) == 1, "stock lookup loop changed")
    return raw.replace(old, new, 1)


def route():
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REF") == BRANCH and
            os.environ.get("GITHUB_SHA") == head and git(ROOT, "show", "-s", "--format=%P", head) == PARENT,
            "unexpected hosted event")
    prefix = HERE.relative_to(ROOT).as_posix()
    script = Path(__file__).resolve().relative_to(ROOT).as_posix()
    helper = f"{prefix}/run.py"
    require(set(git(ROOT, "diff", "--no-renames", "--name-status", PARENT, head).splitlines()) ==
            {f"M\t{WORKFLOW}", f"M\t{helper}", f"A\t{script}"}, "unexpected diagnostic scope")
    for path in (WORKFLOW, script, helper, f"{prefix}/manifest.json", f"{prefix}/prepared_lookup.py"):
        require((ROOT/path).read_bytes() == run("git", "-C", ROOT, "show", f"{head}:{path}"),
                f"diagnostic checkout differs: {path}")
    cpu = t["cpu_model"](Path("/proc/cpuinfo").read_text())
    boot = str(UUID(Path("/proc/sys/kernel/random/boot_id").read_text().strip()))
    host = {"cpu": cpu, "matching": cpu == CPU, "bootID": boot, "head": head,
            "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]}
    OUT.mkdir(parents=True, exist_ok=True)
    receipt = OUT / "route.json"
    if receipt.exists():
        require(json.loads(receipt.read_bytes()) == host, "runner changed after processor probe")
    else:
        save(receipt, host)
    if host["matching"]:
        require(run("uname", "-sm").strip() == b"Linux x86_64" and run("getconf", "_NPROCESSORS_ONLN").strip() == b"4"
                and 'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines(), "unexpected native runner")
    return host


def ordinary_history():
    aid, historical_run, size, digest = ORDINARY
    endpoint = f"repos/light-speak/luxo/actions/artifacts/{aid}"
    meta = json.loads(run("gh", "api", endpoint))
    data = run("gh", "api", endpoint + "/zip")
    require(meta["id"] == aid and not meta["expired"] and meta["workflow_run"]["id"] == historical_run and
            meta["workflow_run"]["head_sha"] == PARENT and meta["digest"] == f"sha256:{digest}" and
            len(data) == meta["size_in_bytes"] == size and sha(data) == digest,
            "ordinary timing evidence differs")
    with ZipFile(io.BytesIO(data)) as archive:
        require(len(archive.namelist()) == len(set(archive.namelist())) and archive.testzip() is None,
                "ordinary witness archive is corrupt")
        status = json.loads(archive.read("status.json"))
        gates = status["ordinary"]["gates"]
        require(status["route"]["cpu"] == CPU and status["ordinary"]["processes"] == 120 and
                status["binding"]["A"] == CONFIG["A"] and status["binding"]["H"] == CONFIG["H"] and
                gates.keys() == t["CONTROLS"] | {"AH-1.forward"} and not any(gates.values()) and
                not archive.read("ordinary/AH-confirmation-targets.tsv") and status["originalFormalGateRemains"],
                "ordinary timing witness is incomplete")
        return {"artifact": meta, "status": status}


def check_code(hot, mode):
    prefix = f"TEXT github.com/light-speak/luxo/{PACKAGE}.{NAME}.func1(SB)"
    candidates = [block for block in re.split(r"(?m)(?=^TEXT )", hot) if block.startswith(prefix)]
    require(len(candidates) == 1, "timed closure missing or duplicated")
    body = candidates[0]
    calls = re.findall(r"(?m)\bCALL\s+([^\s]+)\s*$", body)
    indirect = any(not call.endswith("(SB)") for call in calls)
    loop = any(call == "testing.(*B).loopSlowPath(SB)" for call in calls)
    lookup = f"github.com/light-speak/luxo/{PACKAGE}.(*Schema).LookupModel(SB)"
    legacy = f"github.com/light-speak/luxo/{PACKAGE}."
    map_calls = re.findall(r"(?m)^\s*runtime\.go:\d+[^\n]*\bCALL runtime\.mapaccess1_faststr\(SB\)", body)
    legacy_calls = any(call in (legacy + "lookupModelBeforePrebuild(SB)", legacy + "typeModelBeforePrebuild(SB)") for call in calls)
    prepared = lookup in calls or len(map_calls) == 2
    require(loop and (indirect and not prepared and not legacy_calls if mode == "stock"
                      else not indirect and prepared and legacy_calls), f"unexpected {mode} timed lookup code")
    return {"indirect": indirect, "preparedDirectCall": lookup in calls, "preparedInlinedMapCalls": len(map_calls),
            "legacyImplementationCall": legacy_calls, "loop": loop}


def inspect_elf(destination, mode):
    require(json.loads((destination / "pkg-lux-schema.overlay.json").read_bytes()) == {}, "formal default profile changed")
    summary = check_code((destination / "hot.txt").read_text(), mode)
    save(destination / "call-path.json", summary)


def apply_fixture(arms):
    projected = {}
    for side, archive in arms.items():
        file = archive / FIXTURE
        stock = file.read_bytes()
        direct = direct_fixture(stock)
        projected[side] = sha(direct)
        file.write_bytes(direct)
        for name, hashes in CONFIG["sourceSHA256"].items():
            if name != FIXTURE:
                require(sha((archive / name).read_bytes()) == hashes[side], f"{side} linked source changed: {name}")
    require(len(set(projected.values())) == 1, "asymmetric source projection")
    (OUT / "fixture.patch").write_text("".join(unified_diff(stock.decode().splitlines(keepends=True),
        direct.decode().splitlines(keepends=True), fromfile=f"a/{FIXTURE}", tofile=f"b/{FIXTURE}")))
    return projected


def ready(result):
    stock, direct = result["stock"], result["direct"]
    for mode in (stock, direct):
        require(all(mode["gates"][key] == 0 for key in t["CONTROLS"]), "unstable same-arm controls")
    require({tuple(x) for x in stock["confirmed"]} == CONFIRMED and stock["gates"]["AH-1.forward"] == 1,
            "stock phase did not independently reproduce the four required regressions")
    require(direct["gates"]["AH-1.forward"] == 0 and not direct["confirmed"], "direct fixture still has an open result")
    require(result["directGroupTargets"] == [[], []], "direct fixture has a separately flagged sample group")


def confirmation_targets(tools, scope):
    targets = []
    for group in (1, 2):
        raw = run(tools/"benchgate", "--confirmation-targets", scope/f"AH-{group}.forward.csv")
        (scope/f"group-{group}-targets.tsv").write_bytes(raw)
        targets.append(raw.decode().splitlines())
    return targets


def measure(host):
    require(t["file_sha"](t["MANIFEST"]) == t["MANIFEST_SHA"] and
            t["file_sha"](t["CAPTURE"]) == t["CAPTURE_SHA"], "changed compiler wrapper or source lock")
    go = shutil.which("go")
    require(go and git(t["HARNESS"], "rev-parse", "HEAD") == "5376367706e217b18a676dfe932004a0f5419a04",
            "wrong hosted toolchain or paired harness")
    values = run(go, "env", *t["FIELDS"]).decode().splitlines()
    t["validate_compiler"](values)
    runtime = t["runtime"](CPU)
    runtime.OUT = OUT
    runtime.CONFIG.update({"A": CONFIG["A"], "compileProfileSHA256": CONFIG["profileSHA256"]})
    history = p["authenticate"](runtime)
    require(set(history["stockInventory"]) == set(LEAVES) and Counter(history["stockInventory"]) == Counter(LEAVES),
            "all 12 stock lookup cases must be preserved")
    history["ordinary"] = ordinary_history()
    save(OUT / "history.json", history)
    result = {"route": host, "binding": {"A": CONFIG["A"], "H": CONFIG["H"], "stockSHA256": SOURCE,
              "toolchain": dict(zip(t["FIELDS"], values)), "goSHA256": t["file_sha"](Path(go))},
              "originalFormalGateRemains": True, "newerFloatCandidateMeasured": False}
    with TemporaryDirectory(prefix="pr158-prepared-fixture-", dir=OUT.parent) as directory:
        work = Path(directory)
        arms = t["materialize"](work)
        tools = t["setup_tools"](go, arms["H"], work, OUT)
        for mode in ("stock", "direct"):
            if mode == "direct":
                result["binding"]["directSHA256"] = apply_fixture(arms)
            scope = OUT / mode
            scope.mkdir()
            result[mode] = t["stock"](runtime, go, tools, arms, work, scope, CASE,
                                     lambda destination: inspect_elf(destination, mode))
            result[mode + "GroupTargets"] = confirmation_targets(tools, scope)
    result["privateScratchRemoved"] = not work.exists()
    require(route() == host and result["privateScratchRemoved"], "runner or cleanup differed")
    save(OUT / "status.json", result)
    ready(result)


def main():
    host = route()
    require(host["matching"], "exact Xeon 6975P-C slot unavailable")
    if sys.argv[1:] == ["--probe"]:
        return
    require(not sys.argv[1:], "unknown diagnostic command")
    measure(host)


if __name__ == "__main__":
    main()
