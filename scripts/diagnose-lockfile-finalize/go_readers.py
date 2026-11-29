"""Verify native Windows staging and Go-side metadata error propagation on exact trees."""

from difflib import SequenceMatcher
from hashlib import sha256
import json
import os
from pathlib import Path
import platform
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
BRANCH = "refs/heads/diagnostics/lockfile-save-windows-boundaries-main197"
DIAGNOSTIC_PARENT = "a00d6d8e3a2a25a534d87530c0b098c0ebe21705"
BASE = "645a7e50ba3f7333352d56925ab44aa6e78d349e"
BASE_TREE = "a19a07dec0b57e1477a34b49971bda58ec4218e7"
REFERENCE_COMMIT = "552b04d2a06e1623c47babae812deb770d6d7e5a"
TREES = {"H": "6776293be805a8995db1fe1409bf8701fa3fa05d", "N": "e01f471d3cf279fc9b6703afb2dff11467ff0ec3"}
PRIOR_RUNNER_SHA = "87d74ff49a218bbe9ab38fd5859a9f5bd6c58d6914ccdf6ba26ab4e2bcd82344"
PATCH_SHA = "27eaf36f90d1de560e1adf87bcf248a67e4b389ab714bb1490a08734123fab0d"
PRODUCTION_SHA = {"H": "3ac80f317d7f326da0c69a52fafec1da04e08fbd23953219dd6defa53f7dc125",
                  "N": "a7cc421dcc8f59e84ec57577cdde1626021337644cf83c024a139a820db4394a"}
TEST_FILE = "internal/filepublish/access_windows_test.go"
GATE_TREE = "c0cfa2c9fbe059b6b2a598be6f016988535f509b"
BENCHSTAT_VERSION = "v0.0.0-20260825160852-19be9d8e6c70"
PRIOR_NATIVE = {
    "run": 46295684332, "attempt": 1, "artifact": 15324580079,
    "tree": "60a9ba32b833dffea37f22a6674a44f4e13f7dab",
    "archiveSHA256": "6785e57de47dfa4fb349ef708aeabc0da3526604b3baee45df27ddff024c9f85",
    "accessProfileSHA256": "8cc62a82236fe4294eb20c4a119712c791267466474e72f5ed1cc48111454ab2",
    "passedTestsSHA256": "3f1dbe4b5f96bd02da70a627908f119a114282970270e7c34c39e3e6993fb299",
}
ERROR_TESTS = {
    "TestWindowsReplacementAccessPropagatesControlReaderError": (50, 3, 51, 1),
    "TestWindowsAccessNormalizerPropagatesACEReaderError": (204, 5, 205, 1),
}
OLD_ERRORS = {(38, 3, 39, 1), (181, 5, 182, 1)}
SPLIT_BLOCKS = {
    (36, 2, 37, 16): {(45, 3, 46, 1): 1, (49, 2, 49, 16): 1},
    (179, 4, 180, 60): {(197, 4, 198, 22): 2, (199, 5, 200, 1): 1, (203, 4, 203, 18): 1},
}
ADDED_BLOCKS = {(36, 2, 37, 1): 1, (42, 2, 44, 24): 3, (47, 3, 48, 1): 1,
                (178, 2, 179, 1): 1, (201, 5, 202, 1): 1}
NATIVE_WITNESSES = {"54.2,54.146": (60, 2, 60, 146), "113.4,114.1": (119, 4, 120, 1),
                    "185.2,185.66": (191, 2, 191, 66)}


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def load_reference():
    prior = HERE / "run.py"
    raw = prior.read_bytes().replace(b"\r\n", b"\n")
    require(sha256(raw).hexdigest() == PRIOR_RUNNER_SHA, "Changed previous native runner")
    return runpy.run_path(str(prior))


def verify_source(reference, source, role):
    git = reference["git"]
    require(git(source, "write-tree") == TREES[role] and not git(source, "diff", "--name-only"),
            f"Changed {role} source tree")
    require(not git(source, "ls-files", "--others", "--exclude-standard"), f"Unexpected {role} source files")
    require(sha256((source / reference["ACCESS"]).read_bytes()).hexdigest() == PRODUCTION_SHA[role],
            f"Changed {role} Windows production bytes")


