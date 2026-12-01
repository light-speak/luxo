"""Attribute the single-row Federation list cost without changing the release gate."""

from gzip import decompress
from hashlib import sha256
from io import BytesIO
from itertools import product
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
from zipfile import BadZipFile, ZipFile

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
NAME = HERE.name.removeprefix("diagnose-")
REF = "refs/heads/diagnostics/federation-single-list-amd-column-error-check"
SPEC = json.loads((HERE / "manifest.json").read_bytes())
ORIGINAL = HERE.parent / "diagnose-federation-end-marker-after84"
MODIFIED = {".github/workflows/diagnose-" + NAME + ".yml",
            *(str((HERE / name).relative_to(ROOT)) for name in ("run.py", "manifest.json"))}
ADDED = {str((HERE / name).relative_to(ROOT)) for name in ("single-extension.patch.gz", "column-extractor.patch.gz")}
CARRIER_FILES = MODIFIED | ADDED
EVIDENCE = ROOT / ".tmp" / (NAME + "-evidence")
SUMMARY = ROOT / ".tmp" / (NAME + "-summary.json")
GO = ["go1.27.4", "linux", "amd64", "v1", "0"]
STOCK = "BenchmarkFederationMarkerWidth/list/rows=1/include-key=false/width=1-2"
SELECTORS = {"anchor": "^BenchmarkFederationMarkerWidth$/^list$/^rows=1$/^include-key=false$/^width=1$",
             "phases": "^BenchmarkFederationOneRowListPhases$"}
LEAVES = {"anchor": {STOCK}, "phases": {f"BenchmarkFederationOneRowListPhases/{phase}-2" for phase in ("extract", "merge")}}
OVERLAYS = {"anchor": "marker_width_diagnostic_test.go", "phases": "one_row_list_phase_diagnostic_test.go"}
HEX_SHA = re.compile(r"[0-9a-f]{64}")
REPO = "light-speak/luxo"
REPO_ID = 1199679598


def need(condition, reason):
    if not condition:
        raise RuntimeError(reason)


def digest(raw):
    return sha256(raw).hexdigest()


def git(*args):
    return subprocess.check_output(["git", "--no-replace-objects", *args], cwd=ROOT)


def event():
    head = git("rev-parse", "HEAD").decode().strip()
    fields = ("GITHUB_SHA", "GITHUB_REPOSITORY", "GITHUB_EVENT_NAME", "GITHUB_REF", "RUNNER_ENVIRONMENT")
    need(tuple(os.environ[key] for key in fields) == (head, REPO, "push", REF, "github-hosted"),
         "wrong hosted AMD diagnostic event")
    parent = SPEC["carrierParent"]
    need(git("show", "-s", "--format=%P", head).decode().strip() == parent
         and git("rev-parse", parent + "^{tree}").decode().strip() == SPEC["carrierParentTree"],
         "wrong hosted AMD diagnostic parent")
    changed = set(git("diff", "--no-renames", "--name-status", parent, head).decode().splitlines())
    need(changed == ({"M\t" + name for name in MODIFIED} | {"A\t" + name for name in ADDED}), "wrong AMD diagnostic path inventory")
    need(all((ROOT / name).read_bytes() == git("show", f"{head}:{name}") for name in CARRIER_FILES),
         "dirty AMD diagnostic checkout")
    return {"diagnostic": head, "run": int(os.environ["GITHUB_RUN_ID"]), "attempt": int(os.environ["GITHUB_RUN_ATTEMPT"])}


def driver():
    for name, sha in SPEC["pinnedParentFiles"].items():
        path = ORIGINAL / name
        need(digest(path.read_bytes()) == sha and path.read_bytes()
             == git("show", f"{SPEC['carrierParent']}:{path.relative_to(ROOT)}"), "changed pinned stock fixture or driver")
    helpers = runpy.run_path(str(ORIGINAL / "run.py"))
    helpers["route"].__globals__.update(event=event, CPUS=(SPEC["cpu"],), BASE=SPEC["main"], SPEC=SPEC)
    return helpers


