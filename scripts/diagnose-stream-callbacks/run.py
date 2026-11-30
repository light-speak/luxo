"""Measure exact stream callback changes with the pinned paired qualification driver."""

from decimal import Decimal
from gzip import decompress
from hashlib import sha256
import inspect
import json
from math import isfinite
import os
from pathlib import Path
import re
import runpy
import subprocess


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = "stream-callbacks-perf"
BASE = "6080c8b4fc2ba35fcf4e1a66f88bb0d947dde00d"
DRIVER = "dccb1fcde360b6b0f5d06445517c7fcb0315fb9b"
DRIVER_SHA = "e1205213b37dbf2b8b3a95bc104f56e5100daf4959536860305398d1f4a906eb"
MANIFEST_SHA = "a4de4c215e958da8c9736ee60ded337ee64fb691240989a5a3e68cfb11843fe1"
PATCH = "stream-callbacks.patch.gz"
UNITS = ("ns/op", "B/op", "allocs/op")
NUMBER = r'-?[0-9]+(?:\.[0-9]+)?(?:e[+-][0-9]+)?'
WARNING = re.compile(
    r'unconfirmed performance variation: (\S+) (sec/op|B/op|allocs/op) (\+[0-9]+(?:\.[0-9]+)?%|\?) '
    rf'\(base=({NUMBER}) head=({NUMBER}) delta=\+({NUMBER})\)'
)


def successful_gate_report(transcript, gate, case):
    lines = transcript.splitlines()
    grouped = gate == 'AH-1.forward'
    suffix = (' confirmed across two sample groups' if grouped
              else '; primary sample group clean without confirmation')
    count = len(case['leaves'])
    footer = f'performance gate passed: {count} time and {count*2} allocation comparisons{suffix}'
    if not transcript.endswith('\n') or not lines or lines[-1] != footer:
        return False
    warnings = lines[:-1]
    if not grouped:
        return not warnings
    if warnings != sorted(warnings):
        return False
    prefix = f"github.com/light-speak/luxo/{case['package']}/"
    leaves = {prefix + name.removeprefix('Benchmark') for name in case['leaves']}
    seen = set()
    for line in warnings:
        match = WARNING.fullmatch(line)
        if not match:
            return False
        leaf, unit, change, before, after, delta = match.groups()
        base, head, amount = map(float, (before, after, delta))
        if (leaf not in leaves or (leaf, unit) in seen
                or not all(map(isfinite, (base, head, amount)))
                or not 0 <= base < head or head - base != amount
                or (change == '?' and base != 0)):
            return False
        seen.add((leaf, unit))
    return True



def require(condition, reason):
    if not condition:
        raise RuntimeError(reason)


def digest(data):
    return sha256(data).hexdigest()


def load_manifest():
    raw = (HERE / "manifest.json").read_bytes()
    require(digest(raw) == MANIFEST_SHA, "changed stream manifest")
    recipe = json.loads(raw)
    require(recipe["base"]["revision"] == BASE, "unexpected baseline")
    return recipe


def metric_row(row, name, iterations=None):
    expected, count, *fields = row.decode().split()
    require(expected == name and (int(count) == iterations if iterations else int(count) > 0),
            "wrong benchmark row or iteration count")
    values = {unit: Decimal(value) for value, unit in zip(fields[::2], fields[1::2])}
    require(set(UNITS) <= values.keys() and len(values) * 2 == len(fields)
            and all(value.is_finite() and value >= 0 for value in values.values()), "invalid benchmark metrics")
    return [values[unit] for unit in UNITS]


def report_pairs(pairs):
    require(len(pairs) == 10, "expected ten exact pairs")
    return {
        "pairCandidateMinusBase": [dict(zip(UNITS, map(str, pair))) for pair in pairs],
        "maximumPositivePair": {unit: str(max(0, *(pair[i] for pair in pairs))) for i, unit in enumerate(UNITS)},
    }


def warm_costs(read, leaves):
    reports = {}
    for name in leaves:
        reports[name] = []
        for block in (1, 2):
            sides = []
            for side in ("left", "right"):
                raw = read(f"samples/AH-{block}.{side}.raw").splitlines()
                sides.append([metric_row(row, name) for row in raw if row.split(maxsplit=1)[:1] == [name.encode()]])
                require(len(sides[-1]) == 10, "missing warm candidate/base rows")
            pairs = [[right - left for left, right in zip(a, h)] for a, h in zip(*sides)]
            reports[name].append({"group": block, **report_pairs(pairs)})
    return reports


def cold_row(raw, case):
    lines = raw.splitlines()
    name = case["cold"]["name"]
    headers = [b"goos: linux", b"goarch: amd64", ("pkg: github.com/light-speak/luxo/" + case["package"]).encode(),
               ("cpu: " + case["cpu"]).encode()]
    require(all(sum(line.rstrip() == item for line in lines) == 1 for item in headers)
            and lines.count(b"PASS") == 1 and b"FAIL" not in lines, "invalid cold host or result header")
    row, = [line for line in lines if line.startswith(b"Benchmark")]
    return metric_row(row, name, iterations=1)


