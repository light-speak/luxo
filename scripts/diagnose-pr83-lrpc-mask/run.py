#!/usr/bin/env python3
"""Qualify the empty-mask encoder change on the original stock 8573C path."""
import base64
from collections import Counter
from hashlib import sha256
import importlib.util
import io
from itertools import product
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tarfile
from tempfile import TemporaryDirectory

INPUT = Path(__file__).resolve().parent
ROOT = INPUT.parents[1]
OUT = ROOT / ".tmp/pr83-lrpc-mask-evidence"
PARENT = "55b54ce6aa3b34c9021f24a2113f31f0b87c578b"
REF = "refs/heads/diagnostics/pr83-lrpc-empty-mask"
CPU = "INTEL(R) XEON(R) PLATINUM 8573C"
SLOTS = set(range(1, 7))
PACKAGE = "pkg/lux/rpc"
PRODUCTION = PACKAGE + "/request_encode.go"
PATCH_SHA = "f71562bbfda58b7a4771b03666b560d0e1b84714d51e20d9ac98d4389dec00cc"
CANDIDATE = "9b90b967ec9349a506a4c28fe636fcf0889a8e21"
FIXTURE = INPUT / "mask_control_test.go.txt"
FIXTURE_SHA = "c9642128ffa612b8fc107ab1230b6ebd5a04e85b9d3f5c6608c92201530a44f0"
PAIRS = ("AA", "HH", "CC", "AH", "AC", "HC")
MODES = ("stock", "mask")
KNOWN = {"github.com/light-speak/luxo/" + PACKAGE + "/LRPCDirectRequest/0/" + leaf + "-2"
         for leaf in ("plain-after", "traced-after")}
BOOT_ID = Path("/proc/sys/kernel/random/boot_id")

spec = importlib.util.spec_from_file_location(
    "pr83_stock_layout", INPUT.parent / "diagnose-pr83-de73-native-layout/run.py"
)
stock = importlib.util.module_from_spec(spec)
spec.loader.exec_module(stock)
stock.OUT = OUT
require, output, git, save, sha = stock.require, stock.output, stock.git, stock.save, stock.sha


def route():
    active = git(ROOT, "rev-parse", "HEAD")
    slot = int(os.environ["SLOT"])
    require(slot in SLOTS and os.environ.get("RUNNER_KIND") == "github-hosted" and
            os.environ.get("GITHUB_REPOSITORY") == "light-speak/luxo" and
            os.environ.get("GITHUB_EVENT_NAME") == "push" and os.environ.get("GITHUB_REF") == REF and
            os.environ.get("GITHUB_SHA") == active, "unexpected diagnostic event")
    paths = [".github/workflows/diagnose-pr83-lrpc-mask.yml",
             *(str((INPUT / name).relative_to(ROOT)) for name in (FIXTURE.name, "production.patch.b64", "run.py"))]
    require(git(ROOT, "show", "-s", "--format=%P", active) == PARENT and
            git(ROOT, "diff", "--name-status", PARENT, active).splitlines() ==
            ["A\t" + name for name in sorted(paths)], "unexpected diagnostic parent or files")
    cpu, _ = stock.cpu_cases(Path("/proc/cpuinfo").read_text())
    matched = cpu == CPU
    if matched:
        require(output("uname", "-sm").strip() == b"Linux x86_64" and
                'VERSION_ID="24.04"' in Path("/etc/os-release").read_text().splitlines() and
                output("getconf", "_NPROCESSORS_ONLN").strip() == b"4", "wrong native runner")
    receipt = {"slot": slot, "cpu": cpu, "matched": matched, "bootID": BOOT_ID.read_text().strip(),
               "diagnostic": active}
    OUT.mkdir(parents=True, exist_ok=True)
    if (OUT / "route.json").exists():
        require(json.loads((OUT / "route.json").read_bytes()) == receipt, "runner changed after routing")
    else:
        save(OUT / "route.json", receipt)
    return receipt


