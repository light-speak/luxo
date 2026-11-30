#!/usr/bin/env python3
"""Measure exact FileInfo enumeration at Gen replace/8 and Compose repeat/1."""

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
}
ADVISORY = {"schema-error", "blocked-output", "first-new-ignore"}
SAVE_SUITES = ("save", "save-fallback")
FALLBACKS = ("fresh", "live-link", "dangling-link", "reject-directory")


FOCUSED_LEAVES = {"gen": ("replace", 8), "compose": ("repeat", 1)}


def cases(suite):
    phase, count = FOCUSED_LEAVES[suite]
    return {f"{BENCHMARKS[suite]}/{phase}/{count}": True}


def benchmark_filter(suite):
    phase, count = FOCUSED_LEAVES[suite]
    return f"^{BENCHMARKS[suite]}$/^{phase}$/^{count}$"


def input_bytes(manifest, path):
    data = path.read_bytes()
    require(checksum(data) == manifest["inputsSHA256"][path.name], f"wrong diagnostic input {path.name}")
    return data


def checkout_layer(manifest, scope, resources, work):
    project = manifest["product"]
    checkout = ENGINE["checkout"]
    base = resources.enter_context(checkout(work / "base", project["mainBase"]))
    head = resources.enter_context(checkout(work / "gen", project["mainBase"]))
    save_patch = work / "save.patch"
    gen_patch = work / "gen.patch"
    save_patch.write_bytes(gzip.decompress(input_bytes(manifest, HERE / "final-save.patch.gz")))
    gen_patch.write_bytes(gzip.decompress(input_bytes(manifest, HERE / "gen.patch.gz")))
    for patch, key in ((save_patch, "savePatchSHA256"), (gen_patch, "genPatchSHA256")):
        require(checksum(patch.read_bytes()) == project[key], f"wrong product payload {patch.name}")
    for source in (base, head):
        cmd("git", "apply", "--index", "--whitespace=error-all", save_patch, cwd=source)
        require(cmd("git", "write-tree", cwd=source) == project["saveTree"], "wrong Save product tree")
    for source in (base, head) if scope["baseRole"] != "Save" else (head,):
        cmd("git", "apply", "--index", "--whitespace=error-all", gen_patch, cwd=source)
        require(cmd("git", "write-tree", cwd=source) == project["genTree"], "wrong install-first predecessor tree")
    candidate = manifest["candidate"]
    for role, source in ((scope["baseRole"], base), ("Gen", head)):
        if role == "Save":
            continue
        for layer_role, layer in (("Rooted", manifest["rooted"]), ("StageName", manifest["stageName"]),
                                  ("Gen", candidate)):
            layer_patch = work / f"{layer_role}.patch"
            layer_patch.write_bytes(b64decode(layer["patchBase64"], validate=True))
            require(checksum(layer_patch.read_bytes()) == layer["patchSHA256"] and
                    cmd("git", "write-tree", cwd=source) == layer["relativeTo"], "wrong publication layer predecessor")
            cmd("git", "apply", "--index", "--whitespace=error-all", layer_patch, cwd=source)
            require(cmd("git", "write-tree", cwd=source) == layer["tree"], "wrong publication layer tree")
            incremental = cmd("git", "diff", "--cached", "--no-renames", "--name-only",
                              layer["relativeTo"], cwd=source).splitlines()
            require(incremental == layer["paths"], "unexpected publication layer paths")
            if role == layer_role:
                break
    require(cmd("git", "write-tree", cwd=base) == scope["baseTree"], "wrong exact timing base tree")
    for source in (base, head):
        require(cmd("git", "rev-parse", ":go.mod", cwd=source) == project["goModBlob"] and
                cmd("git", "rev-parse", ":go.sum", cwd=source) == project["goSumBlob"],
                "the product arms do not resolve the same root module graph")
        require(checksum((source / ENGINE["FIXTURE"]).read_bytes()) == project["originalSaveFixtureSHA256"],
                "a product arm changed the repository SaveLoad fixture")
    require((base / "cmd/luxo/gen_transaction.go").is_file() == (scope["baseRole"] != "Save") and
            (head / "cmd/luxo/gen_transaction.go").is_file(), "wrong CLI publication subjects")
    paths = cmd("git", "diff", "--cached", "--no-renames", "--name-only", project["saveTree"], cwd=head).splitlines()
    require(paths == project["genPaths"], "unexpected independent Gen paths")
    return {scope["baseRole"]: base, "Gen": head}


def prepare_regression(source, role, manifest):
    overlay = manifest["realRegressionOverlay"]
    patch = b64decode(overlay["patchBase64"], validate=True)
    require(checksum(patch) == overlay["patchSHA256"], "wrong real regression overlay")
    if role != "Gen":
        payload = source.parent / "regression-tests.patch"
        payload.write_bytes(patch)
        cmd("git", "apply", "--check", "--whitespace=error-all", payload, cwd=source)
        cmd("git", "apply", "--whitespace=error-all", payload, cwd=source)
    require(checksum((source / overlay["path"]).read_bytes()) == overlay["fileSHA256"],
            "arms do not compile the same real regression source")
    save(OUT / f"test-overlay-{role}.json", {"productionTreeBeforeOverlay":
         manifest["candidate"]["tree"] if role == "Gen" else manifest["candidate"]["relativeTo"],
         "testOverlaySHA256": overlay["patchSHA256"], "fileSHA256": overlay["fileSHA256"],
         "baselineWorktreeIncludesTestOnlyOverlay": role != "Gen"})


def compile_cli(source, role, tools, manifest, suite):
    prepare_regression(source, role, manifest)
    cli, pg = source / "cmd/luxo", source / "pkg/lux/pg"
    suites = {"single-new-file": ("single-new-file-bench",), "changed": ("changed-outputs",)}
    for fixture in suites.get(suite, ("gen-bench", "compose-bench")):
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


