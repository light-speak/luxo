#!/usr/bin/env python3
"""Verify the exact Gen stage identity change on native Windows."""

from contextlib import ExitStack
import gzip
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
ROOT = D["ROOT"]
OUT = ROOT / ".tmp/atomic-gen-stage-path-windows-evidence"
require, checksum, cmd = (D[name] for name in ("require", "checksum", "cmd"))
MODULE = "github.com/light-speak/luxo"
PACKAGE = MODULE + "/cmd/luxo"
COVER = re.compile(r"(.+\.go):(\d+)\.\d+,(\d+)\.\d+ (\d+) (\d+)")


def save(name, value):
    (OUT / name).write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def source_and_workspace(manifest, resources, work):
    product = manifest["product"]
    source = resources.enter_context(D["ENGINE"]["checkout"](work / "Gen", product["mainBase"]))
    raw = gzip.decompress(D["input_bytes"](manifest, HERE / "windows-stage-identity.patch.gz"))
    require(checksum(raw) == product["patchSHA256"], "wrong exact Gen source payload")
    patch = work / "candidate.patch"
    patch.write_bytes(raw)
    cmd("git", "apply", "--index", "--whitespace=error-all", patch, cwd=source)
    require(cmd("git", "write-tree", cwd=source) == product["defaultCandidateTree"], "wrong exact Gen tree")
    paths = cmd("git", "diff", "--cached", "--no-renames", "--name-only", product["mainBase"], cwd=source)
    require(paths.splitlines() == product["changedPaths"], "source payload crossed its scope")
    for path, blob in product["sourceBlobs"].items():
        require(cmd("git", "rev-parse", ":" + path, cwd=source) == blob, f"wrong exact source blob {path}")
    cli, pg = source / "cmd/luxo", source / "pkg/lux/pg"
    workspace = work / "candidate.work"
    root_use, cli_use, pg_use = (json.dumps(str(path)) for path in (source, cli, pg))
    workspace.write_text(f"""go 1.27.4
use (
  {root_use}
  {cli_use}
  {pg_use}
)
replace (
  {MODULE} v1.0.0-beta.1 => {root_use}
  {MODULE}/pkg/lux/pg v1.0.0-beta.1 => {pg_use}
)
""", encoding="utf-8")
    return source, cli, pg, workspace


def validate_events(raw, binding):
    events = [json.loads(line) for line in raw.splitlines() if line.startswith("{")]
    require(events and all(row.get("Package") == PACKAGE for row in events), "wrong native CLI package")
    require(not any(row.get("Action") in ("fail", "skip") for row in events), "native CLI test failed or skipped")
    passed = {row["Test"] for row in events if row.get("Action") == "pass" and "Test" in row}
    require(passed == set(binding["requiredTests"]), "unexpected named native test inventory")
    require(any(row.get("Action") == "pass" and "Test" not in row for row in events), "missing package PASS")
    return sorted(passed)


def validate_coverage(source, raw, binding, package=PACKAGE, subdir="cmd/luxo"):
    require(raw.startswith("mode: set\n"), "wrong native coverage mode")
    selected = {path: [] for path in binding["coverageAnchors"]}
    for row in raw.splitlines()[1:]:
        match = COVER.fullmatch(row)
        if not match:
            continue
        name, first, last, num, hits = match.groups()
        path = name.removeprefix(package + "/")
        if path in selected:
            selected[path].append((int(first), int(last), int(num), int(hits), row))
    observed = {}
    for path, anchors in binding["coverageAnchors"].items():
        code = (source / subdir / path).read_text(encoding="utf-8").splitlines()
        for anchor in anchors:
            lines = [line for line, text in enumerate(code, 1) if text.strip() == anchor]
            require(len(lines) == 1, f"missing or ambiguous coverage anchor {anchor}")
            covered = [row for first, last, num, hits, row in selected[path]
                       if first <= lines[0] <= last and num > 0 and hits > 0]
            require(covered, f"uncovered stage identity boundary {anchor}")
            observed[anchor] = covered
    return observed