def append_candidate(arms, work):
    patch = base64.b64decode(b"".join((INPUT / "production.patch.b64").read_bytes().split()), validate=True)
    require(sha256(patch).hexdigest() == PATCH_SHA, "unexpected candidate patch")
    head, objects, source = stock.CHECKOUT / "H", work / "objects", work / "source-C"
    objects.mkdir()
    source.mkdir()
    env = dict(os.environ, GIT_INDEX_FILE=str(work / "candidate.index"), GIT_OBJECT_DIRECTORY=str(objects),
               GIT_ALTERNATE_OBJECT_DIRECTORIES=str(head / ".git/objects"))

    def project(*args, **kwargs):
        return subprocess.check_output(["git", "--no-replace-objects", "-C", head, *args], env=env, **kwargs)

    project("read-tree", "HEAD")
    project("apply", "--cached", "--whitespace=error-all", "-", input=patch)
    require(project("write-tree").strip().decode() == CANDIDATE and
            project("diff", "--cached", "--name-status", "HEAD").decode().splitlines() == ["M\t" + PRODUCTION],
            "candidate tree or production delta differs")
    with tarfile.open(fileobj=io.BytesIO(project("archive", CANDIDATE))) as archive:
        archive.extractall(source, filter="data")
    (source / ".tmp").mkdir()
    output("sh", arms["H"] / "scripts/setup-modules.sh", source)
    require((source / "go.work").read_bytes() == (arms["H"] / "go.work").read_bytes(), "candidate workspace differs")
    arms["C"] = source
    save(OUT / "candidate.json", {"base": stock.CONFIG["H"], "tree": CANDIDATE, "patchSHA256": PATCH_SHA,
                                 "production": PRODUCTION, "maskFixtureSHA256": FIXTURE_SHA})


def cases():
    root = stock.CONFIG["case"]["rpc-direct"]
    direct = stock.CONFIG["inventory"]["rpc-direct"]
    prepared = [f"BenchmarkLRPCPreparedFrame/{size}/{leaf}-2"
                for size, leaf in product((0, 128, 4096, 65536), ("before", "after"))]
    owned = [f"BenchmarkLRPCOwnedRequest/{size}/{leaf}-2"
             for size, leaf in product((0, 128, 4096, 65536), ("before", "owned"))]
    masks = [f"BenchmarkLRPCNonemptyMask/{size}/{leaf}-2"
             for size, leaf in product((1, 127, 128), ("plain", "traced"))]
    inventory = {"stock": direct + prepared + owned, "mask": masks}
    require({mode: len(set(names)) for mode, names in inventory.items()} == {"stock": 32, "mask": 6},
            "invalid 1x inventory")
    stock.CONFIG["inventory"].update(inventory)
    hot = root["hot"] + r"|BenchmarkLRPCNonemptyMask|/rpc\.callRequest\.prepare"
    mask_selector = "|".join("/".join(f"^{part}$" for part in name[:-2].split("/")) for name in sorted(masks))
    return {"stock": {**root, "inventory": "stock", "hot": hot},
            "mask": {**root, "inventory": "mask", "hot": hot, "timed": masks, "selector": mask_selector}}


def build(runtime, go, tools, work, arms, profiles):
    binaries = {}
    for mode in MODES:
        binaries[mode] = {}
        for role, source in arms.items():
            if mode == "mask":
                fixture = source / PACKAGE / "mask_control_witness_test.go"
                require(not fixture.exists(), "unexpected mask witness already in arm")
                shutil.copyfile(FIXTURE, fixture)
            try:
                binary = stock.compile_binary(
                    runtime, go, tools, source, role, profiles[mode], mode, work, OUT / mode / role
                )
                binaries[mode][role] = binary
                if mode == "mask":
                    result = output(binary, "-test.run=^TestLRPCWitnessMaskWire$", "-test.v", cwd=source / PACKAGE)
                    require(all(f"--- PASS: TestLRPCWitnessMaskWire/{size} ".encode() in result
                                for size in (0, 1, 127, 128)), "missing wire equivalence result")
                    (OUT / mode / role / "wire.txt").write_bytes(result)
            finally:
                if mode == "mask":
                    fixture.unlink()
    return binaries


