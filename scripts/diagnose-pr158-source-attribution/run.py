"""Replay the original PR 158 benchmark leaves across exact source partitions."""

import argparse
from collections import Counter
import importlib.util
import itertools
import json
import os
from pathlib import Path
import shutil
import subprocess
from tempfile import TemporaryDirectory


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
WORK = ROOT / ".tmp/pr158-source-attribution"
OUT = WORK / "evidence"
INPUTS = WORK / "inputs"
REF = "refs/heads/diagnostics/pr158-source-attribution"
TERMINAL_SHA = "c611cb8fda2b40a770fbc8da6bc58c2a0400db34dc7e6a23b18b95ad6f38c91d"
CAPTURE_SHA = "b93cb28f2b092f63a07543a71cd39d46f3f28044d73f3547aaf16078c2d07db9"
MODES = {role: "compile-performance-baseline" for role in "AMP"} | {"H": "compile-performance"}
PAIRS = ("AA", "MM", "PP", "HH", "AM", "MP", "PH", "AH")
MANIFEST = json.loads((HERE / "manifest.json").read_bytes())
HTTP2 = MANIFEST["http2Direct"]


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


source = load("attribution_source", HERE / "materialize.py")
require, sha, git = source.require, source.sha, source.git


def save(path, item):
    path.write_text(json.dumps(item, indent=2, sort_keys=True) + "\n")


def check_manifest():
    routes = MANIFEST["routes"]
    groups = [group for groups in routes.values() for group in groups]
    require(MANIFEST["comparisons"] == list(PAIRS) and len(routes) == 5 and len(groups) == 19
            and sum(len(group["leaves"]) for group in groups) == 63, "Changed replay scope")
    for cpu, cases in routes.items():
        pairs = {(case["package"], case["profile"]) for case in cases}
        require(len(pairs) == len(cases), f"Duplicate profile in {cpu}")
        for case in cases:
            require(case["leaves"] and len(set(case["leaves"])) == len(case["leaves"]),
                    f"Invalid benchmark leaves in {cpu}")
    direct = HTTP2["group"]
    require(HTTP2["cpu"] in routes and HTTP2["slots"] == [6, 7, 8]
            and direct["package"] == "pkg/lux/h2transport" and direct["profile"] == "default"
            and len(set(direct["leaves"])) == 4, "Changed direct HTTP/2 measurement scope")


def slot_scope(slot):
    cpus = list(MANIFEST["routes"])
    if slot in HTTP2["slots"]:
        return HTTP2["cpu"], "http2-direct"
    require(1 <= slot <= len(cpus), "Unexpected CPU slot")
    return cpus[slot - 1], "original"


def bind_route():
    require(os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo"
            and os.environ.get("GITHUB_EVENT_NAME") == "push"
            and os.environ.get("GITHUB_REF") == REF
            and os.environ.get("RUNNER_ENVIRONMENT") == "github-hosted", "Wrong hosted diagnostic event")
    commit = git(ROOT, "rev-parse", "HEAD").decode().strip()
    require(commit == os.environ["GITHUB_SHA"], "Unexpected diagnostic revision")
    cpu_names = {line.split(":", 1)[1].strip() for line in Path("/proc/cpuinfo").read_text().splitlines()
                 if line.startswith("model name")}
    require(len(cpu_names) == 1, "Missing or mixed runner CPU")
    cpu = cpu_names.pop()
    slot = int(os.environ["SLOT"])
    target, scope = slot_scope(slot)
    receipt = {"commit": commit, "run": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
               "slot": slot, "cpu": cpu, "target": target, "matched": cpu == target, "scope": scope,
               "bootID": Path("/proc/sys/kernel/random/boot_id").read_text().strip(),
               "manifestSHA256": sha((HERE / "manifest.json").read_bytes())}
    if receipt["matched"]:
        require(subprocess.check_output(["uname", "-sm"]).strip() == b"Linux x86_64"
                and subprocess.check_output(["getconf", "_NPROCESSORS_ONLN"]).strip() == b"4"
                and 'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines(),
                "Unexpected Linux runner image")
    return receipt


def reference(terminal, harness, cpu):
    main = terminal / "scripts/diagnose-pr158-terminal/run.py"
    require(sha(main.read_bytes()) == TERMINAL_SHA, "Unexpected qualification helper")
    gate = load("attribution_gate", main)
    require(sha(gate.CAPTURE.read_bytes()) == CAPTURE_SHA, "Unexpected compiler capture")
    native = gate.runtime(cpu, harness)
    gate.CONFIG = {"profileSHA256": MANIFEST["compileProfileSHA256"], "A": {"commit": MANIFEST["base"]}}
    return gate, native


def schedule():
    for block, pair in itertools.product(range(1, 3), range(1, 11)):
        shift = (pair - 1) % len(PAIRS)
        order = PAIRS[shift:] + PAIRS[:shift]
        if block == 2:
            order = order[::-1]
        sides = (0, 1) if (block + pair) % 2 == 0 else (1, 0)
        for comparison, side in itertools.product(order, sides):
            yield block, pair, comparison, side, comparison[side]