def functional_preflight(programs, sources, disk, cpu):
    replacement = "TestGenerationPublicationPreservesPrivateRecordReplacedDuringCleanup"
    directory = "TestGenerationPublicationRejectsDirectoryRecordBeforePruning"
    evidence = {}
    for role, binary in programs.items():
        names = (replacement, directory)
        pattern = "^(?:" + "|".join(re.escape(name) for name in names) + ")$"
        arguments = ["-test.run=" + pattern, "-test.bench=^$", "-test.count=1", "-test.cpu=1", "-test.v"]
        command = ["taskset", "-c", str(cpu), binary, *arguments]
        proc = subprocess.run(command, cwd=sources[role] / "cmd/luxo",
                              env={**os.environ, "TMPDIR": str(disk)}, text=True,
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        (OUT / f"functional-{role}.txt").write_text(proc.stdout)
        passed = set(re.findall(r"^--- PASS: (\S+) \(", proc.stdout, re.MULTILINE))
        require(proc.returncode == 0 and passed == set(names) and "--- SKIP:" not in proc.stdout and
                "PASS" in proc.stdout.splitlines(), f"real directory regression failed or skipped for {role}")
        evidence[role] = {"tests": names, "command": [str(value) for value in command],
                          "exit": proc.returncode, "binarySHA256": checksum(binary.read_bytes())}
    save(OUT / "functional.json", evidence)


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
    arguments = ["-test.run=^$", f"-test.bench={benchmark_filter(suite)}", f"-test.benchtime={iterations}x",
                 "-test.count=1", "-test.cpu=1", "-test.benchmem"]
    directory = source if suite in SAVE_SUITES else source / "cmd/luxo"
    proc = subprocess.run(["taskset", "-c", str(cpu), binary, *arguments], cwd=directory,
                          env={**os.environ, "TMPDIR": str(disk)}, text=True, stdout=subprocess.PIPE,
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


def evaluate(suite, scope, tools, programs, sources, disk, cpu, mount):
    gate, decision = ENGINE["gate"], ENGINE["evaluate"]
    controls, comparison = {}, {}
    base_role, candidate_role = sources
    roles = (base_role, candidate_role)
    schedules = (("AA", (base_role, base_role)), ("primary", roles),
                 ("GG", (candidate_role, candidate_role)), ("confirmation", roles))
    for label, roles in schedules:
        data = collect(label, roles, suite, programs, sources, disk, cpu, mount)
        comparison[label] = gate(tools, label, data)
        if roles[0] == roles[1]:
            reverse = gate(tools, label + "-reverse", data[::-1])
            controls[label] = {"forward": decision(tools, label, comparison[label]),
                               "reverse": decision(tools, label + "-reverse", reverse)}
    code = decision(tools, "exact-incremental", comparison["primary"], comparison["confirmation"])
    passed = not any(status for pair in controls.values() for status in pair.values())
    save(OUT / "result.json", {"suite": suite, "comparison": scope, "cases": cases(suite), "strictGateExit": code,
                               "controls": controls, "controlsPassed": passed, "approvalApplied": False})
    return 0 if code == 0 and passed else 1


def run():
    manifest = json.loads((HERE / "binding.json").read_text())
    require(checksum(Path(__file__).read_bytes()) == manifest["diagnosticRunnerSHA256"], "wrong exact diagnostic runner")
    suite = os.environ["ATOMIC_TIMING_SUITE"]
    scope_name = os.environ["ATOMIC_TIMING_COMPARISON"]
    scope = manifest["comparisonScopes"][scope_name]
    require(suite in BENCHMARKS and suite in scope["suites"], "wrong suite for comparison")
    require(scope["baseRole"] == {"release": "Save", "rooted": "Rooted", "stage-name": "StageName"}[scope_name],
            "unexpected comparison role")
    go = json.loads(cmd("go", "env", "-json", *manifest["go"]))
    require(go == manifest["go"] and os.environ["GOMAXPROCS"] == "1" and not os.getenv("GOFLAGS"),
            "wrong native timing environment")
    revision = os.environ["GITHUB_SHA"]
    expected = manifest["event"]
    require((os.environ["GITHUB_REPOSITORY"], os.environ["GITHUB_REF"], os.environ["GITHUB_EVENT_NAME"]) ==
            (expected["repository"], expected["ref"], expected["event"]), "unexpected workflow event")
    require(cmd("git", "rev-parse", "HEAD") == revision, "wrong diagnostic checkout")
    header = cmd("git", "cat-file", "-p", "HEAD").split("\n\n", 1)[0]
    require([line for line in header.splitlines() if line.startswith("parent ")] ==
            ["parent " + expected["parent"]], "wrong diagnostic parent")
    input_bytes(manifest, SHARED / "run.py")
    project = manifest["product"]
    cmd("git", "fetch", "--depth=1", "--no-tags", "origin", project["mainBase"])
    require(cmd("git", "rev-parse", "FETCH_HEAD") == project["mainBase"] and
            cmd("git", "rev-parse", "FETCH_HEAD^{tree}") == project["mainTree"], "wrong exact base")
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
        save(OUT / "source.json", {**manifest, "suite": suite, "comparison": scope_name, "workflow": revision,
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
            programs = {role: compile_cli(source, role, tools, manifest, suite) for role, source in sources.items()}
        digests = {role: checksum(binary.read_bytes()) for role, binary in programs.items()}
        require(len(set(digests.values())) == 2, "expected distinct exact-arms benchmark binaries")
        save(OUT / "binary-sha256.json", digests)
        functional_preflight(programs, sources, disk, cpu)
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