def measure(runtime, arms, binaries, profiles):
    counts = Counter()
    with (OUT / "order.tsv").open("x", buffering=1) as order:
        order.write("process\tblock\tpair\tcomparison\tmode\tside\tarm\n")
        for block, pair in product((1, 2), range(1, 11)):
            offset = (block + pair) % len(PAIRS)
            sides = (0, 1) if (block + pair) % 2 else (1, 0)
            modes = MODES if (block + pair) % 2 else MODES[::-1]
            for comparison, mode, side in product(PAIRS[offset:] + PAIRS[:offset], modes, sides):
                arm, label = comparison[side], ("left", "right")[side]
                entry = (sum(counts.values()) + 1, block, pair, comparison, mode, label, arm)
                order.write("\t".join(map(str, entry)) + "\n")
                profile = profiles[mode]
                sample = runtime.sample(binaries[mode][arm], arms[arm], PACKAGE, profile["selector"], "200ms")
                runtime.inventory(sample, profile["timed"], CPU, PACKAGE)
                with (OUT / mode / f"{comparison}-{block}.{label}.raw").open("ab") as sink:
                    sink.write(sample)
                counts[mode] += 1
    require(counts == dict.fromkeys(MODES, 240), "incomplete sample schedule")


def evaluate(runtime, tools, mode, profile, expected):
    directory = OUT / mode
    verdicts = {}
    for comparison in PAIRS:
        same = comparison[0] == comparison[1]
        reports = []
        for block in (1, 2):
            pair = directory / f"{comparison}-{block}"
            halves = [Path(f"{pair}.{side}.txt") for side in ("left", "right")]
            for half in halves:
                raw = half.with_suffix(".raw")
                runtime.inventory(raw.read_bytes(), profile["timed"], CPU, PACKAGE, repeats=10)
                output(tools / "benchplan", "--normalize", raw, half)
            output(tools / "benchplan", "--verify", expected, *halves)
            for direction in (("forward", "reverse") if same else ("forward",)):
                report = Path(f"{pair}.{direction}.csv")
                selected = halves if direction == "forward" else halves[::-1]
                with report.open("xb") as table, report.with_suffix(".warnings").open("xb") as warnings:
                    subprocess.run([tools / "benchstat", "-alpha", "0.01", "-filter", ".unit:(sec/op OR B/op OR allocs/op)",
                                    "-format", "csv", f"base={selected[0]}", f"head={selected[1]}"],
                                   stdout=table, stderr=warnings, check=True)
                reports.append(report)
        groups = [[report] for report in reports] if same else [reports]
        exits, confirmed = [], []
        for group in groups:
            result = subprocess.run([tools / "benchgate", *group], stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
            report = result.stdout.decode()
            group[0].with_suffix(".gate.txt").write_text(report)
            require((result.returncode == 0 and report.startswith("performance gate passed:")) or
                    (result.returncode == 1 and runtime.rejected_gate(report, "AA" if same else "AH")),
                    f"invalid {mode} {comparison} strict gate transcript")
            exits.append(result.returncode)
            confirmed.extend(re.findall(r"^confirmed performance regression: (\S+) (\S+) ", report, re.M))
        verdicts[comparison] = {"exits": exits, "confirmed": [list(item) for item in confirmed]}
    return verdicts


def qualify(verdicts):
    require(set(verdicts) == set(MODES), "mode receipts missing")
    for mode, pairs in verdicts.items():
        require(set(pairs) == set(PAIRS), "comparison receipts missing")
        for arm in ("AA", "HH", "CC"):
            require(pairs[arm] == {"exits": [0, 0, 0, 0], "confirmed": []}, f"unstable {mode} {arm} controls")
        for arm in ("AC", "HC"):
            require(pairs[arm] == {"exits": [0], "confirmed": []}, f"{mode} {arm} candidate regresses")
        ah = pairs["AH"]
        allowed = KNOWN if mode == "stock" else {
            f"github.com/light-speak/luxo/{PACKAGE}/LRPCNonemptyMask/{size}/{leaf}-2"
            for size, leaf in product((1, 127, 128), ("plain", "traced"))
        }
        observed = [tuple(row) for row in ah["confirmed"]]
        require(ah["exits"] == [int(bool(observed))] and len(set(observed)) == len(observed) and
                all(name in allowed and unit == "sec/op" for name, unit in observed),
                f"{mode} stock A/H contains an unrecognized regression")
    return {name for name, _ in verdicts["stock"]["AH"]["confirmed"]} == KNOWN


def summarize(directory, diagnostic):
    routes = sorted(directory.glob("*/route.json"))
    require(len(routes) == len(SLOTS), "missing hosted slot receipts")
    slots, matched = set(), []
    for path in routes:
        route = json.loads(path.read_bytes())
        slot = route["slot"]
        require(slot in SLOTS - slots and route["diagnostic"] == diagnostic and
                route["matched"] == (route["cpu"] == CPU), "invalid hosted slot")
        slots.add(slot)
        if route["matched"]:
            receipt = json.loads((path.parent / "status.json").read_bytes())
            require(receipt["route"] == route and receipt["processes"] == 480 and
                    receipt["candidateTree"] == CANDIDATE, "mismatched measurement receipt")
            matched.append({"slot": slot, "bootID": route["bootID"], "originalTimingReproduced": qualify(receipt["gates"])})
    require(matched, "no Xeon 8573C runner matched")
    print(json.dumps(matched, sort_keys=True))


def main():
    require(sha(stock.MANIFEST) == stock.MANIFEST_SHA and sha(FIXTURE) == FIXTURE_SHA, "diagnostic fixture changed")
    args = sys.argv[1:]
    if len(args) == 3 and args[0] == "--summarize":
        summarize(Path(args[1]), args[2])
        return
    host = route()
    if args == ["--probe"]:
        with Path(os.environ["GITHUB_OUTPUT"]).open("a") as receipt:
            receipt.write("matched=" + str(host["matched"]).lower() + "\n")
        return
    require(not args and host["matched"], "not the original CPU")
    require(git(stock.HARNESS, "rev-parse", "HEAD") == stock.HARNESS_REVISION, "wrong native harness checkout")
    runtime = stock.native_harness(stock.HARNESS, CPU)
    go = shutil.which("go")
    require(go, "Go not found")
    profiles = cases()
    with TemporaryDirectory(prefix="pr83-lrpc-mask.", dir=OUT.parent) as folder:
        work = Path(folder)
        arms = stock.arm_sources(go, work)
        try:
            require(json.loads((OUT / "binding.json").read_bytes())["bootID"] == host["bootID"], "runner rebooted")
            append_candidate(arms, work)
            tools = runtime.build_tools(go, arms["H"], work)
            for mode in MODES:
                (OUT / mode).mkdir()
            expected = {mode: stock.plan_route(tools, OUT / mode, profiles[mode]) for mode in MODES}
            binaries = build(runtime, go, tools, work, arms, profiles)
            measure(runtime, arms, binaries, profiles)
            gates = {mode: evaluate(runtime, tools, mode, profiles[mode], expected[mode]) for mode in MODES}
            require(BOOT_ID.read_text().strip() == host["bootID"], "sampled across boots")
            save(OUT / "status.json", {"route": host, "candidateTree": CANDIDATE, "processes": 480, "gates": gates})
            qualify(gates)
        finally:
            for name in ("go.work", "go.work.sum"):
                (arms["A"] / name).unlink(missing_ok=True)
            (arms["A"] / ".tmp").rmdir()


if __name__ == "__main__":
    main()