def measure(native, out, arms, binaries, package, selector, leaves):
    with (out / "order.tsv").open("x", buffering=1) as order:
        order.write("process\tblock\tpair\tcomparison\tside\tarm\n")
        for count, (block, pair, comparison, side, role) in enumerate(schedule(), 1):
            label = ("left", "right")[side]
            order.write(f"{count}\t{block}\t{pair}\t{comparison}\t{label}\t{role}\n")
            raw = native.sample(binaries[role], arms[role], package, selector, "200ms")
            native.inventory(raw, leaves, native.CONFIG["cpu"], package)
            with (out / f"{comparison}-{block}.{label}.raw").open("ab") as sink:
                sink.write(raw)
    require(count == 320, "Incomplete native comparison matrix")
    return count


def adjudicate(gate, native, tools, head, out, plan, case, comparison):
    path = out / f"gate-{comparison}"
    path.mkdir()
    left, right = comparison
    original = {"AA": left * 2, "HH": right * 2, "AH": comparison}
    trees = {stage["name"]: stage["tree"] for stage in MANIFEST["sourceArms"]}
    gate.CONFIG["A"]["commit"] = MANIFEST["base"] if comparison == "AH" else trees[left]
    try:
        for alias, pair in original.items():
            for block, side in itertools.product((1, 2), ("left", "right")):
                name = f"-{block}.{side}.raw"
                os.link(out / (pair + name), path / (alias + name))
        result = gate.qualification(native, tools, head, path, plan, case, 120)
    finally:
        for link in path.glob("[AH][AH]-[12].*.raw"):
            link.unlink()
    controls = [status for key, status in result["gates"].items() if key.startswith(("AA-", "HH-"))]
    require(len(controls) == 8, "Missing same-binary controls")
    return result | {"controlsPassed": not any(controls), "actualGroups": original}


def build(gate, native, tools, go, work, out, arms, group, selector, platform=None):
    package, profile, leaves = (group[key] for key in ("package", "profile", "leaves"))
    built = {}
    stem = package.replace("/", "-") + ("-" + profile if profile != "default" else "")
    for role, arm in arms.items():
        evidence, binaries = out / role, work / role
        evidence.mkdir()
        binaries.mkdir()
        env = os.environ | {"PATH": str(work.parent / "wrapper") + os.pathsep + os.environ["PATH"],
                            "LUXO_WITNESS_REAL_GO": go, "LUXO_WITNESS_PROFILE_LOG": str(evidence)}
        gate.run(tools / "benchrun", MODES[role], arm, binaries, package, profile, env=env)
        binary = binaries / (stem + ".test")
        built[role] = binary
        raw = native.sample(binary, arm, package, selector, "1x")
        if platform is None:
            native.inventory(raw, leaves, native.CONFIG["cpu"], package, one_iteration=True)
        else:
            native.inventory(raw, leaves, cpu_header(raw), package, platform=platform, one_iteration=True)
        (evidence / "inventory.raw").write_bytes(raw)
        (evidence / "buildinfo.txt").write_bytes(gate.run(go, "version", "-m", binary))
        (evidence / "buildid.txt").write_bytes(gate.run(go, "tool", "buildid", binary))
        save(evidence / "binary.json", {"mode": MODES[role], "sha256": gate.file_sha(binary)})

    overlays = [(out / role / (stem + ".overlay.json")).read_bytes() for role in "AMP"]
    require(overlays[0] == overlays[1] == overlays[2], "Intermediate fixture overlay changed")
    return built


def cpu_header(raw):
    headers = [line.removeprefix(b"cpu: ").rstrip() for line in raw.splitlines() if line.startswith(b"cpu: ")]
    require(len(headers) == 1, "Expected one compiler smoke-test CPU header")
    return headers[0].decode()


def run_group(gate, native, tools, go, work, out, arms, group, platform=None):
    plan, selector = gate.expected(tools, out, group | {"timed": group["leaves"]})
    require(selector == group["selector"], "Confirmed selector differs from the original leaves")
    package, leaves = group["package"], group["leaves"]
    with TemporaryDirectory(prefix="binaries-", dir=work) as scratch:
        built = build(gate, native, tools, go, Path(scratch), out, arms, group, selector, platform)
        if platform is not None:
            return {"profilesBuilt": len(built), "nativeTimingPerformed": False}
        count = measure(native, out, arms, built, package, selector, leaves)
    result = {pair: adjudicate(gate, native, tools, arms["H"], out, plan,
                              {"package": package, "timed": leaves}, pair) for pair in PAIRS[4:]}
    return {"processes": count, "comparisons": result, "nativeTimingPerformed": True}


