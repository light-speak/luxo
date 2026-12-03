#!/usr/bin/env python3
"""Measure exact atomic Gen source comparisons with the original strict protocol."""

from base64 import b64decode
from contextlib import ExitStack
import gzip
import json
import math
import os
from pathlib import Path
import re
import runpy
import statistics
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
SHARED = HERE.parent / "diagnose-atomic-save-linux-cost"
ENGINE = runpy.run_path(str(SHARED / "run.py"))
ROOT, OUT = ENGINE["ROOT"], ENGINE["OUT"]
require, checksum, save, cmd = (ENGINE[name] for name in ("require", "checksum", "save", "cmd"))
PAIRS, UNITS = ENGINE["PAIRS"], ENGINE["UNITS"]
MODULE = "github.com/light-speak/luxo"
PHASES = {
    "gen": ("first", "replace", "schema-error"),
    "compose": ("first", "repeat", "blocked-output", "first-new-ignore"),
}
BENCHMARKS = {
    "save": "BenchmarkSaveLoad",
    "save-fallback": "BenchmarkSaveTargetFallback",
    "gen": "BenchmarkCLIGenerationPublicationAudit",
    "compose": "BenchmarkCLIComposePublicationAudit",
    "single-new-file": "BenchmarkGenerationPublicationSingleNewFile",
    "changed": "BenchmarkAtomicPublicationChangedOutputs",
    "zero": "BenchmarkAtomicPublicationZeroModules",
    "directory": "BenchmarkAtomicGenerationDirectoryChange",
}
ADVISORY = {"schema-error", "blocked-output", "first-new-ignore"}
SAVE_SUITES = ("save", "save-fallback")
FALLBACKS = ("fresh", "live-link", "dangling-link", "reject-directory")
ACTIVE_EQUIVALENT = False
ACTIVE_CASES = None
ACTIVE_CHANGED_KIND = None
ACTIVE_COMPOSE_MODES = {}


def all_cases(suite):
    bench = BENCHMARKS[suite]
    if suite in ("save", "single-new-file"):
        return {bench: True}
    if suite == "save-fallback":
        return {f"{bench}/{leaf}": True for leaf in FALLBACKS}
    if suite == "directory":
        return {f"{bench}/{count}": True for count in (1, 8)}
    if suite == "zero":
        return {f"{bench}/{kind}/{phase}/0": True for kind, phases in (("gen", ("first", "replace")), ("compose", ("first", "repeat"))) for phase in phases}
    if suite == "changed":
        kinds = (ACTIVE_CHANGED_KIND,) if ACTIVE_CHANGED_KIND else ("gen", "compose")
        return {f"{bench}/{kind}/{count}": True for kind in kinds for count in (1, 8)}
    return {f"{bench}/{phase}/{count}": (phase not in ADVISORY or ACTIVE_EQUIVALENT)
            for count in (1, 8) for phase in PHASES[suite]}


def cases(suite):
    inventory = all_cases(suite)
    if ACTIVE_CASES is None:
        return inventory
    selected = ACTIVE_CASES[suite]
    require(isinstance(selected, list) and len(selected) == 1 and selected[0] in inventory,
            "short profile must select one existing leaf")
    return {selected[0]: inventory[selected[0]]}


def configure_profile(manifest, scope, suite):
    name = os.environ.get("ATOMIC_TIMING_PROFILE", "short")
    profile = manifest["caseProfiles"][name]
    require(suite in BENCHMARKS and suite in scope["suites"] and suite in profile["suites"],
            "wrong suite for comparison or profile")
    global ACTIVE_EQUIVALENT, ACTIVE_CASES, ACTIVE_CHANGED_KIND
    ACTIVE_EQUIVALENT, ACTIVE_CASES = scope["equivalentAllLeaves"], profile["cases"]
    ACTIVE_CHANGED_KIND = scope.get("changedKind")
    require(ACTIVE_CHANGED_KIND in (None, "gen", "compose"), "invalid changed-output scope")
    cases(suite)
    return name


def benchmark_pattern(suite):
    if ACTIVE_CASES is None:
        if suite == "changed" and ACTIVE_CHANGED_KIND:
            return f"^{BENCHMARKS[suite]}$/^{ACTIVE_CHANGED_KIND}$"
        return f"^{BENCHMARKS[suite]}$"
    return "/".join("^" + re.escape(part) + "$" for part in next(iter(cases(suite))).split("/"))


