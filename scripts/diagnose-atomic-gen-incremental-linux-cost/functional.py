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
        save(OUT / "result.json", {"unitRequired": sorted(required), "unitPassed": sorted(passed),
                                  "cliRequired": names, "cliPassed": sorted(cli_passed), "binarySHA256": binary_sha,
                                  "nativeFunctionalPassed": True, "performanceMeasured": False})
    return 0


if __name__ == "__main__":
    OUT.mkdir(parents=True, exist_ok=False)
    try:
        sys.exit(run())
    except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as error:
        (OUT / "failure.txt").write_text(str(error) + "\n")
        raise SystemExit(str(error))