def process_order(d):
    for group, pair, comparison, side, arm in d["schedule"]():
        profiles = ("anchor", "phases") if (group + pair) % 2 else ("phases", "anchor")
        yield group, pair, comparison, side, arm, profiles


def order(d):
    return "group\tpair\tcomparison\tside\tarm\tfirst\tsecond\n" + "".join(
        "\t".join(map(str, (*row[:5], *row[5]))) + "\n" for row in process_order(d))


def selected_benchmarks(raw, profile, cpu, d):
    d["check_inventory"](raw, LEAVES[profile], 1)
    need(re.findall(r"(?m)^cpu: (.+?)\s*$", raw) == [cpu]
         and re.findall(r"(?m)^goos: (.+?)\s*$", raw) == ["linux"]
         and re.findall(r"(?m)^goarch: (.+?)\s*$", raw) == ["amd64"], "wrong sampled CPU or platform")


def build_arm(d, source, tools, arm):
    entry = SPEC["patches"].get(arm)
    raw = None
    if entry:
        directory = ORIGINAL if entry["parentFile"] else HERE
        raw = decompress((directory / entry["file"]).read_bytes())
        need(digest(raw) == entry["sha256"], "wrong AMD diagnostic product patch")
        d["git"](source, "apply", "--index", "--whitespace=error-all", "-", input=raw)
    try:
        tree = d["git"](source, "write-tree")
        need(tree == SPEC["arms"][arm], "wrong exact AMD diagnostic source tree")
        need(d["git"](source, "diff", "--cached", "--name-only", SPEC["main"]).splitlines()
             == (entry["paths"] if entry else []), "wrong AMD diagnostic patch paths")
        need(all(d["git"](source, "rev-parse", f"{tree}:{name}") == blob
                 for name, blob in SPEC["inputBlobs"].items()), "changed shared benchmark or module input")
        binaries = {}
        for profile in SELECTORS:
            given = ORIGINAL / "wide_marker_bench_test.go.txt" if profile == "anchor" else HERE / "phases_test.go.txt"
            content = given.read_bytes()
            need(digest(content) == SPEC["fixtures"][profile], "wrong diagnostic benchmark fixture")
            overlay = source / "pkg/lux/luvia" / OVERLAYS[profile]
            with overlay.open("xb") as handle:
                handle.write(content)
            try:
                binary = tools / (arm + "-" + profile + ".test")
                d["run"](source, "go", "test", "-trimpath", "-buildvcs=false", "-c", "-o", str(binary), "./pkg/lux/luvia")
                binaries[profile] = binary
                if profile == "phases":
                    d["run"](source, str(binary), "-test.run=^TestFederationOneRowListPhaseFixture$", "-test.cpu=2")
            finally:
                overlay.unlink()
        return binaries
    finally:
        if raw is not None:
            d["git"](source, "apply", "--index", "--reverse", "-", input=raw)
        d["baseline"](source)