def cold_schedule(runtime):
    return [(block, pair, "AH"[side]) for block, pair, comparator, order in runtime["schedule"]()
            if comparator == "AH" for side in order]


def cold_order(schedule):
    return ("group\tpair\tarm\n" + "".join(f"{block}\t{pair}\t{arm}\n" for block, pair, arm in schedule)).encode()


def capture_cold(runtime, case, source, binaries, directory):
    directory.mkdir()
    schedule = cold_schedule(runtime)
    require(len(schedule) == 40, "wrong cold process inventory")
    (directory / "order.tsv").write_bytes(cold_order(schedule))
    for block, pair, arm in schedule:
        raw = subprocess.check_output([
            binaries[arm], "-test.run=^$", "-test.bench=" + case["cold"]["selector"], "-test.benchmem",
            "-test.benchtime=1x", "-test.count=1", "-test.cpu=1", "-test.timeout=180s",
        ], cwd=source[arm] / case["package"], timeout=185)
        cold_row(raw, case)
        (directory / f"{block}-{pair}.{arm}.raw").write_bytes(raw)
    return len(schedule)


def verify_cold(read, case, runtime):
    require(read("cold/order.tsv") == cold_order(cold_schedule(runtime)), "cold order changed")
    report = []
    for block in (1, 2):
        values = []
        for pair in range(1, 11):
            before, after = (cold_row(read(f"cold/{block}-{pair}.{arm}.raw"), case) for arm in "AH")
            values.append([b-a for a, b in zip(before, after)])
        report.append({"group": block, **report_pairs(values)})
    return {"benchmark": case["cold"]["name"], "processes": 40, "testCPU": 1, "iterations": 1, "pairs": report}