def materialize(reference, checkout, work, patches):
    git = reference["git"]
    require(git(checkout, "rev-parse", "HEAD", "HEAD^{tree}", "HEAD:scripts/benchgate").splitlines()
            == [BASE, BASE_TREE, GATE_TREE], "Wrong main or benchmark gate source")
    require(not git(checkout, "status", "--porcelain"), "Main checkout differs")
    arms = {}
    for role in ("H", "N"):
        destination = work / role
        git(work, "clone", "--shared", "--no-checkout", checkout, destination)
        git(destination, "config", "--local", "core.autocrlf", "false")
        git(destination, "checkout", "--detach", BASE)
        for patch in patches[:-1]:
            git(destination, "apply", "--index", "--binary", "-", data=patch)
        verify_source(reference, destination, "H")
        if role == "N":
            git(destination, "apply", "--index", "--binary", "-", data=patches[-1])
            verify_source(reference, destination, "N")
        arms[role] = destination
    changed = git(arms["N"], "diff-tree", "--no-commit-id", "--name-only", "-r", TREES["H"], TREES["N"])
    require(changed.splitlines() == [reference["ACCESS"], TEST_FILE], "Unexpected candidate paths")
    return arms


def signature(items):
    return sha256(json.dumps(items, separators=(",", ":"), ensure_ascii=True).encode()).hexdigest()


def test_passes(raw):
    return {(e["Package"], e["Test"]) for e in map(json.loads, raw.splitlines())
            if e["Action"] == "pass" and "Test" in e}


def run_coverage(reference, source, report, env, selected=None):
    report.mkdir()
    profile = report / "coverage.out"
    packages = reference["PACKAGES"]
    command = ["go", "test", "-mod=readonly", "-json", "-count=1", "-timeout=4m",
               "-covermode=set", "-coverprofile=" + str(profile)]
    if selected is not None:
        command += ["-run", f"^{selected}$"]
        packages = packages[:1]
    with (report / "tests.jsonl").open("wb") as raw, (report / "stderr.log").open("wb") as errors:
        subprocess.run(command + ["./" + p for p in packages], cwd=source, env=env,
                       stdout=raw, stderr=errors, check=True, timeout=300)
    return (report / "tests.jsonl").read_text(encoding="utf-8"), profile.read_text(encoding="utf-8")


def unchanged_coordinates(old, new, baseline, candidate):
    matched_lines = {a+i+1: b+i+1 for a, b, size in SequenceMatcher(None, old, new, autojunk=False).get_matching_blocks()
                     for i in range(size)}
    result = {}
    for key, (statements, _) in baseline.items():
        if key in SPLIT_BLOCKS:
            continue
        start, col, end, last = key
        shifted = (matched_lines.get(start, 0), col, matched_lines.get(end, 0), last)
        require(shifted in candidate and old[start-1:end] == new[shifted[0]-1:shifted[2]]
                and candidate[shifted][0] == statements, f"Previous block changed unexpectedly: {key}")
        result[key] = shifted
    require(len(result) == len(set(result.values())) == 69, "Incomplete or mixed unchanged block projections")
    return result


def assess_coverage(reference, arms, baseline, candidate):
    require(signature([[*key, *value] for key, value in sorted(baseline.items())]) == PRIOR_NATIVE["accessProfileSHA256"],
            "Historical native coverage was not reproduced")
    require({key for key, (_, hits) in baseline.items() if not hits} == OLD_ERRORS, "Unexpected historical cold blocks")
    source = {r: (arm / reference["ACCESS"]).read_text(encoding="utf-8").splitlines() for r, arm in arms.items()}
    mapping = unchanged_coordinates(source["H"], source["N"], baseline, candidate)
    expected = {}
    for key, mapped in mapping.items():
        size, hits = baseline[key]
        expected[mapped] = size, 1 if key in OLD_ERRORS else hits
    require({mapping[key] for key in OLD_ERRORS} == set(ERROR_TESTS.values()), "The Go readers cover the wrong statements")
    for split in SPLIT_BLOCKS.values():
        require(not expected.keys() & split.keys(), "A split block overlaps an unchanged block")
        expected.update({key: (size, 1) for key, size in split.items()})
    require(not expected.keys() & ADDED_BLOCKS.keys(), "A new block overlaps a previous block")
    expected.update({key: (size, 1) for key, size in ADDED_BLOCKS.items()})
    require(candidate == expected, "The candidate missed an old, split or added coverage block")
    return mapping