def input_bytes(manifest, path):
    data = path.read_bytes()
    require(checksum(data) == manifest["inputsSHA256"][path.name], f"wrong diagnostic input {path.name}")
    return data


def checkout_layer(manifest, scope, resources, work):
    project = manifest["product"]
    sources = {}
    fetched = {project["mainBase"]}
    for role, arm_name in ((scope["baseRole"], scope["baseArm"]), ("Gen", scope["candidateArm"])):
        arm = manifest["sourceArms"][arm_name]
        revision = arm.get("commit", project["mainBase"])
        compare_base = arm.get("compareBase", project["mainBase"])
        for commit in (revision, compare_base):
            if commit not in fetched:
                require(re.fullmatch(r"[a-f0-9]{40}", commit) is not None, "invalid published source SHA")
                cmd("git", "fetch", "--depth=1", "--no-tags", "origin", commit)
                require(cmd("git", "rev-parse", "FETCH_HEAD") == commit, "wrong published source SHA")
                fetched.add(commit)
        source = resources.enter_context(ENGINE["checkout"](work / role.ljust(4, "_"), revision))
        if "commit" in arm:
            header = cmd("git", "cat-file", "-p", "HEAD", cwd=source).split("\n\n", 1)[0]
            require("bundle" not in arm and cmd("git", "rev-parse", "HEAD", cwd=source) == revision and
                    [line[7:] for line in header.splitlines() if line.startswith("parent ")] == arm["parents"],
                    "published source commit or parent mismatch")
        if "bundle" in arm:
            raw = gzip.decompress(input_bytes(manifest, HERE / arm["bundle"]))
            require(checksum(raw) == arm["patchSHA256"], "wrong exact source payload")
            patch = work / (role + ".patch")
            patch.write_bytes(raw)
            cmd("git", "apply", "--index", "--whitespace=error-all", patch, cwd=source)
        require(cmd("git", "write-tree", cwd=source) == arm["tree"], "wrong exact source tree")
        require(cmd("git", "diff", "--cached", "--no-renames", "--name-only", compare_base, cwd=source).splitlines() == arm["paths"], "source payload crossed its scope")
        require(cmd("git", "rev-parse", ":go.mod", cwd=source) == arm["goModBlob"] and
                cmd("git", "rev-parse", ":go.sum", cwd=source) == arm["goSumBlob"], "source module binding changed")
        require(checksum((source / ENGINE["FIXTURE"]).read_bytes()) == project["originalSaveFixtureSHA256"], "original fixture drift")
        sources[role] = source
    require(manifest["sourceArms"][scope["baseArm"]]["tree"] == scope["baseTree"], "wrong comparison baseline")
    require(len({len(os.fsencode(path)) for path in sources.values()}) == 1, "unequal benchmark source path lengths")
    return sources


def compile_cli(source, role, tools, manifest, suite, published=False):
    cli, pg = source / "cmd/luxo", source / "pkg/lux/pg"
    suites = {"single-new-file": ("single-new-file-bench",), "changed": ("gen-bench", "compose-bench", "changed-outputs"),
              "zero": ("gen-bench", "compose-bench", "changed-outputs", "zero-modules"),
              "directory": ("gen-bench", "compose-bench", "changed-outputs", "directory-change")}
    fixtures = suites["changed"] if published else suites.get(suite, ("gen-bench", "compose-bench"))
    for fixture in fixtures:
        path = cli / f"incremental_{fixture.replace('-', '_')}_test.go"
        require(not path.exists(), f"benchmark fixture would overwrite {path.name}")
        path.write_bytes(input_bytes(manifest, HERE / f"{fixture}.go.txt"))
    workspace = tools / f"{role}.work"
    root, cli_use, pg_use = (json.dumps(str(path)) for path in (source, cli, pg))
    workspace.write_text(f"""go 1.27.4
use (
  {root}
  {cli_use}
  {pg_use}
)
replace (
  {MODULE} v1.0.0-beta.1 => {root}
  {MODULE}/pkg/lux/pg v1.0.0-beta.1 => {pg_use}
)
""")
    env = {**os.environ, "GOWORK": str(workspace)}
    for module, expected in ((MODULE, source), (MODULE + "/pkg/lux/pg", pg)):
        actual = cmd("go", "list", "-m", "-f", "{{.Dir}}", module, cwd=cli, env=env)
        require(Path(actual).resolve() == expected.resolve(), f"CLI build did not use local {module}")
    binary = tools / role
    cmd("go", "test", "-mod=readonly", "-c", "-p=1", "-trimpath", "-o", binary, ".", cwd=cli, env=env)
    return binary


