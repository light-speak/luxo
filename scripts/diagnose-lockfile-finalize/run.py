"""Test both pinned Windows publication trees and capture lockfile save/load pairs."""

from base64 import b64decode
from hashlib import sha256
from itertools import product
import json
import math
import os
from pathlib import Path
import platform
import re
import runpy
import subprocess
import sys
from tempfile import TemporaryDirectory


HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
SCRATCH = ROOT / ".tmp"
CHECKOUT = SCRATCH / "lockfile-source"
REFERENCE = SCRATCH / "lockfile-reference/scripts/diagnose-go-lockfile-windows"
REPORT = SCRATCH / "lockfile-report"
BASE = "6c670227a44449da80eed3073daaec61bc6625f5"
BASE_TREE = "7c1f6606b476ac414e16984dd04534f43102f1c8"
TREES = {"A": "6e9c840ae64d4878c2d52c35d20c80596942d27c", "H": "60a9ba32b833dffea37f22a6674a44f4e13f7dab"}
BASELINE_SHA = "fecad1d421cbb7e742c722f2a27ca8ea8bc99df9503ed5743661bc92cf873a31"
CANDIDATE_SHA = "2d6fdb7cbbac60c6eb584c307f89af39f170e3cd6123b639cd7c3400e8ef2cb4"
VERIFIER_SHA = "98b1ebf749b85920e829a862509c2bea09cd8fd5ae5ea9b39afc66f2bcdbf65d"
ACCESS = "internal/filepublish/access_windows.go"
PACKAGES = ("internal/filepublish", "pkg/lockfile")
PREFIX = "github.com/light-speak/luxo/"
TEST = "TestWindowsReplacementAccessPropagatesSourceStatError"
PAIRS = ("AA", "HH", "AH")
GO_ENVIRONMENT = {
    "GOVERSION": "go1.27.1", "GOHOSTOS": "windows", "GOHOSTARCH": "amd64",
    "GOOS": "windows", "GOARCH": "amd64", "CGO_ENABLED": "0", "GOAMD64": "v1",
}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def git(repo, *args, data=None):
    return subprocess.check_output(["git", "--no-replace-objects", "-C", repo, *args], input=data).decode().strip()


def save(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def bound_patch(path, expected):
    data = b64decode(path.read_bytes().strip(), validate=True)
    require(sha256(data).hexdigest() == expected, f"Changed patch input: {path.name}")
    return data


def load_verifier(path):
    data = path.read_bytes().replace(b"\r\n", b"\n")
    require(sha256(data).hexdigest() == VERIFIER_SHA, "Changed baseline verifier")
    return runpy.run_path(str(path))


def materialize(checkout, work, baseline, candidate):
    require(git(checkout, "rev-parse", "HEAD", "HEAD^{tree}").splitlines() == [BASE, BASE_TREE],
            "Wrong base commit or tree")
    require(not git(checkout, "status", "--porcelain"), "Base checkout differs")
    arms = {}
    for role in ("A", "H"):
        destination = work / role
        git(work, "clone", "--shared", "--no-checkout", checkout, destination)
        git(destination, "config", "--local", "core.autocrlf", "false")
        git(destination, "checkout", "--detach", BASE)
        git(destination, "apply", "--index", "--binary", "-", data=baseline)
        if role == "H":
            git(destination, "apply", "--index", "--binary", "-", data=candidate)
        require(git(destination, "write-tree") == TREES[role], f"Unexpected {role} tree")
        require(not git(destination, "diff", "--name-only"), f"Modified {role} file")
        arms[role] = destination
    return arms


def run_coverage(role, arm, report, env, verify):
    report.mkdir()
    coverage = report / "coverage.out"
    command = ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=4m",
               "-covermode=set", "-coverprofile=" + str(coverage), *["./" + p for p in PACKAGES]]
    with (report / "tests.jsonl").open("wb") as raw, (report / "stderr.log").open("wb") as errors:
        subprocess.run(command, cwd=arm, env=env, stdout=raw, stderr=errors, check=True, timeout=300)
    raw = (report / "tests.jsonl").read_text(encoding="utf-8")
    verify["verify_results"](raw, "windows")
    tests = {(event["Package"], event["Test"]) for event in map(json.loads, raw.splitlines())
             if event["Action"] == "pass" and "Test" in event}
    require(git(arm, "write-tree") == TREES[role] and not git(arm, "diff", "--name-only"),
            f"Native test changed the {role} source")
    subprocess.run(["go", "vet", "-mod=readonly", *["./" + p for p in PACKAGES]],
                   cwd=arm, env=env, check=True, timeout=120)
    return tests, parse_coverage(coverage.read_text(encoding="utf-8"))