def verify_full_runs(reference, legacy, arms, env):
    data = {role: run_coverage(reference, source, REPORT / role, env) for role, source in arms.items()}
    parsed = {}
    tests = {}
    for role, (raw, profile) in data.items():
        legacy["verify_results"](raw, "windows")
        legacy["verify_blocks"](profile.splitlines()[1:], "filepublish.go", legacy["REQUIRED_PUBLICATION_BLOCKS"]["windows"])
        parsed[role] = reference["parse_coverage"](profile)
        tests[role] = test_passes(raw)
    require(len(tests["H"]) == 282 and signature(sorted(tests["H"])) == PRIOR_NATIVE["passedTestsSHA256"],
            "Historical native test inventory was not reproduced")
    package = reference["PREFIX"] + reference["PACKAGES"][0]
    require(tests["N"] == tests["H"] | {(package, test) for test in ERROR_TESTS}, "Unexpected candidate tests")
    mapping = assess_coverage(reference, arms, parsed["H"], parsed["N"])
    for role in arms:
        cold = [alias for alias, key in NATIVE_WITNESSES.items()
                if parsed[role][mapping[key] if role == "N" else key] != (1, 1)]
        legacy_profile = {"cold": cold}
        for name in ("verify_reproduced_callback_probe", "verify_native_normalizer", "verify_native_second_read"):
            legacy[name](data[role][0], legacy_profile)
    return package


def verify_go_failure_tests(reference, candidate, package, env):
    tested = {}
    for index, (name, target) in enumerate(ERROR_TESTS.items(), 1):
        raw, profile = run_coverage(reference, candidate, REPORT / f"reader-{index}", env, name)
        verify_isolated_case(reference["parse_coverage"](profile), test_passes(raw), package, name, target)
        tested[name] = list(target)
    return tested


def verify_isolated_case(blocks, tests, package, name, target):
    require(tests == {(package, name)}, f"Wrong isolated test inventory: {name}")
    for coordinate in ERROR_TESTS.values():
        require(blocks.get(coordinate) == (1, int(coordinate == target)), f"Wrong isolated error witness: {name}")


def benchmark_tools(checkout, work, env):
    benchstat = work / "benchstat.exe"
    module = "golang.org/x/perf"
    subprocess.run(["go", "install", f"{module}/cmd/benchstat@{BENCHSTAT_VERSION}"],
                   cwd=checkout, env=env | {"GOBIN": str(work)}, check=True, timeout=180)
    info = subprocess.check_output(["go", "version", "-m", benchstat], env=env)
    require(f"\tmod\t{module}\t{BENCHSTAT_VERSION}\t".encode() in info, "Wrong benchstat version")
    (REPORT / "benchstat.buildinfo.txt").write_bytes(info)
    gate = work / "benchgate.exe"
    subprocess.run(["go", "build", "-trimpath", "-mod=readonly", "-o", gate, "./scripts/benchgate"],
                   cwd=checkout, env=env, check=True, timeout=120)
    return benchstat, gate


def performance_gates(benchstat, gate, report, env):
    measurements = {}
    for pair in ("AA", "HH", "AH"):
        for block in (1, 2):
            stem = f"{pair}-{block}"
            for direction in (("forward", "reverse") if pair != "AH" else ("forward",)):
                first, last = ("base", "head") if direction == "forward" else ("head", "base")
                data = report / f"{stem}.{direction}.csv"
                with data.open("wb") as csv, (report / f"{stem}.{direction}.warnings").open("wb") as warnings:
                    subprocess.run([benchstat, "-alpha", "0.01", "-filter", ".unit:(sec/op OR B/op OR allocs/op)",
                                    "-format", "csv", "base=" + str(report / f"{stem}.{first}.raw"),
                                    "head=" + str(report / f"{stem}.{last}.raw")],
                                   stdout=csv, stderr=warnings, env=env, check=True, timeout=30)
                measurements[stem, direction] = data
    status = {}
    for (name, direction), comparison in measurements.items():
        if not name.startswith("AH"):
            label = f"{name}.{direction}"
            status[label] = save_gate(gate, report, env, label, [comparison])
    status["AH.confirmed"] = save_gate(gate, report, env, "AH.confirmed",
                                       [measurements["AH-1", "forward"], measurements["AH-2", "forward"]])
    return status