def capture(d, route):
    read_previous = json.loads((EVIDENCE / "route.json").read_bytes())
    need(route["matched"] and route == read_previous, "AMD route changed before measurements")
    source = ROOT / ".tmp" / (NAME + "-source")
    tools = Path(os.environ["GOBIN"])
    d["baseline"](source)
    settings = d["output"](source, "go", "env", "GOVERSION", "GOOS", "GOARCH", "GOAMD64", "CGO_ENABLED").split()
    need(settings == GO, "wrong Go toolchain or flags")
    cpus = sorted(os.sched_getaffinity(0))
    need(len(cpus) >= 2, "wrong matched-host affinity")
    affinity = ",".join(map(str, cpus[:2]))
    (EVIDENCE / "environment.txt").write_text(d["output"](source, "uname", "-a") + d["output"](source, "lscpu"))
    d["run"](source, "go", "install", d["BENCHSTAT"])
    d["run"](source, "go", "build", "-trimpath", "-o", str(tools / "benchgate"), "./scripts/benchgate")
    bins = {arm: build_arm(d, source, tools, arm) for arm in SPEC["arms"]}
    save = d["save"]
    save(EVIDENCE / "source.json", {"binding": SPEC, "route": route, "go": settings, "affinity": affinity,
         "fixtures": SPEC["fixtures"], "benchtime": "200ms", "testCPU": 2,
         "benchstat": d["BENCHSTAT"], "tools": {name: digest((tools / name).read_bytes()) for name in ("benchstat", "benchgate")},
         "binaries": {arm: {name: digest(binary.read_bytes()) for name, binary in options.items()} for arm, options in bins.items()}})
    (EVIDENCE / "profile-order.tsv").write_text(order(d))
    calls = iter(process_order(d))

    def collect(arm):
        *_, expected, profiles = next(calls)
        need(arm == expected, "phase and canonical pair schedules disagree")
        samples = []
        for profile in profiles:
            raw = d["sample"](source, affinity, bins[arm][profile], SELECTORS[profile])
            selected_benchmarks(raw, profile, route["cpu"], d)
            samples.append(raw)
        return "".join(samples)

    controls, gates = d["collect_pairs"](source, EVIDENCE, tools, set.union(*LEAVES.values()), collect)
    need(next(calls, None) is None and d["route"]() == route, "AMD diagnostic process schedule or boot changed")
    passed = not any(controls.values()) and all(gates[key] == 0 for key in d["REQUIRED"])
    save(EVIDENCE / "verdict.json", {"controls": controls, "gates": gates, "passed": passed, "releaseAcceptance": False,
         "rawSHA256": {path.name: digest(path.read_bytes()) for path in sorted(EVIDENCE.iterdir())}})
    need(passed, "AMD diagnostic reported a comparator or same-side failure")


def verify_scope(d, archive, route):
    read = archive.read
    source = json.loads(read("source.json"))
    need(source["binding"] == SPEC and source["route"] == route and source["go"] == GO
         and source["fixtures"] == SPEC["fixtures"] and source["benchtime"] == "200ms" and source["testCPU"] == 2
         and source["benchstat"] == d["BENCHSTAT"] and re.fullmatch(r"\d+,\d+", source["affinity"]), "wrong AMD sample source")
    need(set(source["binaries"]) == set(SPEC["arms"])
         and all(set(inventory) == set(LEAVES) and all(HEX_SHA.fullmatch(sha) for sha in inventory.values())
                 for inventory in source["binaries"].values())
         and all(inventory["anchor"] != inventory["phases"] for inventory in source["binaries"].values())
         and set(source["tools"]) == {"benchstat", "benchgate"} and all(HEX_SHA.fullmatch(sha) for sha in source["tools"].values()),
         "wrong AMD sample binaries or compiler tools")
    need(read("order.tsv").decode() == d["order"]() and read("profile-order.tsv").decode() == order(d),
         "wrong AMD paired process order")
    for group, comparison, side in product((1, 2), d["PAIRS"], ("left", "right")):
        raw = read(f"g{group}-{comparison}-{side}.txt").decode()
        chunks = re.split(r"(?m)(?=^goos: )", raw)[1:]
        schedule = [profile for g, _, k, side_, _, profiles in process_order(d)
                    if (g, k, side_) == (group, comparison, side) for profile in profiles]
        need(len(chunks) == len(schedule) == 20, "incomplete AMD diagnostic process inventory")
        for sample, profile in zip(chunks, schedule):
            selected_benchmarks(sample, profile, route["cpu"], d)
    verdict = json.loads(read("verdict.json"))
    sums = verdict["rawSHA256"]
    need(set(archive.namelist()) - {"verdict.json"} == set(sums)
         and all(digest(read(name)) == sha for name, sha in sums.items()), "wrong AMD raw file checksums")
    controls, gates = verdict["controls"], verdict["gates"]
    need(set(controls) == {f"{group}-{kind}{reverse}" for group, kind, reverse in product((1, 2), d["SAME"], ("", "-reverse"))}
         and set(gates) == set(d["STRICT"]) and all(type(v) is int and v in (0, 1) for v in (*controls.values(), *gates.values())),
         "incomplete AMD gate receipts")
    for name, code in (controls | {"strict-" + key: value for key, value in gates.items()}).items():
        final = read(name + ".gate.txt").decode().strip().splitlines()[-1]
        need(final.startswith("performance gate passed: ") if not code else bool(re.fullmatch(
            r"performance gate (?:rejected|requires confirmation for) [1-9][0-9]* regression(?: candidate)?\(s\)", final)),
            "AMD gate receipt disagrees with archive")
    passed = not any(controls.values()) and all(gates[kind] == 0 for kind in d["REQUIRED"])
    need(verdict["passed"] is passed and verdict["releaseAcceptance"] is False, "wrong AMD witness outcome")
    return {"passed": passed, "controls": controls, "gates": gates,
            "diagnostic": {leaf: d["targeted_stock_merge"](read, leaf) for leaf in sorted(set.union(*LEAVES.values()))}}