def run_tests(source, cli, pg, workspace, work, manifest):
    binding = manifest["windowsFunctional"]
    scratch = work / "scratch"
    scratch.mkdir()
    env = {**os.environ, "GOWORK": str(workspace), "TMPDIR": str(scratch),
           "TMP": str(scratch), "TEMP": str(scratch)}
    module_dirs = {}
    for module, expected in ((MODULE, source), (PACKAGE, cli), (MODULE + "/pkg/lux/pg", pg)):
        actual = cmd("go", "list", "-m", "-f", "{{.Dir}}", module, cwd=cli, env=env)
        require(Path(actual).resolve() == expected.resolve(), f"native CLI did not use exact local module {module}")
        module_dirs[module] = actual
    fixture = cli / "diagnostic_stage_identity_windows_test.go"
    with fixture.open("xb") as stream:
        stream.write(D["input_bytes"](manifest, HERE / "windows-stage-identity_test.go.txt"))
    try:
        selector = "^(" + "|".join(name for name in binding["requiredTests"] if "/" not in name) + ")$"
        coverage_path = OUT / "stage-identity.cover"
        args = ["go", "test", "-mod=readonly", "-p=1", "-json", "-count=1", "-timeout=8m",
                "-run=" + selector, "-coverprofile=" + str(coverage_path), "."]
        save("command.json", {"argv": args, "cwd": str(cli), "localModuleDirs": module_dirs,
                              "performanceMeasured": False})
        proc = subprocess.run(args, cwd=cli, env=env, text=True, encoding="utf-8",
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
        (OUT / "tests.jsonl").write_text(proc.stdout, encoding="utf-8")
        require(proc.returncode == 0, "native CLI tests failed; preserve raw")
        passed = validate_events(proc.stdout, binding)
        covered = validate_coverage(source, coverage_path.read_text(encoding="utf-8"), binding)
    finally:
        fixture.unlink()
    require(not list(scratch.iterdir()), "native CLI tests retained owned scratch")
    require(cmd("git", "write-tree", cwd=source) == manifest["product"]["defaultCandidateTree"],
            "native source index drift")
    cmd("git", "diff", "--exit-code", "--", cwd=source)
    save("result.json", {"passed": passed, "coveredStageIdentity": covered,
                         "sourceTree": manifest["product"]["defaultCandidateTree"],
                         "performanceMeasured": False, "wholeGenReleaseQualified": False})


def validate_filepublish_events(raw, binding, validator):
    passed, skipped = validator(raw, binding)
    events = [json.loads(line) for line in raw.splitlines() if line.startswith("{")]
    require(any(row.get("Action") == "pass" and "Test" not in row for row in events),
            "missing completed filepublish package PASS")
    return passed, skipped


def run_filepublish(source, work, manifest):
    binding = manifest["windowsFilepublish"]
    adapter = HERE / "windows-functional.py"
    D["input_bytes"](manifest, adapter)
    validators = runpy.run_path(str(adapter))
    require(cmd("git", "rev-parse", ":internal/filepublish/filepublish.go", cwd=source) ==
            binding["coverageSourceBlob"], "wrong current filepublish production blob")
    scratch = work / "filepublish-scratch"
    scratch.mkdir()
    env = {**os.environ, "GOWORK": "off", "TMPDIR": str(scratch),
           "TMP": str(scratch), "TEMP": str(scratch)}
    coverage_path = OUT / "filepublish.cover"
    args = ["go", "test", "-mod=readonly", "-p=1", "-json", "-count=1", "-timeout=8m",
            "-coverprofile=" + str(coverage_path), "./internal/filepublish"]
    save("filepublish-command.json", {"argv": args, "cwd": str(source),
                                      "fullPackage": True, "performanceMeasured": False})
    proc = subprocess.run(args, cwd=source, env=env, text=True, encoding="utf-8",
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (OUT / "filepublish-tests.jsonl").write_text(proc.stdout, encoding="utf-8")
    require(proc.returncode == 0, "current native filepublish tests failed; preserve raw")
    passed, skipped = validate_filepublish_events(proc.stdout, binding, validators["validate_events"])
    coverage_raw = coverage_path.read_text(encoding="utf-8")
    stages = validators["validate_coverage"](coverage_raw, binding)
    anchors = validate_coverage(source, coverage_raw, binding,
                                MODULE + "/internal/filepublish", "internal/filepublish")
    require(not list(scratch.iterdir()), "filepublish tests retained owned scratch")
    require(cmd("git", "write-tree", cwd=source) == manifest["product"]["defaultCandidateTree"],
            "filepublish source index drift")
    cmd("git", "diff", "--exit-code", "--", cwd=source)
    save("filepublish-result.json", {"sourceTree": manifest["product"]["defaultCandidateTree"],
                                    "requiredPassed": binding["requiredTests"],
                                    "passedIncludingSubtests": sorted(passed), "skipped": skipped,
                                    "stagePathCoverageBlocks": stages, "newFunctionAnchors": anchors,
                                    "fullPackage": True, "performanceMeasured": False})
    result = json.loads((OUT / "result.json").read_text(encoding="utf-8"))
    result["filepublishNativePassed"] = True
    result["filepublishResult"] = "filepublish-result.json"
    result["priorUnchangedFilepublishProofApplied"] = False
    save("result.json", result)


def run():
    manifest = json.loads((HERE / "windows-stage-identity.json").read_text(encoding="utf-8"))
    binding = manifest["windowsFunctional"]
    require(checksum(Path(__file__).read_bytes()) == binding["driverSHA256"], "wrong Windows adapter")
    require(checksum((HERE / "run.py").read_bytes()) == manifest["diagnosticRunnerSHA256"],
            "wrong original source driver")
    require(sys.platform == "win32" and sys.flags.isolated and sys.flags.utf8_mode == 1,
            "native Windows with isolated UTF-8 Python required")
    require(os.environ["GITHUB_EVENT_NAME"] == "push" and os.environ["RUNNER_ENVIRONMENT"] == "github-hosted",
            "wrong Windows witness event")
    actual_go = json.loads(cmd("go", "env", "-json", *binding["go"]))
    require(actual_go == binding["go"] and os.environ.get("GOMAXPROCS") == "1"
            and not os.getenv("GOFLAGS"), "wrong native Windows environment")
    revision = D["event"](manifest)
    with TemporaryDirectory(prefix="stageidentity-", dir=ROOT / ".tmp") as tmp, ExitStack() as resources:
        work = Path(tmp)
        save("source.json", {**manifest, "workflow": revision, "actualGo": actual_go,
                             "runID": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
                             "nativeWindowsOnly": True, "pythonUTF8Mode": sys.flags.utf8_mode,
                             "performanceMeasured": False})
        source, cli, pg, workspace = source_and_workspace(manifest, resources, work)
        run_tests(source, cli, pg, workspace, work, manifest)
        run_filepublish(source, work, manifest)


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        run()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n", encoding="utf-8")
        raise SystemExit(str(error))