def parse_coverage(raw):
    rows = raw.splitlines()
    require(rows and rows[0] == "mode: set", "Wrong coverage mode")
    positions = {}
    target = PREFIX + ACCESS + ":"
    for text in rows[1:]:
        if not text.startswith(target):
            continue
        position, statements, count = text.removeprefix(target).split()
        match = re.fullmatch(r"(\d+)\.(\d+),(\d+)\.(\d+)", position)
        require(match is not None and count in ("0", "1"), "Invalid Windows coverage block")
        key = tuple(map(int, match.groups()))
        require(key not in positions, "Duplicate Windows coverage block")
        positions[key] = (int(statements), int(count))
    require(positions, "Missing Windows access coverage")
    return positions


def coverage_comparison(arms, baseline, candidate):
    a, h = baseline, candidate
    baseline_error, candidate_error = (38, 4, 39, 1), (44, 4, 45, 1)
    require(a.get(baseline_error) == (1, 0) and h.get(candidate_error) == (1, 1),
            "Native Stat error block did not gain one covered statement")
    expected = {"A": (101, 104), "H": (104, 106)}
    totals = {}
    for role, blocks in (("A", a), ("H", h)):
        covered = sum(size for size, hit in blocks.values() if hit)
        total = sum(size for size, _ in blocks.values())
        require((covered, total) == expected[role], f"Unexpected {role} physical coverage")
        totals[role] = {"covered": covered, "total": total}
    unchanged_start = {}
    for role, source in arms.items():
        lines = (source / ACCESS).read_text(encoding="utf-8").splitlines()
        unchanged_start[role] = next(i for i, line in enumerate(lines, 1) if line.startswith("func readWindowsAccess("))
    shift = unchanged_start["H"] - unchanged_start["A"]
    require(shift == 6, "Unchanged Windows access functions moved unexpectedly")
    for (start, col, stop, last), (size, hit) in a.items():
        if start >= unchanged_start["A"]:
            other = h.get((start + shift, col, stop + shift, last))
            require(other is not None and other[0] == size and other[1] >= hit, "Lost a previous native access block")
    return totals


def prepare_benchmarks(arms, work, env):
    executables = {}
    for role, source in arms.items():
        exe = work / (role + ".test.exe")
        subprocess.run(["go", "test", "-trimpath", "-mod=readonly", "-c", "-o", exe, "./pkg/lockfile"],
                       cwd=source, env=env, check=True, timeout=120)
        info = subprocess.check_output(["go", "version", "-m", exe], cwd=source, env=env)
        require(info.splitlines()[0].endswith(b"go1.27.1"), "Wrong benchmark toolchain")
        (REPORT / (role + ".buildinfo.txt")).write_bytes(info)
        executables[role] = exe
    return executables


def schedule():
    for block, index in product((1, 2), range(1, 11)):
        order = PAIRS if index % 2 else PAIRS[::-1]
        sides = (0, 1) if (block + index) % 2 == 0 else (1, 0)
        for pair, side in product(order, sides):
            yield block, index, pair, side, pair[side]


def benchmark_headers(data):
    lines = data.decode().splitlines()
    require(lines.count("PASS") == 1 and "goos: windows" in lines and "goarch: amd64" in lines
            and "pkg: " + PREFIX + "pkg/lockfile" in lines, "Wrong Windows benchmark metadata")
    rows = [line.split() for line in lines if line.startswith("Benchmark")]
    require(len(rows) == 1 and len(rows[0]) == 8, "Wrong benchmark inventory")
    name, iterations, elapsed, time_unit, used, byte_unit, allocs, allocation_unit = rows[0]
    require((name, time_unit, byte_unit, allocation_unit) == ("BenchmarkSaveLoad-2", "ns/op", "B/op", "allocs/op")
            and int(iterations) > 0 and math.isfinite(float(elapsed)) and float(elapsed) > 0
            and int(used) >= 0 and int(allocs) >= 0, "Wrong benchmark sample metrics")
    cpu = [line.removeprefix("cpu: ").strip() for line in lines if line.startswith("cpu: ")]
    require(len(cpu) == 1 and cpu[0], "Missing benchmark CPU")
    return cpu[0]