def parse_output(raw, suite, iterations):
    inventory = cases(suite)
    package = MODULE + ("/pkg/lockfile" if suite in SAVE_SUITES else "/cmd/luxo")
    lines = raw.splitlines()
    metadata = ["goos: linux", "goarch: amd64", f"pkg: {package}"]
    require(all(line in lines for line in (*metadata, "PASS")), f"wrong {suite} benchmark identity")
    metrics, strict = {}, []
    for line in lines:
        if not line.startswith("Benchmark"):
            continue
        fields = line.split()
        name = re.sub(r"-1$", "", fields[0])
        require(name in inventory and name not in metrics, f"unexpected or duplicate leaf {name}")
        require(len(fields) == 8 and fields[1] == str(iterations) and set(fields[3::2]) == set(UNITS),
                f"wrong measurement protocol in {name}")
        values = {unit: float(value) for unit, value in zip(fields[3::2], fields[2::2])}
        require(all(math.isfinite(value) and value >= 0 for value in values.values()) and values["ns/op"] > 0,
                f"invalid metrics in {name}")
        metrics[name] = values
        if inventory[name]:
            strict.append(line)
    require(metrics.keys() == inventory.keys(), f"missing {suite} benchmark leaves")
    return metrics, "\n".join((*metadata, *strict)) + "\n"


def measure(role, suite, binary, source, disk, cpu, output):
    iterations = 100 if suite in SAVE_SUITES else 3
    arguments = ["-test.run=^$", f"-test.bench={benchmark_pattern(suite)}", f"-test.benchtime={iterations}x",
                 "-test.count=1", "-test.cpu=1", "-test.benchmem"]
    directory = source if suite in SAVE_SUITES else source / "cmd/luxo"
    env = {**os.environ, "TMPDIR": str(disk)}
    if role in ACTIVE_COMPOSE_MODES:
        env["LUXO_DIAGNOSTIC_COMPOSE_MODE"] = ACTIVE_COMPOSE_MODES[role]
    proc = subprocess.run(["taskset", "-c", str(cpu), binary, *arguments], cwd=directory,
                          env=env, text=True, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT)
    output.write_text(proc.stdout)
    require(proc.returncode == 0, f"{suite} {role} benchmark assertions failed: {output.name}")
    return parse_output(proc.stdout, suite, iterations)


def collect(label, roles, suite, programs, sources, disk, cpu, mount):
    directory = OUT / label
    directory.mkdir()
    datasets = [directory / "first.txt", directory / "second.txt"]
    records = []
    for pair in range(1, PAIRS + 1):
        order = (0, 1) if pair % 2 else (1, 0)
        rows = {}
        for arm in order:
            role = roles[arm]
            require(ENGINE["mount_identity"](disk) == mount, "benchmark filesystem changed")
            output = directory / f"{pair:02}-{arm}.raw.txt"
            rows[arm], gate_rows = measure(role, suite, programs[role], sources[role], disk, cpu, output)
            with datasets[arm].open("a") as stream:
                stream.write(gate_rows)
        delta = {case: {unit: rows[1][case][unit] - rows[0][case][unit] for unit in UNITS} for case in cases(suite)}
        records.append({"order": order, "first": rows[0], "second": rows[1], "delta": delta})
    require(ENGINE["mount_identity"](disk) == mount, "benchmark filesystem changed")
    save(directory / "paired.json", {"roles": roles, "samples": records})
    summary = {}
    for case, strict in cases(suite).items():
        summary[case] = {"strictComparator": strict, "metrics": {}}
        for unit in UNITS:
            values = [record["delta"][case][unit] for record in records]
            summary[case]["metrics"][unit] = {"median": statistics.median(values), "maxPositive": max(0, *values)}
    save(directory / "summary.json", summary)
    return datasets


def validate_self_control(label, status):
    if status == 0:
        return
    output = (OUT / f"{label}.gate.txt").read_text()
    require(re.search(r"^performance gate requires confirmation for [1-9][0-9]* regression candidate\(s\)$",
                      output, re.MULTILINE) is not None, f"{label}: invalid self-control input")


