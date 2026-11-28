"""Attribute reproduced #83 regressions to linked request-log test code."""
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import sys
from tempfile import TemporaryDirectory

INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
OUT = ROOT / ".tmp/pr83-async-link-evidence"
PARENT = "55b54ce6aa3b34c9021f24a2113f31f0b87c578b"
REF = "refs/heads/diagnostics/pr83-async-link"
WORKFLOW = ".github/workflows/diagnose-pr83-async-link.yml"
MANIFEST = INPUT / "manifest.json"
MANIFEST_SHA = "f25c24311cd839c151457b152b93bc0b6b1d09213b247edca0ba7316b796c38d"
CONFIG = json.loads(MANIFEST.read_bytes())
SLOTS = set(range(1, 9))
BOOT = Path("/proc/sys/kernel/random/boot_id")
PROJECTED = "api-request-log"
REQUEST_LOG = "pkg/lux/api/request_log_async_test.go"
UNITS = {"sec/op", "B/op", "allocs/op"}

spec = importlib.util.spec_from_file_location("pr83_stock_profile", INPUT.parent / "diagnose-pr83-de73-native-layout/run.py")
stock = importlib.util.module_from_spec(spec)
spec.loader.exec_module(stock)
require, output, git, save, sha = stock.require, stock.output, stock.git, stock.save, stock.sha
stock.OUT, stock.CHECKOUT, stock.CONFIG = OUT, ROOT / ".tmp/pr83-async-link-inputs", CONFIG