def measure(arms, executables, env):
    args = ["-test.run=^$", "-test.bench=^BenchmarkSaveLoad$", "-test.benchtime=200ms",
            "-test.benchmem", "-test.count=1", "-test.cpu=2"]
    cpus = set()
    with (REPORT / "order.tsv").open("x", encoding="utf-8") as order:
        order.write("process\tblock\tpair\tcomparison\tside\tarm\n")
        for count, (block, index, comparison, side, role) in enumerate(schedule(), 1):
            label = ("base", "head")[side]
            output = subprocess.check_output([executables[role], *args], cwd=arms[role] / "pkg/lockfile", env=env, timeout=60)
            cpus.add(benchmark_headers(output))
            order.write(f"{count}\t{block}\t{index}\t{comparison}\t{label}\t{role}\n")
            with (REPORT / f"{comparison}-{block}.{label}.raw").open("ab") as raw:
                raw.write(output)
    require(count == 120 and len(cpus) == 1, "Incomplete native pair matrix")
    return {"processes": count, "cpu": next(iter(cpus)), "benchtime": "200ms"}


def main():
    require(sys.platform == "win32" and os.getenv("RUNNER_ENVIRONMENT") == "github-hosted"
            and os.getenv("GITHUB_REPOSITORY") == "light-speak/luxo"
            and os.getenv("GITHUB_EVENT_NAME") == "push"
            and os.getenv("GITHUB_REF") == "refs/heads/diagnostics/lockfile-save-windows-boundaries-main197",
            "Expected the pinned hosted Windows workflow")
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.getenv("GITHUB_SHA") == head, "Wrong diagnostic SHA")
    baseline = bound_patch(REFERENCE / "product.patch.b64", BASELINE_SHA)
    candidate = bound_patch(HERE / "candidate.patch.b64", CANDIDATE_SHA)
    verify = load_verifier(REFERENCE / "verify.py")
    REPORT.mkdir()
    with TemporaryDirectory(prefix="lockfile-finalize-", dir=SCRATCH) as temp:
        work = Path(temp)
        env = os.environ | {"GOTOOLCHAIN": "local", "GOWORK": "off", "GOFLAGS": "", "GOENV": "off",
                            "CGO_ENABLED": "0", "GOAMD64": "v1", "TMP": str(work), "TEMP": str(work),
                            "GOTMPDIR": str(work), "GOCACHE": str(work / "go-cache")}
        observed = json.loads(subprocess.check_output(["go", "env", "-json", *GO_ENVIRONMENT], env=env))
        require(observed == GO_ENVIRONMENT, "Wrong native Go environment")
        save(REPORT / "binding.json", {"commit": head, "run": os.environ["GITHUB_RUN_ID"],
             "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "base": BASE, "trees": TREES,
             "go": observed, "osVersion": platform.version()})
        arms = materialize(CHECKOUT, work, baseline, candidate)
        a, h = (run_coverage(role, arms[role], REPORT / role, env, verify) for role in ("A", "H"))
        require(h[0] - a[0] == {(PREFIX + PACKAGES[0], TEST)} and a[0] <= h[0],
                "Changed tests outside the new Windows Stat error witness")
        coverage = coverage_comparison(arms, a[1], h[1])
        save(REPORT / "coverage.json", {"A": coverage["A"], "H": coverage["H"], "tests": [len(a[0]), len(h[0])]})
        binaries = prepare_benchmarks(arms, work, env)
        evidence = measure(arms, binaries, env)
    require(not work.exists(), "Scratch was not removed")
    save(REPORT / "result.json", {"coverage": coverage, "performanceCapture": evidence, "scratchRemoved": True})


if __name__ == "__main__":
    main()