def evaluate(suite, scope, tools, programs, sources, disk, cpu, mount):
    gate, decision = ENGINE["gate"], ENGINE["evaluate"]
    controls, confirmation_controls, comparison = {}, {}, {}
    base_role, candidate_role = sources
    roles = (base_role, candidate_role)
    schedules = (("AA", (base_role, base_role)), ("primary", roles),
                 ("GG", (candidate_role, candidate_role)), ("confirmation", roles))
    for label, roles in schedules:
        data = collect(label, roles, suite, programs, sources, disk, cpu, mount)
        comparison[label] = gate(tools, label, data)
        if roles[0] == roles[1]:
            reverse_label = label + "-reverse"
            reverse = gate(tools, reverse_label, data[::-1])
            controls[label] = {"forward": decision(tools, label, comparison[label]),
                               "reverse": decision(tools, reverse_label, reverse)}
            validate_self_control(label, controls[label]["forward"])
            validate_self_control(reverse_label, controls[label]["reverse"])
    # Preserve the original control/product schedule. Only an isolated
    # self-control signal requests a fresh, bidirectional control block.
    for label, role in (("AA", base_role), ("GG", candidate_role)):
        if not any(controls[label].values()):
            continue
        second = label + "-control-confirmation"
        repeated = collect(second, (role, role), suite, programs, sources, disk, cpu, mount)
        continued = decision(tools, second, gate(tools, second, repeated))
        second_reverse = second + "-reverse"
        reversed_status = decision(tools, second_reverse, gate(tools, second_reverse, repeated[::-1]))
        validate_self_control(second, continued)
        validate_self_control(second_reverse, reversed_status)
        confirmation_controls[label] = {"forward": continued, "reverse": reversed_status}
    code = decision(tools, "exact-incremental", comparison["primary"], comparison["confirmation"])
    passed = not any(status for label, pair in controls.items()
                     for status in confirmation_controls.get(label, pair).values())
    save(OUT / "result.json", {"suite": suite, "comparison": scope, "cases": cases(suite), "strictGateExit": code,
                               "controls": controls, "controlConfirmations": confirmation_controls,
                               "controlsPassed": passed, "approvalApplied": False})
    return 0 if code == 0 and passed else 1


def event(manifest):
    revision = os.environ["GITHUB_SHA"]
    expected = manifest["event"]
    require((os.environ["GITHUB_REPOSITORY"], os.environ["GITHUB_REF"], os.environ["GITHUB_EVENT_NAME"]) ==
            (expected["repository"], expected["ref"], expected["event"]), "unexpected workflow event")
    require(os.environ["GITHUB_EVENT_NAME"] in ("push", "workflow_dispatch"), "wrong diagnostic event")
    require(cmd("git", "rev-parse", "HEAD") == revision, "wrong diagnostic checkout")
    header = cmd("git", "cat-file", "-p", "HEAD").split("\n\n", 1)[0]
    require([line for line in header.splitlines() if line.startswith("parent ")] ==
            ["parent " + expected["parent"]], "wrong diagnostic parent")
    input_bytes(manifest, SHARED / "run.py")
    project = manifest["product"]
    cmd("git", "fetch", "--depth=1", "--no-tags", "origin", project["mainBase"])
    require(cmd("git", "rev-parse", "FETCH_HEAD") == project["mainBase"] and
            cmd("git", "rev-parse", "FETCH_HEAD^{tree}") == project["mainTree"], "wrong exact base")
    return revision


def verify_published_cli(scope, programs, sources, cpu, disk):
    for role, program in programs.items():
        env = {**os.environ, "TMPDIR": str(disk), "LUXO_DIAGNOSTIC_COMPOSE_MODE": ACTIVE_COMPOSE_MODES[role]}
        expected = f"TestAtomicPublicationChangesExistingOutputs/{scope['changedKind']}"
        test_pattern = "/".join("^" + part + "$" for part in expected.split("/"))
        check = subprocess.run(["taskset", "-c", str(cpu), program, "-test.v", "-test.count=1",
                                "-test.timeout=3m", "-test.run=" + test_pattern],
                               cwd=sources[role] / "cmd/luxo", env=env, stdout=subprocess.PIPE,
                               stderr=subprocess.STDOUT, text=True, timeout=195)
        (OUT / (role + "-published-cli.log")).write_text(check.stdout)
        require(check.returncode == 0 and re.search(r"^\s*--- PASS: " + re.escape(expected) + r" \(",
                                                     check.stdout, re.MULTILINE) is not None,
                f"{role} did not pass the exact CLI changed-output witness")


