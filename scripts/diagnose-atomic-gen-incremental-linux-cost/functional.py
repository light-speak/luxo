#!/usr/bin/env python3
"""Run native Linux source/ACL/identity checks separately from timing hosts."""
from contextlib import ExitStack
import json
import os
from pathlib import Path
import re
import runpy
import subprocess
import sys
from tempfile import TemporaryDirectory

HERE = Path(__file__).resolve().parent
D = runpy.run_path(str(HERE / "run.py"))
ROOT, OUT = D["ROOT"], D["OUT"]
require, checksum, cmd, save = (D[name] for name in ("require", "checksum", "cmd", "save"))


def unit_passes(raw, required):
    rows = [json.loads(line) for line in raw.splitlines() if line.startswith("{")]
    passed = {(row["Package"], row["Test"]) for row in rows if row.get("Action") == "pass" and "Test" in row}
    require(required <= passed, "missing native source/ACL PASS proofs")
    return passed


def cli_passes(raw, names):
    passed = {line.strip().split()[2] for line in raw.splitlines() if line.strip().startswith("--- PASS: ")}
    require(set(names) <= passed, "missing native CLI PASS proofs")
    return passed


def validate_inventory_coverage(source, raw, binding):
    require(raw.startswith("mode: set\n"), "wrong native inventory coverage mode")
    package = "github.com/light-speak/luxo/cmd/luxo/"
    rows = {}
    pattern = re.compile(r"(.+\.go):(\d+)\.\d+,(\d+)\.\d+ (\d+) (\d+)")
    for line in raw.splitlines()[1:]:
        match = pattern.fullmatch(line)
        require(match is not None, "malformed native coverage row")
        path, first, last, statements, hits = match.groups()
        name = path.removeprefix(package)
        rows.setdefault(name, []).append((int(first), int(last), int(statements), int(hits), line))
    full = {}
    for name, expected in binding["fullFiles"].items():
        selected = rows.get(name, [])
        require(selected and len({r[4] for r in selected}) == len(selected), "missing or duplicate inventory coverage")
        total = sum(r[2] for r in selected)
        covered = sum(r[2] for r in selected if r[3] > 0)
        require(total == covered == expected, f"uncovered native inventory statements {name}")
        full[name] = {"covered": covered, "total": total, "blocks": [r[4] for r in selected]}
    anchors = {}
    for name, values in binding["anchors"].items():
        code = (source / "cmd/luxo" / name).read_text().splitlines()
        for value in values:
            lines = [i for i, text in enumerate(code, 1) if text.strip() == value]
            require(len(lines) == 1, "missing or ambiguous native owner anchor")
            positive = [r[4] for r in rows.get(name, []) if r[0] <= lines[0] <= r[1] and r[2] > 0 and r[3] > 0]
            require(positive, f"uncovered native owner/cleanup anchor {value}")
            anchors[value] = positive
    return {"fullFiles": full, "anchors": anchors}