def execute(terminal, harness, base_repo, head_repo, evidence, cpu, *, scope="original", smoke=None):
    gate, native = reference(terminal, harness, cpu)
    go = shutil.which("go")
    require(go is not None, "Go compiler not found")
    observed = gate.run(go, "env", *gate.FIELDS).decode().splitlines()
    if smoke is None:
        gate.validate_compiler(observed)
    else:
        require(observed[0] == "go1.27.4", "Wrong smoke-test toolchain")
    evidence.mkdir(parents=True, exist_ok=True)
    require(scope in ("original", "http2-direct"), "Unexpected benchmark scope")
    direct = scope == "http2-direct"
    require(not direct or cpu == HTTP2["cpu"], "Wrong CPU for direct HTTP/2 measurements")
    entries = [HTTP2["group"]] if direct else MANIFEST["routes"][cpu]
    if smoke is not None:
        require(0 <= smoke < len(entries), "Smoke-test group is out of range")
        entries = entries[smoke:smoke + 1]
    results = []
    with TemporaryDirectory(prefix="source-attribution-", dir=evidence.parent) as scratch:
        work = Path(scratch)
        arms = source.materialize(base_repo, head_repo, work, MANIFEST)
        if direct:
            for role, arm in arms.items():
                for name, digest in HTTP2["fixtureSHA256"].items():
                    require(sha((arm / name).read_bytes()) == digest, f"{role} HTTP/2 fixture differs: {name}")
        tools = gate.setup_tools(go, arms["H"], work, evidence)
        for arm in arms.values():
            (arm / ".tmp").mkdir()
            gate.run("sh", arm / "scripts/setup-modules.sh", arm, cwd=arm)
        for index, group in enumerate(entries, 1):
            out = evidence / f"group-{index}"
            out.mkdir()
            platform = tuple(value.encode() for value in observed[3:5]) if smoke is not None else None
            entry = run_group(gate, native, tools, go, work, out, arms, group, platform)
            results.append(group | entry)
            print(f"{cpu}: {group['package']} | {group['profile']} completed", flush=True)
    controls_passed = None if smoke is not None else all(
        result["controlsPassed"] for group in results for result in group["comparisons"].values()
    )
    save(evidence / "run.json", {"cpu": cpu, "scope": scope, "toolchain": dict(zip(gate.FIELDS, observed)), "groups": results,
                                 "originalRun": MANIFEST["formalRun"], "originalAttempt": MANIFEST["attempt"],
                                 "sourceArms": MANIFEST["sourceArms"], "formalGateWaived": False,
                                 "sameBinaryControlsPassed": controls_passed})
    require(controls_passed is not False, "A same-binary control failed; timings need a clean rerun")


def validate_schedule():
    rows = list(schedule())
    require(len(rows) == 320, "Wrong number of processes in the schedule")
    counts = Counter((block, comparison, side) for block, _, comparison, side, _ in rows)
    require(set(counts.values()) == {10} and len(counts) == 32, "Missing same-machine comparison cells")
    for first, second in zip(rows[::2], rows[1::2]):
        require(first[:3] == second[:3] and first[3] != second[3] and
                first[4] == first[2][first[3]] and second[4] == second[2][second[3]],
                "Unpaired measurements in schedule")
    first_side = {(block, pair, contrast): side for block, pair, contrast, side, _ in rows[::2]}
    require(all(first_side[3 - block, pair, contrast] == 1 - side
                for (block, pair, contrast), side in first_side.items()), "Pairs lack reversed starting sides")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--probe", action="store_true")
    parser.add_argument("--preflight", action="store_true")
    parser.add_argument("--smoke", type=int, help="Build and enumerate one zero-indexed profile without timing")
    parser.add_argument("--smoke-http2", action="store_true", help="Select the direct HTTP/2 smoke profile")
    parser.add_argument("--reference", type=Path, default=INPUTS / "reference")
    parser.add_argument("--harness", type=Path, default=INPUTS / "harness/scripts/diagnose-pr83-amd")
    parser.add_argument("--base-repo", type=Path, default=INPUTS / "A")
    parser.add_argument("--head-repo", type=Path, default=INPUTS / "H")
    parser.add_argument("--evidence", type=Path, default=OUT)
    parser.add_argument("--cpu", choices=MANIFEST["routes"])
    args = parser.parse_args()
    check_manifest()
    validate_schedule()
    if args.preflight:
        print("Five pinned CPU routes and the 320-process schedule validated")
        return
    if args.smoke is not None:
        require(args.cpu is not None, "Expected a CPU route for selecting a smoke-test profile")
        scope = "http2-direct" if args.smoke_http2 else "original"
        execute(args.reference, args.harness, args.base_repo, args.head_repo, args.evidence, args.cpu,
                scope=scope, smoke=args.smoke)
        return
    require(not args.smoke_http2, "Direct smoke mode requires --smoke")
    route = bind_route()
    OUT.mkdir(parents=True, exist_ok=True)
    if args.probe:
        save(OUT / "route.json", route)
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as output:
            output.write(f"matched={str(route['matched']).lower()}\n")
        print(f"Slot {route['slot']}: {route['cpu']} (target {route['target']}, scope {route['scope']})")
        return
    require(route["matched"] and route == json.loads((OUT / "route.json").read_bytes()), "Runner changed after routing")
    execute(args.reference, args.harness, args.base_repo, args.head_repo, args.evidence, route["cpu"], scope=route["scope"])


if __name__ == "__main__":
    main()