def save_gate(gate, report, env, name, paths):
    with (report / f"{name}.gate.txt").open("wb") as out:
        check = subprocess.run([gate, *paths], stdout=out, stderr=subprocess.STDOUT, env=env, timeout=30)
    return check.returncode


def main():
    require(sys.platform == "win32" and os.getenv("RUNNER_ENVIRONMENT") == "github-hosted"
            and os.getenv("GITHUB_REPOSITORY") == "light-speak/luxo" and os.getenv("GITHUB_EVENT_NAME") == "push"
            and os.getenv("GITHUB_REF") == BRANCH, "Expected the pinned hosted Windows diagnostic")
    reference = load_reference()
    git, save, bound = (reference[name] for name in ("git", "save", "bound_patch"))
    head = git(ROOT, "rev-parse", "HEAD")
    require(os.getenv("GITHUB_SHA") == head and git(ROOT, "rev-parse", "HEAD^") == DIAGNOSTIC_PARENT,
            "Wrong diagnostic head or parent")
    require(git(REFERENCE, "rev-parse", "HEAD") == REFERENCE_COMMIT, "Wrong checkout of historical verifier")
    legacy = reference["load_verifier"](REFERENCE / "verify.py")
    patches = (bound(REFERENCE / "product.patch.b64", reference["BASELINE_SHA"]),
               bound(HERE / "candidate.patch.b64", reference["CANDIDATE_SHA"]),
               bound(HERE / "go-readers.patch.b64", PATCH_SHA))
    REPORT.mkdir()
    work = None
    try:
        with TemporaryDirectory(prefix="lockfile-go-readers-", dir=SCRATCH) as temp:
            work = Path(temp)
            env = os.environ | {"GOTOOLCHAIN": "local", "GOWORK": "off", "GOFLAGS": "", "GOENV": "off",
                                "CGO_ENABLED": "0", "GOAMD64": "v1", "TMP": str(work), "TEMP": str(work),
                                "GOTMPDIR": str(work), "GOCACHE": str(work / "go-cache")}
            go = json.loads(subprocess.check_output(["go", "env", "-json", *reference["GO_ENVIRONMENT"]], env=env))
            require(go == reference["GO_ENVIRONMENT"], "Wrong native Go environment")
            save(REPORT / "binding.json", {"commit": head, "run": os.environ["GITHUB_RUN_ID"],
                 "attempt": os.environ["GITHUB_RUN_ATTEMPT"], "base": BASE, "baseTree": BASE_TREE,
                 "trees": TREES, "oldArtifact": PRIOR_NATIVE, "benchmarkArms": {"A": "H", "H": "N"},
                 "go": go, "osVersion": platform.version()})
            arms = materialize(reference, CHECKOUT, work, patches)
            package = verify_full_runs(reference, legacy, arms, env)
            isolated = verify_go_failure_tests(reference, arms["N"], package, env)
            for role, source in arms.items():
                subprocess.run(["go", "vet", "-mod=readonly", *["./" + p for p in reference["PACKAGES"]]],
                               cwd=source, env=env, check=True, timeout=120)
                verify_source(reference, source, role)
            correct = {"physical": {"H": [104, 106], "N": [115, 115]}, "tests": [282, 284],
                       "nativeWitnessesRetained": list(NATIVE_WITNESSES), "goSideErrorPropagation": isolated}
            save(REPORT / "coverage.json", correct)
            benchstat, gate = benchmark_tools(CHECKOUT, work, env)
            bench_arms = {"A": arms["H"], "H": arms["N"]}
            tools = reference["prepare_benchmarks"](bench_arms, work, env)
            samples = reference["measure"](bench_arms, tools, env)
            for role, source in arms.items():
                verify_source(reference, source, role)
            status = performance_gates(benchstat, gate, REPORT, env)
            save(REPORT / "benchmark.json", {"samples": samples, "gates": status, "gateTree": GATE_TREE,
                                            "benchstatVersion": BENCHSTAT_VERSION})
            require(all(value == 0 for value in status.values()), "Windows Save/Load gate failed")
    finally:
        if work is not None:
            require(not work.exists(), "Owned Windows scratch still exists")
            save(REPORT / "cleanup.json", {"scratchRemoved": True})
    save(REPORT / "result.json", {"coverage": correct, "samples": samples, "gates": status})


if __name__ == "__main__":
    main()
