#!/usr/bin/env python3
"""Verify exact staging paths on native Windows without performance sampling."""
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
ROOT = D["ROOT"]
OUT = ROOT / ".tmp/atomic-gen-stage-path-windows-evidence"
require, checksum, cmd = (D[k] for k in ("require", "checksum", "cmd"))


def save(name, value):
    (OUT / name).write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def verify_binding(manifest):
    require(checksum(Path(__file__).read_bytes()) == manifest["windowsFunctional"]["driverSHA256"],
            "wrong Windows adapter")
    require(checksum((HERE / "run.py").read_bytes()) == manifest["diagnosticRunnerSHA256"],
            "wrong original source/timing driver")


def validate_events(raw, binding):
    events = [json.loads(line) for line in raw.splitlines() if line.startswith("{")]
    package = "github.com/light-speak/luxo/internal/filepublish"
    require(events and all(row.get("Package") == package for row in events), "wrong native package")
    require(not any(row.get("Action") == "fail" for row in events), "native failure")
    passed = {row["Test"] for row in events if row.get("Action") == "pass" and "Test" in row}
    require(set(binding["requiredTests"]) <= passed, "missing native PASS names")
    skipped = [row for row in events if row.get("Action") == "skip"]
    require(not any(row.get("Test", "").split("/")[0] in binding["stagePathTests"] for row in skipped),
            "new staging path regression skipped")
    return passed, skipped


def validate_coverage(raw, binding):
    require(raw.startswith("mode: set\n"), "wrong coverage mode")
    selected = {name: [] for name in binding["coverageFunctions"]}
    pattern = re.compile(r"github.com/light-speak/luxo/internal/filepublish/filepublish\.go:(\d+)\.\d+,(\d+)\.\d+ (\d+) (\d+)")
    for line in raw.splitlines()[1:]:
        match = pattern.fullmatch(line)
        if not match:
            continue
        start, end, statements, count = map(int, match.groups())
        for name, limits in binding["coverageFunctions"].items():
            if limits["start"] <= start < limits["end"]:
                require(end <= limits["end"] and statements > 0 and count > 0, "uncovered staging block")
                selected[name].append(line)
    for name, rows in selected.items():
        require(len(rows) == binding["coverageFunctions"][name]["blocks"] and len(rows) == len(set(rows)),
                "missing or duplicate staging coverage")
    return selected


def test_source(source, work, manifest):
    binding = manifest["windowsFunctional"]
    require(cmd("git", "rev-parse", ":internal/filepublish/filepublish.go", cwd=source) ==
            binding["coverageSourceBlob"], "wrong exact covered production source")
    scratch = work / "scratch"
    scratch.mkdir()
    args = ["go", "test", "-mod=readonly", "-p=1", "-json", "-count=1", "-timeout=8m",
            "-coverprofile=" + str(OUT / "filepublish.cover"), "./internal/filepublish"]
    env = {**os.environ, "TMPDIR": str(scratch), "TMP": str(scratch), "TEMP": str(scratch)}
    save("command.json", {"argv": args, "cwd": str(source), "performanceMeasured": False})
    proc = subprocess.run(args, cwd=source, env=env, text=True, encoding="utf-8",
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    (OUT / "tests.jsonl").write_text(proc.stdout, encoding="utf-8")
    require(proc.returncode == 0, "native filepublish tests failed; preserve raw")
    passed, skipped = validate_events(proc.stdout, binding)
    coverage = validate_coverage((OUT / "filepublish.cover").read_text(encoding="utf-8"), binding)
    require(cmd("git", "write-tree", cwd=source) == manifest["product"]["defaultCandidateTree"],
            "native source index drift")
    cmd("git", "diff", "--exit-code", "--", cwd=source)
    require(not list(scratch.iterdir()), "native tests retained owned scratch")
    save("result.json", {"requiredPassed": binding["requiredTests"], "passedIncludingSubtests": sorted(passed),
                         "originalSkippedEvents": skipped, "stagePathCoverageBlocks": coverage,
                         "newTestsSkipped": False, "sourceTree": manifest["product"]["defaultCandidateTree"],
                         "performanceMeasured": False, "wholeGenReleaseQualified": False})


def run():
    manifest = json.loads((HERE / "binding.json").read_text(encoding="utf-8"))
    binding = manifest["windowsFunctional"]
    verify_binding(manifest)
    require(sys.platform == "win32", "native Windows execution required")
    require(sys.flags.isolated and sys.flags.utf8_mode == 1,
            "native Windows runner requires isolated Python in explicit UTF-8 mode")
    actual_go = json.loads(cmd("go", "env", "-json", *binding["go"]))
    require(actual_go == binding["go"] and os.environ.get("GOMAXPROCS") == "1"
            and not os.getenv("GOFLAGS"), "wrong native Windows environment")
    revision = D["event"](manifest)
    with TemporaryDirectory(prefix="stagepath-", dir=ROOT / ".tmp") as tmp, ExitStack() as resources:
        work = Path(tmp)
        sources = D["checkout_layer"](manifest, manifest["comparisonScopes"]["structure-parent"], resources, work)
        save("source.json", {**manifest, "workflow": revision, "actualGo": actual_go,
                             "runID": os.environ["GITHUB_RUN_ID"], "attempt": os.environ["GITHUB_RUN_ATTEMPT"],
                             "nativeWindowsOnly": True, "pythonUTF8Mode": sys.flags.utf8_mode,
                             "performanceMeasured": False})
        test_source(sources["Gen"], work, manifest)


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        run()
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n", encoding="utf-8")
        raise SystemExit(str(error))