def stream_driver():
    manifest = load_manifest()
    source, product = manifest["base"], manifest["candidate"]
    checkout = ROOT / ".tmp/pr83-paired-driver"
    script = checkout / "scripts/diagnose-pr158-opt-ins/run.py"
    revision = subprocess.check_output(["git", "--no-replace-objects", "rev-parse", "HEAD"], cwd=checkout)
    require(revision.decode().strip() == DRIVER and digest(script.read_bytes()) == DRIVER_SHA, "wrong paired driver")
    driver = runpy.run_path(str(script))["main"].__globals__
    for name in ("call", "git", "revision"):
        driver[name].__kwdefaults__["cwd"] = ROOT
    rev, git = (driver[name] for name in ("revision", "git"))

    def baseline_tree(_index, repo=ROOT, object_env=None):
        require(rev("rev-parse", BASE + "^{tree}", cwd=repo, env=object_env) == source["tree"], "wrong current main tree")
        return source["tree"]

    def product_tree(group, index, repo=ROOT, object_env=None):
        compressed = (HERE / PATCH).read_bytes()
        require(digest(compressed) == product["compressedSHA256"], "wrong strict release artifact payload")
        patch = decompress(compressed)
        require(digest(patch) == product["patchSHA256"], "wrong strict release patch")
        env = {**(os.environ if object_env is None else object_env), "GIT_INDEX_FILE": str(index.resolve())}
        git("read-tree", source["tree"], cwd=repo, env=env)
        cmd = ["git", "--no-replace-objects", "apply", "--cached", "--whitespace=error-all"]
        for verify_only in (["--check"], []):
            subprocess.run([*cmd, *verify_only, "-"], input=patch, check=True, cwd=repo, env=env)
        tree = rev("write-tree", cwd=repo, env=env)
        paths = rev("diff", "--cached", "--no-renames", "--name-only", source["tree"], cwd=repo, env=env).splitlines()
        require(tree == product["tree"] == manifest["cases"][group]["tree"] and paths == product["paths"],
                "wrong strict release product tree")
        git("diff", "--cached", "--check", source["tree"], cwd=repo, env=env)
        for path, blob in (source["lockfiles"] | manifest["fixtureBlobs"]).items():
            require(all(rev("rev-parse", f"{arm}:{path}", cwd=repo, env=env) == blob for arm in (source["tree"], tree)),
                    "benchmark fixture or dependency lock changed: " + path)
        return tree

    def baseline_binding():
        return {"baseRevision": BASE, "baseTree": source["tree"], "baselineLockfiles": source["lockfiles"],
                "candidateTree": product["tree"], "candidatePatchSHA256": product["patchSHA256"],
                "fixtureBlobs": manifest["fixtureBlobs"], "priorEvidence": manifest["prior"],
                "wholeReleaseAcceptance": False}

    # RPC's canonical default profile removes exactly one reviewed correctness-only fixture.
    # Retain the shared verifier for all the other linked code and profile checks.
    check_build = inspect.getsource(driver["check_build"])
    prior_check = "    require(not overlay if case['profile'] == 'default' else bool(overlay), 'wrong compiler profile overlay')"
    rpc_check = """    if case['package'] == 'pkg/lux/rpc' and case['profile'] == 'default':
        require(overlay == {'pkg/lux/rpc/public_boundary_test.go': ''}, 'wrong canonical RPC default overlay')
    else:
        require(not overlay if case['profile'] == 'default' else bool(overlay), 'wrong compiler profile overlay')"""
    require(check_build.count(prior_check) == 1, "unexpected pinned profile verifier")
    exec(compile(check_build.replace(prior_check, rpc_check), str(script), "exec"), driver)

    # A success footer may follow canonical unconfirmed-variation warnings.
    # Keep the original paired gate, rejection parser and status codes.
    verify_samples = inspect.getsource(driver["verify_samples"])
    old_check = "transcript.startswith('performance gate passed:') if code == 0"
    new_check = "successful_gate_report(transcript, gate, case) if code == 0"
    require(verify_samples.count(old_check) == 1, "unexpected pinned successful gate verifier")
    driver["successful_gate_report"] = successful_gate_report
    exec(compile(verify_samples.replace(old_check, new_check), str(script), "exec"), driver)

    compile_arm, compare, verify_group = (driver[name] for name in ("compile_arm", "compare", "verify_group"))
    binaries = {}

    def keep_binary(go, runtime, tools, wrapper, case, work, dest, path, arm):
        binary = compile_arm(go, runtime, tools, wrapper, case, work, dest, path, arm)
        binaries[arm] = binary
        return binary

    def compare_with_cold(go, runtime, tools, wrapper, case, base, candidate, dest, work):
        binaries.clear()
        result = compare(go, runtime, tools, wrapper, case, base, candidate, dest, work)
        if "cold" in case:
            result["coldProcesses"] = capture_cold(runtime, case, {"A": base, "H": candidate}, binaries, dest / "cold")
        return result

    def verify_costs(archive, group, result, runtime):
        report = verify_group(archive, group, result, runtime)
        case = manifest["cases"][group]
        prefix = f"github.com/light-speak/luxo/{case['package']}/"
        def read(path):
            return archive.read(group + "/" + path)

        isolated = case["callbackIsolationLeaves"]
        lifecycle = case.get("affectedLifecycleLeaves", [])
        scoped = {prefix + leaf.removeprefix("Benchmark") for leaf in isolated}
        affected = {prefix + leaf.removeprefix("Benchmark") for leaf in lifecycle}
        report.update(
            ordinaryConfirmed=[item for item in report["confirmed"] if item[0] not in scoped | affected],
            callbackIsolationConfirmed=[item for item in report["confirmed"] if item[0] in scoped],
            callbackIsolationWarm=warm_costs(read, isolated),
        )
        if lifecycle:
            report["affectedLifecycleConfirmed"] = [item for item in report["confirmed"] if item[0] in affected]
            report["affectedLifecycleWarm"] = warm_costs(read, lifecycle)
        cold_prefix = group + "/cold/"
        files = {path.removeprefix(cold_prefix) for path in archive.namelist() if path.startswith(cold_prefix)}
        if "cold" in case:
            schedule = cold_schedule(runtime)
            expected = {"order.tsv", *(f"{block}-{pair}.{arm}.raw" for block, pair, arm in schedule)}
            require(result["coldProcesses"] == len(schedule) == 40 and files == expected, "wrong cold process inventory")
            report["callbackIsolationCold"] = verify_cold(read, case, runtime)
        else:
            require(not files and "coldProcesses" not in result, "unexpected cold sample scope")
        return report

    paths = {f".github/workflows/diagnose-{NAME}.yml",
             *(str((HERE / name).relative_to(ROOT)) for name in ("run.py", "manifest.json", PATCH))}
    driver.update(HERE=HERE, ROOT=ROOT, NAME=NAME, REF="refs/heads/diagnostics/stream-callbacks-after84-perf",
                  PARENT="eae134ad115c158031ba213f75d9209905bd1a6a",
                  OUT=ROOT / ".tmp" / (NAME + "-native"), SLOTS=range(1, 7),
                  MODIFIED={str(Path(__file__).resolve().relative_to(ROOT))},
                  ADDED=set(), FILES=paths,
                  CASES=manifest["cases"], BASE_TREE=source["tree"], PROFILE_SHA=source["compileProfileSHA256"],
                  NETWORK=manifest["linkedNetwork"], MODULES=manifest["modules"],
                  baseline_tree=baseline_tree, product_tree=product_tree, baseline_binding=baseline_binding,
                  compile_arm=keep_binary, compare=compare_with_cold, verify_group=verify_costs)
    return driver


if __name__ == "__main__":
    stream_driver()["main"]()