def route():
    active, slot = git(ROOT, "rev-parse", "HEAD"), int(os.environ["SLOT"])
    require(slot in SLOTS and os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REF") == REF and
            os.environ.get("GITHUB_SHA") == active, "unexpected hosted event")
    paths = [WORKFLOW, *(str((INPUT / name).relative_to(ROOT)) for name in ("manifest.json", "run.py"))]
    require(git(ROOT, "show", "-s", "--format=%P", active) == PARENT and
            git(ROOT, "diff", "--name-status", PARENT, active).splitlines() == ["A\t" + name for name in sorted(paths)],
            "unexpected diagnostic parent or files")
    cpu, cases = stock.cpu_cases(Path("/proc/cpuinfo").read_text())
    if cases:
        require(output("uname", "-sm").strip() == b"Linux x86_64" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
                output("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "wrong native runner")
    receipt = {"slot": slot, "cpu": cpu, "cases": cases, "bootID": BOOT.read_text().strip(), "diagnostic": active}
    OUT.mkdir(parents=True, exist_ok=True)
    if (OUT / "route.json").exists():
        require(json.loads((OUT / "route.json").read_bytes()) == receipt, "runner changed after routing")
    else:
        save(OUT / "route.json", receipt)
    return receipt


def expected_overlay(source, role, case, mode):
    overlay = stock.expected_overlay(source, case["package"], case["profile"])
    if case["package"] == "pkg/lux/api":
        require(sha(source / REQUEST_LOG) == CONFIG["requestLogFixtureSHA256"][role], "wrong request-log test input")
        if mode == "projected" and role == "H":
            overlay[REQUEST_LOG] = CONFIG["requestLogFixtureSHA256"]["A"]
    return overlay


def compile_binary(runtime, go, tools, source, role, case, mode, work, evidence):
    if mode == "stock":
        expected_overlay(source, role, case, mode)
        return stock.compile_binary(runtime, go, tools, source, role, case, mode, work, evidence)
    package = case["package"]
    require(mode == "projected" and package == "pkg/lux/api", "unknown diagnostic compiler arm")
    evidence.mkdir(parents=True)
    binary_dir = work / ("binary-" + evidence.parent.parent.name + "-projected-" + role)
    binary_dir.mkdir()
    wrapper = work / "wrapper/go"
    env = dict(os.environ, PATH=str(wrapper.parent) + os.pathsep + os.environ["PATH"],
               LUXO_WITNESS_REAL_GO=go, LUXO_WITNESS_PROFILE_LOG=str(evidence),
               GOWORK=str(source / "go.work"), GOFLAGS="")
    operation = "compile-performance-baseline" if role == "A" else "compile-performance"
    runtime.call(tools / "benchrun", operation, source, binary_dir, package, PROJECTED, env=env)
    name = "pkg-lux-api-" + PROJECTED
    binary = binary_dir / (name + ".test")
    runtime.assert_overlay(evidence, name, expected_overlay(source, role, case, mode))
    inventory = CONFIG["inventory"][case["inventory"]]
    roots = sorted({name.split("/", 1)[0] for name in inventory})
    raw = runtime.sample(binary, source, package, "^(" + "|".join(roots) + ")$", "1x")
    (evidence / "inventory.raw").write_bytes(raw)
    runtime.inventory(raw, inventory, runtime.CONFIG["cpu"], package, one_iteration=True)
    runtime.inspect_binary(go, binary, evidence, case["hot"], work)
    return binary


def assert_same_baseline(directory):
    one, two = (json.loads((directory / mode / "A/elf.json").read_bytes()) for mode in ("stock", "projected"))
    require(tuple(one[name] for name in ("text", "rodata")) == tuple(two[name] for name in ("text", "rodata")),
            "unchanged baseline test bytes changed linked code or constants")


def modes_for(case):
    return ("stock", "projected") if case["package"] == "pkg/lux/api" else ("stock",)


def summarize_case(case, modes):
    require(tuple(sorted(modes)) == tuple(sorted(modes_for(case))), "missing native comparison arm")
    prefix = "github.com/light-speak/luxo/" + case["package"] + "/"
    allowed = {prefix + name.removeprefix("Benchmark") for name in case["timed"]}
    strict = {prefix + name.removeprefix("Benchmark") for name in case["confirmed"]}
    confirmations = {}
    for arm, result in modes.items():
        gates = result["gates"]
        entries = [tuple(entry) for entry in result["confirmed"]]
        require(result["processes"] == 120 and gates.keys() == stock.PAIRS | {"AH-1.forward"} and
                all(type(code) is int and code in (0, 1) for code in gates.values()) and
                bool(entries) == bool(gates["AH-1.forward"]) and len(set(entries)) == len(entries) and
                all(name in allowed and unit in UNITS for name, unit in entries), "invalid strict regression receipt")
        confirmations[arm] = [list(entry) for entry in entries]
    stock_names = {name for name, unit in confirmations["stock"] if unit == "sec/op"}
    projected_names = {name for name, unit in confirmations.get("projected", []) if unit == "sec/op"}
    result = {"controlsGreen": all(row["gates"][key] == 0 for row in modes.values() for key in stock.PAIRS),
              "stockRequired": sorted(strict), "stockReproduced": sorted(strict & stock_names), "confirmed": confirmations}
    if "projected" in modes:
        result["stockOnlyTiming"] = sorted((strict & stock_names) - projected_names)
        result["projectedOnlyTiming"] = sorted(projected_names - stock_names)
    return result


def run_case(runtime, go, tools, arms, key, work):
    case = CONFIG["case"][key]
    directory = OUT / key
    directory.mkdir()
    expected = stock.plan_route(tools, directory, case)
    require(sha(directory / "batch.tsv") == case["batchSHA256"], "official confirmation batch differs")
    binaries = {mode: {role: compile_binary(runtime, go, tools, source, role, case, mode, work, directory / mode / role)
                       for role, source in arms.items()} for mode in modes_for(case)}
    if "projected" in binaries:
        assert_same_baseline(directory)
    comparisons = {}
    for mode, count in stock.measure_modes(runtime, arms, binaries, case, directory).items():
        target = directory / mode
        verdicts = runtime.gate(tools, expected, arms["H"], target, case["package"], case["timed"])
        found = re.findall(r"^confirmed performance regression: (\S+) (\S+) ",
                           (target / "AH-1.forward.gate.txt").read_text(), re.M)
        comparisons[mode] = {"processes": count, "gates": verdicts, "confirmed": [list(item) for item in found]}
    return {"comparisons": comparisons, "outcome": summarize_case(case, comparisons)}


def summarize(directory, diagnostic):
    receipts = sorted(directory.glob("*/route.json"))
    require(len(receipts) == len(SLOTS), "missing hosted slot receipts")
    slots, boots, complete = set(), set(), set()
    accepted = {key: [] for key in CONFIG["case"]}
    for path in receipts:
        route = json.loads(path.read_bytes())
        slot, boot, cases = route["slot"], route["bootID"], route["cases"]
        require(slot in SLOTS - slots and boot and boot not in boots and route["diagnostic"] == diagnostic and
                cases == CONFIG["routes"].get(route["cpu"], []), "invalid hosted route")
        slots.add(slot)
        boots.add(boot)
        if not cases:
            require(not (path.parent / "status.json").exists(), "unmatched slot contains measurements")
            continue
        proof = json.loads((path.parent / "binding.json").read_bytes())
        body = json.loads((path.parent / "status.json").read_bytes())
        require(proof["input"] == CONFIG and proof["bootID"] == boot and body["route"] == route and
                body["scratchRemoved"] is True and set(body["results"]) == set(cases), "hosted evidence binding differs")
        for key, result in body["results"].items():
            outcome = summarize_case(CONFIG["case"][key], result["comparisons"])
            require(outcome == result["outcome"], "reported diagnostic outcome differs")
            if outcome["controlsGreen"]:
                complete.add(key)
            accepted[key].append({"slot": slot, **outcome})
    print(json.dumps(accepted, sort_keys=True))
    require(complete == set(CONFIG["case"]), "missing matched native case or clean controls")


def main():
    require(sha(MANIFEST) == MANIFEST_SHA and sha(stock.MANIFEST) == stock.MANIFEST_SHA, "diagnostic provenance changed")
    args = sys.argv[1:]
    if len(args) == 3 and args[0] == "--summarize":
        summarize(Path(args[1]), args[2])
        return
    host = route()
    if args == ["--probe"]:
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as log:
            log.write("matched=" + str(bool(host["cases"])).lower() + "\n")
        return
    require(not args and host["cases"], "not an original CPU")
    require(git(stock.HARNESS, "rev-parse", "HEAD") == stock.HARNESS_REVISION, "wrong native harness checkout")
    runtime = stock.native_harness(stock.HARNESS, host["cpu"])
    go = shutil.which("go")
    require(go, "Go not found")
    with TemporaryDirectory(prefix="pr83-async-link.", dir=OUT.parent) as temporary:
        work = Path(temporary)
        arms = stock.arm_sources(go, work)
        try:
            require(json.loads((OUT / "binding.json").read_bytes())["bootID"] == host["bootID"], "runner rebooted")
            tools = runtime.build_tools(go, arms["H"], work)
            results = {key: run_case(runtime, go, tools, arms, key, work) for key in host["cases"]}
            require(BOOT.read_text().strip() == host["bootID"], "sampled across boots")
        finally:
            for name in ("go.work", "go.work.sum"):
                (arms["A"] / name).unlink(missing_ok=True)
            (arms["A"] / ".tmp").rmdir()
    require(not work.exists(), "native diagnostic scratch remains")
    save(OUT / "status.json", {"route": host, "results": results, "scratchRemoved": True})


if __name__ == "__main__":
    main()