def run():
    manifest = json.loads((HERE / "binding.json").read_text())
    require(checksum(Path(__file__).read_bytes()) == manifest["diagnosticRunnerSHA256"], "wrong exact diagnostic runner")
    suite = os.environ["ATOMIC_TIMING_SUITE"]
    scope_name = os.environ["ATOMIC_TIMING_COMPARISON"]
    scope = manifest["comparisonScopes"][scope_name]
    profile_name = configure_profile(manifest, scope, suite)
    if "fixtureSuffixWidth" in scope:
        require(os.environ.get("LUXO_DIAGNOSTIC_FIXTURE_WIDTH") == str(scope["fixtureSuffixWidth"]),
                "wrong controlled benchmark fixture width")
    require(scope["baseArm"] in manifest["sourceArms"] and scope["candidateArm"] in manifest["sourceArms"], "wrong exact source arms")
    published = scope.get("publishedHeads", False)
    if published:
        for role, arm_name in ((scope["baseRole"], scope["baseArm"]), ("Gen", scope["candidateArm"])):
            arm = manifest["sourceArms"][arm_name]
            require("commit" in arm and arm["composeMode"] in ("0", "1"), "invalid published CLI fixture mode")
            ACTIVE_COMPOSE_MODES[role] = arm["composeMode"]
    go = json.loads(cmd("go", "env", "-json", *manifest["go"]))
    require(go == manifest["go"] and os.environ["GOMAXPROCS"] == "1" and not os.getenv("GOFLAGS"),
            "wrong native timing environment")
    revision = event(manifest)
    cpu = min(os.sched_getaffinity(0))
    with TemporaryDirectory(prefix="atomic-gen-incremental-", dir=ROOT / ".tmp") as tmp, ExitStack() as resources:
        work = Path(tmp)
        sources = checkout_layer(manifest, scope, resources, work)
        baseline = sources[scope["baseRole"]]
        disk, tools = work / "measurements", work / "tools"
        disk.mkdir()
        tools.mkdir()
        mount = ENGINE["mount_identity"](disk)
        require(all(ENGINE["mount_identity"](path) == mount for path in (*sources.values(), tools, OUT)),
                "benchmark sources, binaries and scratch must share one disk mount")
        save(OUT / "source.json", {**manifest, "suite": suite, "comparison": scope_name, "workflow": revision, "profile": profile_name,
                                   "runID": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
                                   "cpuAffinity": cpu, "filesystem": mount, "uname": cmd("uname", "-a")})
        cmd("go", "build", "-p=1", "-o", tools / "benchgate", "./scripts/benchgate", cwd=baseline)
        cmd("go", "install", ENGINE["BENCHSTAT"], cwd=baseline, env={**os.environ, "GOBIN": str(tools)})
        if suite == "save":
            fixture = input_bytes(manifest, SHARED / "checked-save-bench.go.txt")
            programs = {role: ENGINE["compile_benchmark"](source, role, tools, {ENGINE["FIXTURE"]: fixture})
                        for role, source in sources.items()}
        elif suite == "save-fallback":
            fixture = input_bytes(manifest, HERE / "fallback.go.txt")
            programs = {}
            for role, source in sources.items():
                path = source / "pkg/lockfile/incremental_save_fallback_bench_test.go"
                require(not path.exists(), "fallback fixture would overwrite existing tests")
                path.write_bytes(fixture)
                programs[role] = ENGINE["compile_benchmark"](source, role, tools, {})
        else:
            programs = {role: compile_cli(source, role, tools, manifest, suite, published)
                        for role, source in sources.items()}
        digests = {role: checksum(binary.read_bytes()) for role, binary in programs.items()}
        require(len(set(digests.values())) == 2, "expected distinct exact-arms benchmark binaries")
        save(OUT / "binary-sha256.json", digests)
        if published:
            verify_published_cli(scope, programs, sources, cpu, disk)
        code = evaluate(suite, scope_name, tools, programs, sources, disk, cpu, mount)
        require(digests == {role: checksum(binary.read_bytes()) for role, binary in programs.items()},
                "benchmark binaries changed during measurement")
        return code


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