def summarize(d):
    current = event()
    endpoint = f"repos/{REPO}/actions"
    assets = json.loads(d["output"](ROOT, "gh", "api", f"{endpoint}/runs/{current['run']}/artifacts?per_page=100"))["artifacts"]
    rows, errors = [], []
    for slot in d["SLOTS"]:
        name = f"{NAME}-{current['run']}-{current['attempt']}-slot-{slot}"
        try:
            meta, = [a for a in assets if a["name"] == name and not a["expired"]]
            row = read_witness(d, endpoint, current, slot, meta)
            rows.append(row)
        except (BadZipFile, OSError, RuntimeError, ValueError, KeyError, IndexError, subprocess.SubprocessError) as error:
            errors.append({"slot": slot, "error": str(error)})
    matched = [row for row in rows if row["route"]["matched"]]
    unique = len({row["route"]["boot"] for row in rows}) == len(rows)
    passed = not errors and unique and bool(matched) and all(row["report"]["passed"] for row in matched)
    d["save"](SUMMARY, {"event": current, "binding": SPEC, "slots": rows, "errors": errors,
         "uniqueBoots": unique, "matchedAMD": len(matched), "passed": passed, "releaseAcceptance": False})
    need(passed, "no valid AMD sample, duplicate boot, incomplete archive, or confirmed diagnostic failure")


def read_witness(d, endpoint, current, slot, meta):
    binding = meta["workflow_run"]
    need((binding["id"], binding["head_sha"], binding["repository_id"], binding["head_repository_id"])
         == (current["run"], current["diagnostic"], REPO_ID, REPO_ID), "AMD artifact comes from a different run")
    raw = subprocess.check_output(["gh", "api", f"{endpoint}/artifacts/{meta['id']}/zip"], cwd=ROOT)
    need(len(raw) == meta["size_in_bytes"] and meta["digest"] == "sha256:" + digest(raw), "wrong AMD artifact digest")
    with ZipFile(BytesIO(raw)) as archive:
        names = archive.namelist()
        need(archive.testzip() is None and len(names) == len(set(names))
             and all(re.fullmatch(r"[a-zA-Z0-9._-]+", name) and not name.endswith(".test") for name in names),
             "invalid AMD artifact inventory")
        route = json.loads(archive.read("route.json"))
        need(all(route[key] == value for key, value in current.items()) and route["slot"] == slot
             and isinstance(route["cpu"], str) and bool(route["cpu"])
             and route["matched"] is (route["cpu"] == SPEC["cpu"])
             and re.fullmatch(r"[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}", route["boot"]), "wrong AMD artifact route")
        row = {"route": route, "artifact": meta["id"], "digest": meta["digest"]}
        if route["matched"]:
            row["report"] = verify_scope(d, archive, route)
        else:
            need(names == ["route.json"], "unmatched CPU produced benchmark output")
        return row


if __name__ == "__main__":
    d = driver()
    if sys.argv[1:] == ["--summary"]:
        summarize(d)
    else:
        route = d["route"]()
        if sys.argv[1:] == ["--probe"]:
            EVIDENCE.mkdir(parents=True)
            d["save"](EVIDENCE / "route.json", route)
            with Path(os.environ["GITHUB_OUTPUT"]).open("a") as stream:
                print(f"matched={str(route['matched']).lower()}", file=stream)
        else:
            need(not sys.argv[1:], "unknown AMD diagnostic command")
            capture(d, route)