def collect_inventory_coverage(source, tools, work, manifest):
    binding = manifest["nativeInventoryCoverage"]
    require(cmd("git", "write-tree", cwd=source) == binding["candidateTree"], "wrong inventory coverage tree")
    for name, blob in binding["sourceBlobs"].items():
        require(cmd("git", "rev-parse", ":cmd/luxo/" + name, cwd=source) == blob, "wrong inventory coverage source")
    env = {**os.environ, "GOWORK": str(tools / "Gen.work"), "TMPDIR": str(work)}
    actual_go = json.loads(cmd("go", "env", "-json", *binding["go"], cwd=source / "cmd/luxo", env=env))
    require(actual_go == manifest["go"] == binding["go"], "inventory coverage toolchain drift")
    pattern = "^(" + "|".join(re.escape(n) for n in binding["requiredTests"]) + ")$"
    coverage = OUT / "native-inventory.cover"
    args = ["go", "test", "-mod=readonly", "-p=1", "-json", "-count=1", "-timeout=3m",
            "-run=" + pattern, "-coverprofile=" + str(coverage), "."]
    save(OUT / "inventory-command.json", {"argv": args, "cwd": str(source / "cmd/luxo"),
                                         "actualGo": actual_go, "sourceTree": binding["candidateTree"],
                                         "separateInstrumentedBinary": True, "performanceMeasured": False})
    result = subprocess.run(args, cwd=source / "cmd/luxo", env=env, text=True,
                            stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (OUT / "native-inventory.jsonl").write_text(result.stdout)
    require(result.returncode == 0, "native inventory coverage tests failed; preserve raw")
    events = [json.loads(line) for line in result.stdout.splitlines() if line.startswith("{")]
    require(events and all(row.get("Package") == "github.com/light-speak/luxo/cmd/luxo" for row in events), "wrong inventory coverage package")
    require(not any(row.get("Action") in ("fail", "skip") for row in events), "native inventory coverage failed or skipped")
    passed = {row["Test"] for row in events if row.get("Action") == "pass" and "Test" in row}
    require(set(binding["requiredTests"]) <= passed, "missing native inventory coverage PASS")
    require(any(row.get("Action") == "pass" and "Test" not in row for row in events), "missing inventory package PASS")
    proof = validate_inventory_coverage(source, coverage.read_text(), binding)
    require(cmd("git", "write-tree", cwd=source) == binding["candidateTree"], "inventory source index drift")
    save(OUT / "native-inventory-result.json", {**proof, "requiredPassed": binding["requiredTests"],
                                             "sourceTree": binding["candidateTree"], "actualGo": actual_go,
                                             "performanceMeasured": False})
    return proof


def validate_observed_sync_coverage(source, raw, binding):
    require(raw.startswith("mode: set\n"), "wrong observed sync coverage mode")
    package = "github.com/light-speak/luxo/internal/filepublish/"
    rows = {}
    pattern = re.compile(r"(.+\.go):(\d+)\.\d+,(\d+)\.\d+ (\d+) (\d+)")
    for line in raw.splitlines()[1:]:
        match = pattern.fullmatch(line)
        require(match is not None, "malformed observed sync coverage row")
        path, first, last, statements, hits = match.groups()
        require(path.startswith(package), "wrong observed sync coverage package")
        name = path.removeprefix(package)
        rows.setdefault(name, []).append((int(first), int(last), int(statements), int(hits), line))
    scopes = {}
    for name, scope in binding["sections"].items():
        first, last = scope["lineRange"]
        code = (source / "internal/filepublish" / scope["file"]).read_text().splitlines()
        require(code[first - 1].startswith("func " + scope["function"] + "("), "wrong observed sync function")
        selected = [row for row in rows.get(scope["file"], []) if first <= row[0] and row[1] <= last]
        require(selected and len(selected) == len({row[4] for row in selected}), "missing or duplicate observed sync coverage")
        for anchor in scope["expectedCoverageLines"]:
            require(any(row[0] <= anchor <= row[1] for row in selected), "missing observed sync branch")
        uncovered = [row[4] for row in selected if row[2] and not row[3]]
        scopes[name] = {"blocks": [row[4] for row in selected], "uncoveredBlocks": uncovered,
                        "statements": sum(row[2] for row in selected),
                        "coveredStatements": sum(row[2] for row in selected if row[3])}
    return {"scopes": scopes, "coverageComplete": all(not row["uncoveredBlocks"] for row in scopes.values())}


def collect_observed_sync_coverage(source, work, manifest):
    binding = manifest["nativeObservedSyncCoverage"]
    require(cmd("git", "write-tree", cwd=source) == binding["candidateTree"], "wrong observed sync source tree")
    for name, blob in binding["sourceBlobs"].items():
        require(cmd("git", "rev-parse", ":internal/filepublish/" + name, cwd=source) == blob,
                "wrong observed sync source blob")
    env = {**os.environ, "GOWORK": "off", "TMPDIR": str(work)}
    actual_go = json.loads(cmd("go", "env", "-json", *manifest["go"], cwd=source, env=env))
    require(actual_go == manifest["go"], "wrong observed sync native toolchain")
    coverage = OUT / "native-observed-sync.cover"
    args = ["go", "test", "-mod=readonly", "-p=1", "-json", "-count=1", "-timeout=3m",
            "-coverprofile=" + str(coverage), "./internal/filepublish"]
    save(OUT / "observed-sync-command.json", {"argv": args, "cwd": str(source), "actualGo": actual_go,
            "sourceTree": binding["candidateTree"], "separateInstrumentedBinary": True, "performanceMeasured": False})
    result = subprocess.run(args, cwd=source, env=env, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (OUT / "native-observed-sync.jsonl").write_text(result.stdout)
    require(result.returncode == 0, "observed sync coverage failed; preserve raw")
    events = [json.loads(line) for line in result.stdout.splitlines() if line.startswith("{")]
    package = "github.com/light-speak/luxo/internal/filepublish"
    require(events and all(row.get("Package") == package for row in events), "wrong observed sync package")
    require(not any(row.get("Action") in {"fail", "skip"} for row in events), "observed sync coverage failed or skipped")
    passed = {row["Test"] for row in events if row.get("Action") == "pass" and "Test" in row}
    require(set(binding["requiredTests"]) <= passed, "missing observed sync coverage PASS")
    require(any(row.get("Action") == "pass" and "Test" not in row for row in events), "missing observed sync package PASS")
    proof = validate_observed_sync_coverage(source, coverage.read_text(), binding)
    save(OUT / "native-observed-sync-coverage.json", {**proof, "sourceTree": binding["candidateTree"],
         "sourceBlobs": binding["sourceBlobs"], "requiredPassed": binding["requiredTests"],
         "descriptorFaultModes": binding["descriptorFaultModes"], "actualGo": actual_go,
         "separateInstrumentedBinary": True, "performanceMeasured": False})
    require(proof["coverageComplete"], "observed sync physical branches missing; preserve raw")
    require(cmd("git", "write-tree", cwd=source) == binding["candidateTree"], "observed sync source index drift")
    return proof


def run():
    manifest = json.loads((HERE / "binding.json").read_text())
    require(checksum(Path(__file__).read_bytes()) == manifest["functionalRunnerSHA256"], "wrong functional runner")
    require(checksum((HERE / "run.py").read_bytes()) == manifest["diagnosticRunnerSHA256"], "wrong timing runner")
    go = json.loads(cmd("go", "env", "-json", *manifest["go"]))
    require(go == manifest["go"] and os.environ["GOMAXPROCS"] == "1" and not os.getenv("GOFLAGS"), "wrong native functional environment")
    revision = D["event"](manifest)
    scope = manifest["comparisonScopes"]["structure-parent"]
    with TemporaryDirectory(prefix="atomic-gen-fstat-functional-", dir=ROOT / ".tmp") as tmp, ExitStack() as resources:
        work = Path(tmp)
        sources = D["checkout_layer"](manifest, scope, resources, work)
        source = sources["Gen"]
        save(OUT / "source.json", {**manifest, "workflow": revision, "nativeFunctionalOnly": True,
                                  "runID": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"]})
        args = ["go", "test", "-mod=readonly", "-p=1", "-json", "-count=1", "-timeout=3m", "./internal/filepublish", "./pkg/lockfile"]
        result = subprocess.run(args, cwd=source, text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        (OUT / "native-unit.jsonl").write_text(result.stdout)
        require(result.returncode == 0, "native source/ACL checks failed")
        required = {(package, name) for package, names in manifest["nativeFunctional"]["unit"].items() for name in names}
        passed = unit_passes(result.stdout, required)
        tools = work / "tools"
        tools.mkdir()
        binary = D["compile_cli"](source, "Gen", tools, manifest, "gen")
        binary_sha = checksum(binary.read_bytes())
        baseline_binary = D["compile_cli"](sources[scope["baseRole"]], "Main", tools, manifest, "gen")
        baseline_sha = checksum(baseline_binary.read_bytes())
        require(baseline_sha != binary_sha, "exact comparison binaries must differ")
        names = manifest["nativeFunctional"]["cli"]
        parents = sorted({name.split("/")[0] for name in names})
        pattern = "^(" + "|".join(re.escape(name) for name in parents) + ")$"
        result = subprocess.run([binary, "-test.v", "-test.count=1", "-test.timeout=3m", "-test.run=" + pattern],
                                cwd=source / "cmd/luxo", text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                env={**os.environ, "TMPDIR": str(work)})
        (OUT / "native-cli.txt").write_text(result.stdout)
        require(result.returncode == 0, "native CLI identity/recovery checks failed")
        cli_passed = cli_passes(result.stdout, names)
        require(checksum(binary.read_bytes()) == binary_sha, "functional binary changed")
        inventory = collect_inventory_coverage(source, tools, work, manifest)
        require(checksum(binary.read_bytes()) == binary_sha, "coverage changed the native timing binary")
        sync_coverage = collect_observed_sync_coverage(source, work, manifest)
        save(OUT / "result.json", {"unitRequired": sorted(required), "unitPassed": sorted(passed),
                                  "cliRequired": names, "cliPassed": sorted(cli_passed), "binarySHA256": binary_sha,
                                  "baselineBinarySHA256": baseline_sha,
                                  "inventoryCoverage": inventory, "inventoryCoverageResult": "native-inventory-result.json",
                                  "observedSyncCoverage": sync_coverage, "observedSyncCoverageResult": "native-observed-sync-coverage.json",
                                  "nativeFunctionalPassed": True, "performanceMeasured": False})
    return 0


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
